package geodata

import (
	"maps"
)

// planWorkState returns the state the apply run would decide the area's steps
// on when it started the area now: the work it would capture, the attempt it
// would continue or begin, and the area's sources, import record and grids.
func planWorkState(a Area, in areaInputs) WorkState {
	w := Work{Rev: a.DesiredRev, RefreshAt: a.RefreshRequestedAt, Ops: SortOps(a.RequestedOps)}
	attempt, _ := continueOrBegin(a.Attempt, w)
	s := WorkState{Area: a, Work: w, Attempt: attempt, ImportedCategories: in.importedCats,
		CellsComplete: map[CellKind]bool{}}
	for _, id := range a.SourceIDs {
		if src, ok := in.sources[id]; ok {
			s.Sources = append(s.Sources, src)
		}
	}
	for kind, c := range in.cells {
		s.CellsComplete[kind] = c.Present+c.Empty >= c.Total
	}
	s.CellsOutdated = map[CellKind]bool{}
	for kind, st := range in.build {
		s.CellsOutdated[kind] = len(st.Outdated) > 0
	}
	s.Policy = in.policy
	return s
}

// advance applies the expected outcome of a previewed step to the state the
// later steps are decided on, as the apply run records it after the step
// succeeded. With fetchChanges a fetched source is taken as changed, so the
// import follows; without, the fetch leaves the sources as they are.
func advance(s *WorkState, step StepID, fetchChanges bool) {
	a := &s.Area
	switch step {
	case StepSourceFetch:
		if !fetchChanges {
			return
		}
		imported := maps.Clone(a.OSMImportedSources)
		for _, id := range a.SourceIDs {
			delete(imported, id)
		}
		a.OSMImportedSources = imported
	case StepOSMImport:
		a.OSMGeneration++
		// The new generation changes the input version of every cell the
		// area's data feeds.
		s.CellsOutdated = maps.Clone(s.CellsOutdated)
		if s.CellsOutdated == nil {
			s.CellsOutdated = map[CellKind]bool{}
		}
		for _, kind := range importFedKinds(s.Policy) {
			s.CellsOutdated[kind] = true
		}
	case StepOSMEnrich:
		a.EnrichedGeneration = a.OSMGeneration
	case StepDEMDownload:
		s.CellsComplete = maps.Clone(s.CellsComplete)
		s.CellsComplete[KindDEMCell] = true
		s.Attempt.DEMAdded = true
	case StepBRouterSegments:
		s.CellsComplete = maps.Clone(s.CellsComplete)
		s.CellsComplete[KindBRouterSegment] = true
		s.CellsOutdated = maps.Clone(s.CellsOutdated)
		delete(s.CellsOutdated, KindBRouterSegment)
	case StepCoverageBuild, StepRoutingTiles:
		f := FeatureCoverage
		if step == StepRoutingTiles {
			f = FeatureRoutingBadRouter
		}
		// The cells built are current afterwards; a rebuilt coverage cell
		// makes its routing tile outdated (the tile's version holds the
		// coverage cell's build time).
		s.CellsComplete = maps.Clone(s.CellsComplete)
		s.CellsOutdated = maps.Clone(s.CellsOutdated)
		if s.CellsOutdated == nil {
			s.CellsOutdated = map[CellKind]bool{}
		}
		kind, _ := f.CellKind()
		if s.CellsComplete != nil {
			if _, read := s.CellsComplete[kind]; read {
				s.CellsComplete[kind] = true
			}
		}
		s.CellsOutdated[kind] = false
		if step == StepCoverageBuild && s.Area.HasFeature(FeatureRoutingBadRouter) {
			s.CellsOutdated[KindRoutingTile] = true
		}
		derived := maps.Clone(a.DerivedGeneration)
		if derived == nil {
			derived = map[Feature]int64{}
		}
		derived[f] = a.OSMGeneration
		a.DerivedGeneration = derived
	case StepSourceRemove:
		if s.Work.HasOp(OpRemoveOSM) && !s.Work.HasOp(OpDelete) {
			a.OSMGeneration, a.EnrichedGeneration = 0, 0
			a.OSMImportedSources, a.DerivedGeneration = map[string]ImportedSource{}, map[Feature]int64{}
		}
	}
}

// decidedStep is a step the preview expects the run to execute, with the
// state it is decided and estimated on.
type decidedStep struct {
	step  StepID
	state WorkState
}

// decideSteps returns the steps the apply run would execute from s: HasWork,
// the rules of the run, decides each step on a state that every earlier
// step advances as the run records it. A delete runs the removal steps only.
func decideSteps(s WorkState, fetchChanges bool) []decidedStep {
	var steps []StepID
	if s.Work.HasOp(OpDelete) || s.Work.HasOp(OpRemoveOSM) {
		steps = append(steps, RemovalSteps...)
	}
	if !s.Work.HasOp(OpDelete) {
		steps = append(steps, ApplySteps...)
	}
	var out []decidedStep
	for _, step := range steps {
		if !HasWork(step, s) {
			continue
		}
		out = append(out, decidedStep{step: step, state: s})
		advance(&s, step, fetchChanges)
	}
	return out
}

// planSteps returns the steps the apply run would execute for a, with their
// estimates: a step without work is left out, a step done in an attempt that
// is continued is not repeated, and an area without a pending revision (a
// refresh only) runs the OSM steps alone. Whether a fetch changes a source
// is known only after it ran: the preview assumes it does and marks the
// steps that depend on it Conditional.
func planSteps(a Area, in areaInputs, r rates, others []Area) (AreaPlan, []PlanWarning) {
	return planStepsIn(a, in, r, others, map[string]bool{}, claimedCells{})
}

// planStepsIn is planSteps within a preview of several areas: freed holds
// the sources an earlier removal of the preview already counted as freed,
// so that a source shared by two removed areas counts once; claimed holds
// the grid cells an earlier area of the preview already builds or
// downloads, so that a cell shared by two areas counts once (claimedCells).
func planStepsIn(a Area, in areaInputs, r rates, others []Area, freed map[string]bool,
	claimed claimedCells) (AreaPlan, []PlanWarning) {
	b := &stepBuilder{r: r, plan: AreaPlan{ID: a.ID}, freed: freed}
	if !a.Pending() {
		return b.finish(a, in), nil
	}
	s := planWorkState(a, in)
	certain := map[StepID]bool{}
	for _, d := range decideSteps(s, false) {
		certain[d.step] = true
	}

	importBytes := in.importBytes(a)
	missing := func(kind CellKind) int {
		c := in.cells[kind]
		return max(c.Total-c.Present-c.Empty, 0)
	}
	notPresent := func(kind CellKind) int { return max(in.cells[kind].Total-in.cells[kind].Present, 0) }
	cells := newPlanCells(a, in, claimed)

	var warns []PlanWarning
	if s.Work.RefreshAt != nil || s.Work.HasOp(OpReimport) || s.Work.HasOp(OpRedownload) {
		for _, id := range a.SourceIDs {
			if sourceGone(id) {
				warns = append(warns, PlanWarning{Code: WarnSourceGone, Params: map[string]any{"area": a.ID, "source": id}})
			}
		}
	}
	for _, d := range decideSteps(s, true) {
		b.conditional = !certain[d.step]
		switch d.step {
		case StepOSMRemove, StepSourceRemove:
			warns = append(warns, b.removalStep(d.step, a, in, others)...)
		case StepSourceFetch:
			warns = append(warns, b.fetchStep(d.state, in)...)
		case StepOSMExtract:
			b.extractStep(d.state.Area, in)
		case StepOSMImport:
			b.importStep(d.state.Area, in, importBytes)
			cells.imported()
		case StepOSMEnrich:
			b.enrichStep(d.state.Area, importBytes)
		case StepDEMDownload:
			n := missing(KindDEMCell)
			// The tiles near the new elevation cells are outdated whoever
			// downloads the cells.
			cells.demAdded(n)
			n, added, skip := cells.take(KindDEMCell, cells.missingIDs(KindDEMCell), n, n, false)
			if skip { // an earlier area downloads every cell: no work left
				break
			}
			b.cellStep(StepDEMDownload, KindDEMCell, n, added, startDEMCellBytes, startDEMCellTransientBytes)
		case StepBRouterSegments:
			sc := StepCellScope(d.step, d.state.Work, d.state.Area, in.policy)
			n, ids := missing(KindBRouterSegment), cells.missingIDs(KindBRouterSegment)
			if sc.All || sc.Outdated {
				n, ids = cells.count(KindBRouterSegment, sc.All), cells.ids(KindBRouterSegment, sc.All)
			}
			n, added, skip := cells.take(KindBRouterSegment, ids, n, min(n, notPresent(KindBRouterSegment)), sc.All)
			if skip && !sc.CheckUpstream { // the upstream check of present cells runs all the same
				break
			}
			b.cellStep(StepBRouterSegments, KindBRouterSegment, n, added, startSegmentBytes, 0)
		case StepCoverageBuild:
			sc := StepCellScope(d.step, d.state.Work, d.state.Area, in.policy)
			n := cells.count(KindCoverageTile, sc.All)
			// Shown also without cells: it records the area's generation.
			n, added, _ := cells.take(KindCoverageTile, cells.ids(KindCoverageTile, sc.All), n,
				min(n, notPresent(KindCoverageTile)), sc.All)
			b.cellStep(StepCoverageBuild, KindCoverageTile, n, added, startCoverageCellBytes, 0)
			cells.coverageBuilt(sc.All)
		case StepRoutingTiles:
			sc := StepCellScope(d.step, d.state.Work, d.state.Area, in.policy)
			n := cells.count(KindRoutingTile, sc.All)
			n, added, _ := cells.take(KindRoutingTile, cells.ids(KindRoutingTile, sc.All), n,
				min(n, notPresent(KindRoutingTile)), sc.All)
			b.cellStep(StepRoutingTiles, KindRoutingTile, n, added, startRoutingTileBytes, 0)
			if n > 0 { // landmarks follow only a run that wrote a tile
				b.landmarkNeed(in.tiles, added)
			}
		}
	}
	return b.finish(a, in), warns
}

// importFedKinds are the grid kinds whose input versions hold the map data
// generations of the areas: coverage, routing tiles, and segments when they
// are built here.
func importFedKinds(p Policy) []CellKind {
	kinds := []CellKind{KindCoverageTile, KindRoutingTile}
	if p.BuildsSegments() {
		kinds = append(kinds, KindBRouterSegment)
	}
	return kinds
}
