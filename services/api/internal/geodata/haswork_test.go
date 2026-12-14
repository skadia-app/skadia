package geodata

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

var hwT0 = time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)

//go:fix inline
func hwInt(v int64) *int64 { return new(v) }

//go:fix inline
func hwTime(t time.Time) *time.Time { return new(t) }

// hwImported is an area with every feature, imported and built once, that
// has nothing pending.
func hwImported() WorkState {
	a := Area{
		ID: "hw", Kind: AreaKindCatalog, Features: slices.Clone(AllFeatures), SourceIDs: []string{"hw"},
		DesiredRev: 3, AppliedRev: 3, OSMGeneration: 2, EnrichedGeneration: 2,
		OSMImportedSources: map[string]ImportedSource{"hw": {Sequence: new(int64(100)), SourceTimestamp: new(hwT0)}},
		DerivedGeneration:  map[Feature]int64{FeatureCoverage: 2, FeatureRoutingBadRouter: 2},
	}
	return WorkState{
		Area:               a,
		Work:               Work{Rev: 3},
		Sources:            []Source{{ID: "hw", State: SourcePresent, Sequence: new(int64(100)), SourceTimestamp: new(hwT0)}},
		ImportedCategories: []string{},
		CellsComplete:      map[CellKind]bool{KindDEMCell: true, KindBRouterSegment: true},
	}
}

// hwSteps returns the steps that have work, in order.
func hwSteps(s WorkState) []StepID {
	var out []StepID
	for _, st := range append(slices.Clone(RemovalSteps), ApplySteps...) {
		if HasWork(st, s) {
			out = append(out, st)
		}
	}
	return out
}

func TestHasWork_Decisions(t *testing.T) {
	cases := []struct {
		name string
		edit func(s *WorkState)
		want []StepID
	}{
		{"nothing pending", func(*WorkState) {}, nil},
		{"new area", func(s *WorkState) {
			s.Area.DesiredRev, s.Area.AppliedRev, s.Work.Rev = 1, 0, 1
			s.Area.OSMGeneration, s.Area.EnrichedGeneration = 0, 0
			s.Area.OSMImportedSources, s.Area.DerivedGeneration = nil, nil
			s.Sources = []Source{{ID: "hw", State: SourceKnown}}
			s.ImportedCategories = nil
			s.CellsComplete = map[CellKind]bool{}
			// Enrichment and the derived steps get work from the import's
			// new generation (decided again before each step).
		}, []StepID{StepSourceFetch, StepOSMImport, StepDEMDownload, StepBRouterSegments}},
		{"feature added: elevation cells missing", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.CellsComplete[KindDEMCell] = false
		}, []StepID{StepDEMDownload}},
		{"category change", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.Area.Categories = []string{"summits"}
		}, []StepID{StepOSMImport}},
		{"same categories, '{}' against the full list", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.ImportedCategories = AllCategories()
		}, nil},
		{"category change without an import record", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.Area.Categories = []string{"summits"}
			s.ImportedCategories = nil
		}, nil},
		{"refresh", func(s *WorkState) {
			s.Work.RefreshAt = new(hwT0)
			// Grids incomplete and derived data old: a refresh-only pass
			// still runs the OSM steps only.
			s.CellsComplete = map[CellKind]bool{}
			s.Area.DerivedGeneration = map[Feature]int64{}
		}, []StepID{StepSourceFetch}},
		{"refresh after the source was patched", func(s *WorkState) {
			s.Work.RefreshAt = new(hwT0)
			s.Attempt.Done = []string{string(StepSourceFetch)}
			s.Sources[0].Sequence = new(int64(105))
		}, []StepID{StepOSMImport}},
		{"source patched by another area's run", func(s *WorkState) {
			s.Sources[0].SourceTimestamp = new(hwT0.Add(time.Hour))
		}, []StepID{StepOSMImport}},
		{"import done, enrichment pending", func(s *WorkState) {
			s.Area.OSMGeneration = 3
			s.Area.DerivedGeneration = map[Feature]int64{FeatureCoverage: 3, FeatureRoutingBadRouter: 3}
		}, []StepID{StepOSMEnrich}},
		{"rebuild", func(s *WorkState) {
			// Downloaded segments are checked against upstream.
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpRebuild}
		}, []StepID{StepBRouterSegments, StepCoverageBuild, StepRoutingTiles}},
		{"reimport", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpReimport}
		}, []StepID{StepOSMImport}},
		{"redownload", func(s *WorkState) {
			s.Work.RefreshAt, s.Work.Ops = new(hwT0), []Op{OpRedownload}
		}, []StepID{StepSourceFetch}},
		{"redownload op without a flag", func(s *WorkState) {
			s.Work.Ops = []Op{OpRedownload}
		}, []StepID{StepSourceFetch}},
		{"failed import with data (adopted, never counted as imported)", func(s *WorkState) {
			s.Area.OSMGeneration, s.Area.EnrichedGeneration = 0, 0
			s.Area.OSMImportedSources = nil
			s.Area.DerivedGeneration = nil
			s.Area.LastError = &ErrorInfo{Code: CodeFailedBeforeAdoption}
			s.Area.DesiredRev, s.Work.Rev = 4, 4
		}, []StepID{StepOSMImport}},
		{"empty import (no_data)", func(s *WorkState) {
			s.Area.LastError = &ErrorInfo{Code: CodeNoData}
			s.Area.DesiredRev, s.Work.Rev = 4, 4
		}, nil},
		{"interrupted area continues its attempt", func(s *WorkState) {
			s.Area.LastError = &ErrorInfo{Code: CodeInterrupted, Step: string(StepOSMImport)}
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpReimport}
			s.Attempt = Attempt{Rev: 4, Ops: []Op{OpReimport}, Done: []string{string(StepSourceFetch)}}
			s.Work.RefreshAt = new(hwT0)
		}, []StepID{StepOSMImport}},
		{"step in done never repeats", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpRebuild}
			s.Attempt = Attempt{Rev: 4, Ops: []Op{OpRebuild},
				Done: []string{string(StepBRouterSegments), string(StepCoverageBuild)}}
		}, []StepID{StepRoutingTiles}},
		{"elevation added in this attempt", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.Attempt = Attempt{Rev: 4, DEMAdded: true, Done: []string{string(StepDEMDownload)}}
		}, []StepID{StepRoutingTiles}},
		{"remove_osm", func(s *WorkState) {
			s.Area.Features = []Feature{FeatureElevation}
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpRemoveOSM}
			s.Area.OSMGeneration, s.Area.EnrichedGeneration = 0, 0
		}, []StepID{StepOSMRemove, StepSourceRemove}},
		{"delete", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpDelete}
		}, []StepID{StepOSMRemove, StepSourceRemove}},
		{"features not wanted", func(s *WorkState) {
			s.Area.Features = []Feature{FeatureRoutingBRouter}
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.CellsComplete = map[CellKind]bool{}
			s.Sources = nil
		}, []StepID{StepBRouterSegments}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := hwImported()
			tc.edit(&s)
			if got := hwSteps(s); !slices.Equal(got, tc.want) {
				t.Fatalf("steps with work = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEligible(t *testing.T) {
	now := hwT0
	base := Area{DesiredRev: 2, AppliedRev: 1}
	cases := []struct {
		name string
		edit func(a *Area)
		want bool
	}{
		{"pending", func(*Area) {}, true},
		{"nothing pending", func(a *Area) { a.AppliedRev = 2 }, false},
		{"refresh flag", func(a *Area) { a.AppliedRev = 2; a.RefreshRequestedAt = new(now) }, true},
		{"waiting for its next attempt", func(a *Area) {
			a.NextAttemptAt = new(now.Add(time.Hour))
			a.LastError = &ErrorInfo{Code: CodeStepFailed}
		}, false},
		{"next attempt due", func(a *Area) {
			a.NextAttemptAt = new(now.Add(-time.Second))
			a.LastError = &ErrorInfo{Code: CodeStepFailed}
		}, true},
		{"needs a decision", func(a *Area) { a.LastError = &ErrorInfo{Code: CodeInterrupted} }, false},
		{"insufficient disk is checked again", func(a *Area) { a.LastError = &ErrorInfo{Code: CodeInsufficientDisk} }, true},
		{"manual marker overrides a decision", func(a *Area) {
			a.LastError = &ErrorInfo{Code: CodeTimeout}
			a.ManualRequestedAt = new(now)
		}, true},
		{"manual marker overrides the next attempt", func(a *Area) {
			a.NextAttemptAt = new(now.Add(time.Hour))
			a.ManualRequestedAt = new(now)
		}, true},
		{"manual marker without work", func(a *Area) { a.AppliedRev = 2; a.ManualRequestedAt = new(now) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := base
			tc.edit(&a)
			if got := Eligible(a, now); got != tc.want {
				t.Fatalf("Eligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOrderAreas_RemovalsThenManualThenID(t *testing.T) {
	as := []Area{
		{ID: "a"},
		{ID: "m2", ManualRequestedAt: new(hwT0.Add(2 * time.Minute))},
		{ID: "d", RequestedOps: []Op{OpDelete}},
		{ID: "m1", ManualRequestedAt: new(hwT0.Add(time.Minute))},
		{ID: "c"},
		{ID: "r", RequestedOps: []Op{OpRemoveOSM}, ManualRequestedAt: new(hwT0)},
	}
	orderAreas(as)
	var ids []string
	for _, a := range as {
		ids = append(ids, a.ID)
	}
	if want := []string{"d", "r", "m1", "m2", "a", "c"}; !slices.Equal(ids, want) {
		t.Fatalf("order = %v, want %v", ids, want)
	}
}

func TestNeedsDecision(t *testing.T) {
	for _, c := range []string{CodeSourceTooOld, CodeDiskLow, CodeInterrupted, CodeTimeout, CodeCategoriesUnknown} {
		if !NeedsDecision(c) {
			t.Fatalf("%s must need a decision", c)
		}
	}
	for _, c := range []string{CodeCancelled, CodeInsufficientDisk, CodeSourceMissing, CodeNoData, CodeStepFailed, CodeFailedBeforeAdoption} {
		if NeedsDecision(c) {
			t.Fatalf("%s must not need a decision", c)
		}
	}
}

func TestContinueOrBegin(t *testing.T) {
	w := Work{Rev: 3, RefreshAt: new(hwT0), Ops: []Op{OpRedownload, OpReimport}}
	stored := Attempt{Rev: 3, RefreshAt: new(hwT0), Ops: []Op{OpReimport, OpRedownload}, Done: []string{"source_fetch"}}
	got, cont := continueOrBegin(stored, w)
	if !cont || !slices.Equal(got.Done, []string{"source_fetch"}) {
		t.Fatalf("same work not continued: %+v %v", got, cont)
	}
	got.Done = append(got.Done, "x")
	if len(stored.Done) != 1 {
		t.Fatal("continued attempt shares its slice with the stored one")
	}
	for name, w2 := range map[string]Work{
		"new revision": {Rev: 4, RefreshAt: w.RefreshAt, Ops: w.Ops},
		"new flag":     {Rev: 3, RefreshAt: new(hwT0.Add(time.Second)), Ops: w.Ops},
		"flag served":  {Rev: 3, Ops: w.Ops},
		"new op":       {Rev: 3, RefreshAt: w.RefreshAt, Ops: append(slices.Clone(w.Ops), OpRedownloadIfTooOld)},
	} {
		got, cont := continueOrBegin(stored, w2)
		if cont || len(got.Done) != 0 || got.Rev != w2.Rev || !slices.Equal(got.Ops, SortOps(w2.Ops)) || got.OSMChanged {
			t.Fatalf("%s: %+v continued=%v", name, got, cont)
		}
	}

	// An OSM change not reported yet stays with a continued attempt and
	// carries over to a new one; an attempt not begun has none.
	changed := stored
	changed.OSMChanged = true
	if got, _ := continueOrBegin(changed, w); !got.OSMChanged {
		t.Fatalf("continued attempt lost the change: %+v", got)
	}
	if got, cont := continueOrBegin(changed, Work{Rev: 4}); cont || !got.OSMChanged || len(got.Done) != 0 {
		t.Fatalf("new attempt: %+v continued=%v", got, cont)
	}
	if got, _ := continueOrBegin(Attempt{OSMChanged: true}, Work{Rev: 4}); got.OSMChanged {
		t.Fatalf("change of an attempt not begun carried over: %+v", got)
	}
}

func TestAttemptStepBookkeeping(t *testing.T) {
	var a Attempt
	a.stepBegins(StepCoverageBuild, hwT0)
	a.stepBegins(StepCoverageBuild, hwT0.Add(time.Hour))
	if !a.StepStarted[string(StepCoverageBuild)].Equal(hwT0) {
		t.Fatalf("first start not kept: %v", a.StepStarted)
	}
	a.stepDone(StepCoverageBuild, StepStats{Seconds: 5})
	if !a.IsDone(string(StepCoverageBuild)) || a.StepStarted != nil || a.Stats[string(StepCoverageBuild)].Seconds != 5 {
		t.Fatalf("after done: %+v", a)
	}
	raw, err := json.Marshal(Attempt{NoData: true, Rev: 1})
	if err != nil || string(raw) != `{"rev":1,"no_data":true}` {
		t.Fatalf("attempt json = %s, %v", raw, err)
	}
}

// TestHasWork_DerivedPolicy covers the derived steps on outdated cells, the
// rebuild ops and the policy with_updates (refresh passes).
func TestHasWork_DerivedPolicy(t *testing.T) {
	withUpdates := Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload}
	build := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild}
	refresh := func(s *WorkState) {
		s.Work.RefreshAt = new(hwT0)
		s.Attempt.Done = []string{string(StepSourceFetch)}
	}
	outdated := func(kinds ...CellKind) map[CellKind]bool {
		m := map[CellKind]bool{}
		for _, k := range kinds {
			m[k] = true
		}
		return m
	}
	cases := []struct {
		name string
		edit func(s *WorkState)
		want []StepID
	}{
		{"manual: refresh after an import leaves the derived data", func(s *WorkState) {
			refresh(s)
			s.Area.OSMGeneration, s.Area.EnrichedGeneration = 3, 3
			s.CellsOutdated = outdated(KindCoverageTile, KindRoutingTile)
		}, nil},
		{"with_updates: refresh after an import rebuilds and checks upstream", func(s *WorkState) {
			refresh(s)
			s.Policy = withUpdates
			s.Area.OSMGeneration, s.Area.EnrichedGeneration = 3, 3
		}, []StepID{StepBRouterSegments, StepCoverageBuild, StepRoutingTiles}},
		{"with_updates: refresh with outdated tiles only", func(s *WorkState) {
			refresh(s)
			s.Policy = withUpdates
			s.Area.Features = []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter}
			s.CellsOutdated = outdated(KindRoutingTile)
		}, []StepID{StepRoutingTiles}},
		{"with_updates: refresh never downloads elevation", func(s *WorkState) {
			refresh(s)
			s.Policy = withUpdates
			s.Area.Features = []Feature{FeatureOSMData, FeatureElevation}
			s.CellsComplete[KindDEMCell] = false
		}, nil},
		{"with_updates: nothing outdated in a built-here segment area", func(s *WorkState) {
			refresh(s)
			s.Policy = Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeBuild}
		}, nil},
		{"outdated cells in a pass with a revision", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.CellsOutdated = outdated(KindCoverageTile)
		}, []StepID{StepCoverageBuild}},
		{"missing coverage cells in a pass with a revision", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.CellsComplete[KindCoverageTile] = false
		}, []StepID{StepCoverageBuild}},
		{"rebuild_outdated: outdated cells and the upstream check", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpRebuildOutdated}
			s.CellsOutdated = outdated(KindRoutingTile)
		}, []StepID{StepBRouterSegments, StepRoutingTiles}},
		{"rebuild_outdated: nothing outdated, segments built here", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpRebuildOutdated}
			s.Policy = build
		}, nil},
		{"build mode: outdated segments in a pass with a revision", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev = 4, 4
			s.Policy = build
			s.CellsOutdated = outdated(KindBRouterSegment)
		}, []StepID{StepBRouterSegments}},
		{"build mode: rebuild forces the segments", func(s *WorkState) {
			s.Area.DesiredRev, s.Work.Rev, s.Work.Ops = 4, 4, []Op{OpRebuild}
			s.Policy = build
		}, []StepID{StepBRouterSegments, StepCoverageBuild, StepRoutingTiles}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := hwImported()
			s.CellsComplete[KindCoverageTile] = true
			s.CellsComplete[KindRoutingTile] = true
			tc.edit(&s)
			if got := hwSteps(s); !slices.Equal(got, tc.want) {
				t.Fatalf("steps with work = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStepCellScope(t *testing.T) {
	a := Area{AppliedRev: 3}
	pass := Work{Rev: 4}
	refreshPass := Work{Rev: 3, RefreshAt: new(hwT0)}
	forced := Work{Rev: 4, Ops: []Op{OpRebuild}}
	outdatedOnly := Work{Rev: 4, Ops: []Op{OpRebuildOutdated}}
	manual := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload}
	withUpdates := Policy{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload}
	build := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild}
	for _, tc := range []struct {
		name string
		step StepID
		w    Work
		p    Policy
		want CellScope
	}{
		{"elevation", StepDEMDownload, forced, build, CellScope{}},
		{"coverage", StepCoverageBuild, pass, manual, CellScope{Outdated: true}},
		{"tiles forced", StepRoutingTiles, forced, manual, CellScope{All: true, Outdated: true}},
		{"tiles outdated only", StepRoutingTiles, outdatedOnly, manual, CellScope{Outdated: true}},
		{"downloaded segments", StepBRouterSegments, pass, manual, CellScope{}},
		{"downloaded segments forced", StepBRouterSegments, forced, manual, CellScope{CheckUpstream: true}},
		{"downloaded segments rebuild_outdated", StepBRouterSegments, outdatedOnly, manual, CellScope{CheckUpstream: true}},
		{"downloaded segments with_updates refresh", StepBRouterSegments, refreshPass, withUpdates, CellScope{CheckUpstream: true}},
		{"downloaded segments with_updates revision", StepBRouterSegments, pass, withUpdates, CellScope{}},
		{"built segments", StepBRouterSegments, pass, build, CellScope{Outdated: true}},
		{"built segments forced", StepBRouterSegments, forced, build, CellScope{All: true, Outdated: true}},
		{"zero policy reads as download", StepBRouterSegments, forced, Policy{}, CellScope{CheckUpstream: true}},
	} {
		if got := StepCellScope(tc.step, tc.w, a, tc.p); got != tc.want {
			t.Errorf("%s: scope = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestWorkState_SetCells(t *testing.T) {
	var s WorkState
	s.SetCells(map[CellKind]CellStatus{
		KindDEMCell:        {},
		KindCoverageTile:   {Failed: []string{"1_2"}},
		KindRoutingTile:    {Outdated: []string{"1_2"}},
		KindBRouterSegment: {Missing: []string{"E0_N0"}, Outdated: []string{"E5_N0"}},
	})
	want := map[CellKind][2]bool{ // complete, outdated
		KindDEMCell: {true, false}, KindCoverageTile: {false, false},
		KindRoutingTile: {true, true}, KindBRouterSegment: {false, true},
	}
	for kind, w := range want {
		if s.CellsComplete[kind] != w[0] || s.CellsOutdated[kind] != w[1] {
			t.Errorf("%s: complete %v outdated %v, want %v", kind, s.CellsComplete[kind], s.CellsOutdated[kind], w)
		}
	}
}
