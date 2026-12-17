package geodata

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Entry points
// ---------------------------------------------------------------------------

// PlanArea returns the steps the apply run would execute for the area as it
// is stored, with their estimates. A continued attempt leaves out the steps
// it has done. The apply run checks DiskNeed() of the result before the area
// and TimeLimit uses its duration.
func PlanArea(ctx context.Context, env PlanEnv, a Area) (AreaPlan, error) {
	env = env.withProbeBudget()
	env.Versions = env.Versions.Snapshot()
	areas, err := ListAreas(ctx, env.DB)
	if err != nil {
		return AreaPlan{}, err
	}
	r, err := loadRates(ctx, env.DB, areas)
	if err != nil {
		return AreaPlan{}, err
	}
	in, _, err := env.loadInputs(ctx, a, areas)
	if err != nil {
		return AreaPlan{}, err
	}
	p, _ := planSteps(a, in, r, remainingAreas(areas, nil, nil))
	return p, nil
}

// remainingAreas returns the areas as they would be after the changes of a
// preview (hypo, with the new areas in order), without the areas being
// deleted: the areas that still use sources and cells afterwards.
func remainingAreas(stored []Area, hypo map[string]Area, order []string) []Area {
	var out []Area
	seen := map[string]bool{}
	for _, a := range stored {
		seen[a.ID] = true
		if h, ok := hypo[a.ID]; ok {
			a = h
		}
		if !a.HasOp(OpDelete) {
			out = append(out, a)
		}
	}
	for _, id := range order {
		if a := hypo[id]; !seen[id] && !a.HasOp(OpDelete) {
			out = append(out, a)
		}
	}
	return out
}

// sharedCellSteps are the builds that may rewrite the cells of a neighbour
// (inclusive builders), with the kind and the feature of their cells.
var sharedCellSteps = []struct {
	step    StepID
	kind    CellKind
	feature Feature
}{
	{StepCoverageBuild, KindCoverageTile, FeatureCoverage},
	{StepRoutingTiles, KindRoutingTile, FeatureRoutingBadRouter},
}

// sharedCellWarnings warns, per build step of the area's plan, when other
// remaining areas with the same feature share a cell of its kind.
func sharedCellWarnings(a Area, ap AreaPlan, others []Area) []PlanWarning {
	var warns []PlanWarning
	for _, sc := range sharedCellSteps {
		if !ap.HasStep(sc.step) {
			continue
		}
		mine := CellIDsFor(sc.kind, a.BBox)
		var users []string
		for _, o := range others {
			if o.ID == a.ID || !o.HasFeature(sc.feature) {
				continue
			}
			if slices.ContainsFunc(CellIDsFor(sc.kind, o.BBox), func(c string) bool { return slices.Contains(mine, c) }) {
				users = append(users, o.ID)
			}
		}
		if len(users) > 0 {
			warns = append(warns, PlanWarning{Code: WarnSharedCells,
				Params: map[string]any{"area": a.ID, "kind": string(sc.kind), "areas": users}})
		}
	}
	return warns
}

// previewRunArea mirrors EditArea's ActionEffect. An offline-only patch
// starts no reconcile run, even if an earlier refresh is still pending.
// Keep the original hypothetical area intact for the independent tile plan.
func previewRunArea(before, after Area, changes []PlanChange) Area {
	if before.ID == "" || before.DesiredRev != after.DesiredRev {
		return after
	}
	if changed, _ := offlineChanged(&before, after); !changed {
		return after
	}
	for _, c := range changes {
		if c.ID == after.ID && c.Op != ChangeUpdate {
			return after
		}
	}
	after.AppliedRev = after.DesiredRev
	after.RefreshRequestedAt = nil
	return after
}

// BuildPlan returns, for hypothetical changes, the steps per changed area
// that the apply run would execute, with estimates, totals per file system,
// the disk check result and warnings. Outbound probes are bounded to
// maxPlanProbes requests within maxPlanProbeTime; beyond that the
// catalogue's estimates stand in. Nothing is changed except remembered
// remote sizes on existing source rows that are not on disk (no row is
// created).
func BuildPlan(ctx context.Context, env PlanEnv, changes []PlanChange) (Plan, error) {
	env = env.withProbeBudget()
	// One reading of the builder files for every area of the preview.
	env.Versions = env.Versions.Snapshot()
	areas, err := ListAreas(ctx, env.DB)
	if err != nil {
		return Plan{}, err
	}
	rules, err := loadPlanRules(ctx, env.DB, areas, changes)
	if err != nil {
		return Plan{}, err
	}
	rules.buildsSegments = env.policy().BuildsSegments()
	var rectWarns []PlanWarning
	if rules.rects, rectWarns, err = env.rectangleAdds(ctx, changes); err != nil {
		return Plan{}, err
	}
	hypo, order, err := applyChanges(areas, changes, env.now(), rules)
	if err != nil {
		return Plan{}, err
	}
	r, err := loadRates(ctx, env.DB, areas)
	if err != nil {
		return Plan{}, err
	}
	others := remainingAreas(areas, hypo, order)
	stored := map[string]Area{}
	for _, a := range areas {
		stored[a.ID] = a
	}
	var offline *offlinePlanner
	if slices.ContainsFunc(order, func(id string) bool {
		s, ok := stored[id]
		return hypo[id].HasFeature(FeatureOfflineMap) || (ok && s.HasFeature(FeatureOfflineMap))
	}) {
		if offline, err = newOfflinePlanner(ctx, env.DB, env.Offline, others, env.now()); err != nil {
			return Plan{}, err
		}
	}
	freed := map[string]bool{}
	claimed := claimedCells{}
	plan := Plan{Areas: []AreaPlan{}, Warnings: rectWarns}
	if plan.Warnings == nil {
		plan.Warnings = []PlanWarning{}
	}
	for _, i := range slices.Sorted(maps.Keys(rules.rects)) {
		a := rules.rects[i]
		warns, err := insideAreaWarnings(ctx, env.DB, a.BBox, a.ID, others)
		if err != nil {
			return Plan{}, err
		}
		plan.Warnings = append(plan.Warnings, warns...)
	}
	var need tasks.DiskNeed
	for _, id := range order {
		a := hypo[id]
		run := previewRunArea(stored[id], a, changes)
		in, warns, err := env.loadInputs(ctx, run, others)
		if err != nil {
			return Plan{}, err
		}
		plan.Warnings = append(plan.Warnings, warns...)
		ap, warns := planStepsIn(run, in, r, others, freed, claimed)
		plan.Warnings = append(plan.Warnings, warns...)
		if a.Kind == AreaKindBBox || a.HasFeature(FeatureOSMData) {
			ap.Sources = planSources(run, in, ap.HasStep(StepSourceFetch))
		}
		plan.Warnings = append(plan.Warnings, sharedCellWarnings(a, ap, others)...)
		if ap.HasStep(StepOSMImport) && CategoriesUnknown(a.Categories) {
			plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnCategoriesUnknown,
				Params: map[string]any{"area": a.ID}})
		}
		if ap.Seconds > LongRunThreshold.Seconds() {
			plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnLongRun,
				Params: map[string]any{"area": a.ID, "seconds": int64(ap.Seconds)}})
		}
		if offline != nil {
			var before *Area
			if s, ok := stored[id]; ok {
				before = &s
			}
			op, warns, vn := offline.plan(ctx, before, a)
			ap.Offline = op
			plan.Warnings = append(plan.Warnings, warns...)
			if op != nil {
				plan.Totals.DownloadBytes += op.DownloadBytes
			}
			// Only a process that knows the offline map directory can
			// check it; elsewhere the run checks each cell itself.
			if vn != nil && env.Volumes.Dirs.OfflineMap != "" {
				need.Volumes = append(need.Volumes, *vn)
			}
		}
		plan.Areas = append(plan.Areas, ap)
		an := ap.DiskNeed()
		need.Volumes = append(need.Volumes, an.Volumes...)
		need.DatabasePersistent += an.DatabasePersistent
		need.DatabaseTransient = max(need.DatabaseTransient, an.DatabaseTransient)
		for _, s := range ap.Steps {
			plan.Totals.DownloadBytes += s.DownloadBytes
		}
	}
	need.DatabaseMeasured = true
	for _, ap := range plan.Areas {
		if n := ap.DiskNeed(); (n.DatabasePersistent > 0 || n.DatabaseTransient > 0) && !n.DatabaseMeasured {
			need.DatabaseMeasured = false
		}
	}
	plan.Totals.DatabaseBytes = need.DatabasePersistent + need.DatabaseTransient
	check := env.checkDisk(ctx, need)
	plan.OK = check.OK
	if check.DatabaseUnchecked > 0 {
		plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnDatabaseUnchecked,
			Params: map[string]any{"bytes": check.DatabaseUnchecked}})
	}
	if len(check.Errors) > 0 {
		plan.Warnings = append(plan.Warnings, PlanWarning{Code: WarnDiskCheckFailed,
			Params: map[string]any{"errors": check.Errors}})
	}
	plan.Totals.FileSystems = planFileSystems(env.Volumes.FileSystems(), need, check)
	return plan, nil
}

// planFileSystems sums the need per file system; a file system is ok when
// the disk check reports nothing missing for any of its volumes, and its
// missing bytes are those of the shortfalls on its volumes.
func planFileSystems(fss []FileSystem, need tasks.DiskNeed, check tasks.DiskCheck) []PlanFileSystem {
	out := []PlanFileSystem{}
	for _, fs := range fss {
		p := PlanFileSystem{Volumes: fs.Volumes, FreeBytes: fs.FreeBytes, OK: true}
		var persistent, transient int64
		for _, v := range need.Volumes {
			if slices.Contains(fs.Volumes, v.Volume) {
				persistent += max(v.Persistent, 0)
				transient = max(transient, v.Transient)
			}
		}
		if slices.Contains(fs.Volumes, tasks.DatabaseVolumeLabel) {
			persistent += need.DatabasePersistent
			transient = max(transient, need.DatabaseTransient)
		}
		p.NeedBytes = persistent + transient
		for _, m := range check.Missing {
			if slices.ContainsFunc(m.Volumes, func(v string) bool { return slices.Contains(fs.Volumes, v) }) {
				p.OK = false
				p.MissingBytes += max(m.Bytes, 0)
			}
		}
		out = append(out, p)
	}
	return out
}

// planRules is what the admin actions read from the database besides the
// area row, for the stored areas a preview changes.
type planRules struct {
	running   map[string]*Attempt // attempt of the run applying the area
	ownSource map[string]bool     // a source file of its own is on disk
	// rects are the hypothetical rectangle areas of the preview's adds, by
	// index of their change (rectangleAdds).
	rects map[int]Area
	// buildsSegments is the segment mode of the policy (the rebuild rule
	// and the features an add or an edit may have, CheckSegmentMode).
	buildsSegments bool
}

// segmentMode returns the segment mode of the policy.
func (r planRules) segmentMode() string {
	if r.buildsSegments {
		return BRouterModeBuild
	}
	return BRouterModeDownload
}

// rectangleAdds validates the rectangle adds of a preview and chooses their
// sources. It returns the hypothetical areas by change index, with ids
// new-<n> (n counts the rectangle adds from 1), and the warnings of the
// source choice with param area. Errors: *AreaError CodeBBoxInvalid or
// CodeNoSource, ErrInvalidArea for the label, the feature and category
// errors.
func (e PlanEnv) rectangleAdds(ctx context.Context, changes []PlanChange) (map[int]Area, []PlanWarning, error) {
	out := map[int]Area{}
	var warns []PlanWarning
	n := 0
	for i, c := range changes {
		if c.Op != ChangeAdd || c.Area == nil || c.Area.Kind != AreaKindBBox {
			continue
		}
		n++
		id := fmt.Sprintf("new-%d", n)
		if c.Area.BBox == nil {
			return nil, nil, &AreaError{Code: CodeBBoxInvalid,
				Params:  map[string]any{"rule": RectangleRuleRange, "max_sq_deg": e.maxBBoxSqDeg()},
				Message: "rectangle: bbox is required"}
		}
		b := *c.Area.BBox
		if err := b.ValidateRectangle(e.maxBBoxSqDeg()); err != nil {
			return nil, nil, err
		}
		if err := validLabel(c.Area.Label); err != nil {
			return nil, nil, err
		}
		fs, cats, err := parseAreaInput(c.Area)
		if err != nil {
			return nil, nil, err
		}
		choice, err := ChooseSources(ctx, e.DB, b)
		if err != nil {
			return nil, nil, err
		}
		warns = append(warns, warningsOfArea(id, choice.Warnings)...)
		a := Area{
			ID: id, Kind: AreaKindBBox, Label: c.Area.Label, BBox: b, Features: fs, Categories: cats,
			SourceIDs: choice.Sources, AutoUpdate: true, DesiredRev: 1,
		}
		if err := setNewAreaDetail(&a, c.Area.OfflineDetail); err != nil {
			return nil, nil, err
		}
		out[i] = a
	}
	return out, warns, nil
}

// warningsOfArea returns copies of the warnings with param area set to id.
func warningsOfArea(id string, ws []PlanWarning) []PlanWarning {
	out := make([]PlanWarning, 0, len(ws))
	for _, w := range ws {
		params := maps.Clone(w.Params)
		if params == nil {
			params = map[string]any{}
		}
		params["area"] = id
		out = append(out, PlanWarning{Code: w.Code, Params: params})
	}
	return out
}

func (e PlanEnv) maxBBoxSqDeg() float64 {
	if e.MaxBBoxSqDeg > 0 {
		return e.MaxBBoxSqDeg
	}
	return DefaultMaxBBoxSqDeg
}

// loadPlanRules reads the rules for the stored areas named by changes.
func loadPlanRules(ctx context.Context, q Querier, areas []Area, changes []PlanChange) (planRules, error) {
	r := planRules{running: map[string]*Attempt{}, ownSource: map[string]bool{}}
	for _, a := range areas {
		if !slices.ContainsFunc(changes, func(c PlanChange) bool { return c.Op != ChangeAdd && c.ID == a.ID }) {
			continue
		}
		running, err := runningAttempt(ctx, q, a)
		if err != nil {
			return planRules{}, err
		}
		if running != nil {
			r.running[a.ID] = running
		}
		if r.ownSource[a.ID], err = ownSourcePresent(ctx, q, a); err != nil {
			return planRules{}, err
		}
	}
	return r, nil
}

// applyChanges returns the areas as they would be after the changes, keyed
// by id, and the ids of the changed areas in the order of their first change.
func applyChanges(areas []Area, changes []PlanChange, now time.Time, rules planRules) (map[string]Area, []string, error) {
	byID := map[string]Area{}
	for _, a := range areas {
		byID[a.ID] = a
	}
	out := map[string]Area{}
	var order []string
	get := func(id string) (Area, error) {
		if a, ok := out[id]; ok {
			return a, nil
		}
		a, ok := byID[id]
		if !ok {
			return Area{}, ErrNotFound
		}
		return cloneArea(a), nil
	}
	for i, c := range changes {
		id := c.ID
		rect, isRect := rules.rects[i]
		if c.Op == ChangeAdd {
			if c.Area == nil {
				return nil, nil, fmt.Errorf("%w: add without area", ErrInvalidArea)
			}
			id = c.Area.RegionID
			if isRect {
				id = rect.ID
			}
		}
		var (
			a   Area
			err error
		)
		if c.Op == ChangeAdd {
			if _, ok := byID[id]; ok {
				return nil, nil, ErrAreaExists
			}
			if _, ok := out[id]; ok {
				return nil, nil, ErrAreaExists
			}
			if isRect {
				a = rect
			} else {
				a, err = hypotheticalNewArea(c.Area)
			}
			if err == nil {
				// As CreateArea refuses it.
				err = CheckSegmentMode(a.Features, rules.segmentMode())
			}
		} else {
			a, err = get(id)
			if err == nil {
				err = applyChange(&a, c, now, rules)
			}
		}
		if err != nil {
			return nil, nil, err
		}
		if _, ok := out[id]; !ok {
			order = append(order, id)
		}
		out[id] = a
	}
	return out, order, nil
}

func cloneArea(a Area) Area {
	a.Features = slices.Clone(a.Features)
	a.Categories = slices.Clone(a.Categories)
	a.SourceIDs = slices.Clone(a.SourceIDs)
	a.RequestedOps = slices.Clone(a.RequestedOps)
	return a
}

func hypotheticalNewArea(in *PlanAreaInput) (Area, error) {
	if in.Kind != "" && in.Kind != AreaKindCatalog {
		return Area{}, fmt.Errorf("%w: kind %q", ErrInvalidArea, in.Kind)
	}
	r, ok := osm.RegionByID(in.RegionID)
	if !ok || !ValidID(in.RegionID) {
		return Area{}, fmt.Errorf("%w: %q", ErrUnknownRegion, in.RegionID)
	}
	fs, cats, err := parseAreaInput(in)
	if err != nil {
		return Area{}, err
	}
	a := Area{
		ID: r.ID, Kind: AreaKindCatalog, Label: r.Label, BBox: RegionBBox(r), Features: fs, Categories: cats,
		SourceIDs: []string{r.ID}, AutoUpdate: true, DesiredRev: 1,
	}
	if err := setNewAreaDetail(&a, in.OfflineDetail); err != nil {
		return Area{}, err
	}
	return a, nil
}

// setNewAreaDetail sets the offline detail of a hypothetical new area as
// CreateArea does, and a map-only area applied at once (CreateArea inserts
// it so: geodata.reconcile has nothing to do for it).
func setNewAreaDetail(a *Area, requested *int) error {
	if err := checkOfflineDetail(requested); err != nil {
		return err
	}
	detail, err := offlineDetail(a.Features, requested, nil)
	if err != nil {
		return err
	}
	a.OfflineMaxZoom = detail
	if err := checkOfflineCells(*a); err != nil {
		return err
	}
	if IsMapOnly(a.Features) {
		a.AppliedRev = a.DesiredRev
	}
	return nil
}

// parseAreaInput returns the features and the normalized categories of an
// add.
func parseAreaInput(in *PlanAreaInput) ([]Feature, []string, error) {
	fs, err := ParseFeatures(in.Features)
	if err != nil {
		return nil, nil, err
	}
	if len(fs) == 0 {
		return nil, nil, &FeatureError{Code: CodeNoFeature}
	}
	if err := CheckRequirements(fs); err != nil {
		return nil, nil, err
	}
	cats := []string{}
	if in.Categories != nil {
		if cats, err = NormalizeCategories(*in.Categories); err != nil {
			return nil, nil, err
		}
	}
	return fs, cats, nil
}

// applyChange applies one change to a hypothetical area by the rules of the
// admin actions (store.go).
func applyChange(a *Area, c PlanChange, now time.Time, rules planRules) error {
	if a.HasOp(OpDelete) && c.Op != ChangeRemove && c.Op != ChangeRetry {
		return ErrAreaDeleting
	}
	running := rules.running[a.ID]
	addOp := func(op Op) { a.RequestedOps = SortOps(append(a.RequestedOps, op)) }
	switch c.Op {
	case ChangeUpdate:
		if c.Area == nil {
			return nil
		}
		next := a.Features
		if c.Area.Features != nil {
			fs, err := ParseFeatures(c.Area.Features)
			if err != nil {
				return err
			}
			next = fs
		}
		if err := checkOfflineDetail(c.Area.OfflineDetail); err != nil {
			return err
		}
		detail, err := offlineDetail(next, c.Area.OfflineDetail, a.OfflineMaxZoom)
		if err != nil {
			return err
		}
		hadOffline, oldDetail := a.HasFeature(FeatureOfflineMap), a.OfflineMaxZoom
		if c.Area.Features != nil {
			fs, err := ParseFeatures(c.Area.Features)
			if err != nil {
				return err
			}
			if len(fs) == 0 {
				return &FeatureError{Code: CodeNoFeature}
			}
			if err := CheckRequirements(fs); err != nil {
				return err
			}
			if !SameFeatures(a.Features, fs) {
				// As PatchArea refuses it.
				if err := CheckSegmentMode(fs, rules.segmentMode()); err != nil {
					return err
				}
				had, wants := a.HasFeature(FeatureOSMData), slices.Contains(fs, FeatureOSMData)
				if had && !wants && removeOSMNeeded(*a, running != nil, rules.ownSource[a.ID]) {
					addOp(OpRemoveOSM)
				}
				if wants && !had {
					if reRequested(running, OpRemoveOSM, false) {
						return ErrAreaWorking
					}
					a.RequestedOps = slices.DeleteFunc(a.RequestedOps, func(op Op) bool { return op == OpRemoveOSM })
				}
				// As EditArea: offline_map is built by geodata.offline_map,
				// a change of it alone leaves the area run nothing to do.
				if !SameFeatures(withoutOfflineMap(a.Features), withoutOfflineMap(fs)) {
					a.DesiredRev++
				}
				a.Features = SortFeatures(fs)
			}
		}
		a.OfflineMaxZoom = detail
		if offlineCellsChange(hadOffline, oldDetail, a.Features, detail) {
			// As PatchArea refuses it.
			if err := checkOfflineCells(*a); err != nil {
				return err
			}
		}
		if c.Area.Categories != nil {
			cats, err := NormalizeCategories(*c.Area.Categories)
			if err != nil {
				return err
			}
			if !SameCategories(a.Categories, cats) {
				a.DesiredRev++
			}
			a.Categories = cats
		}
	case ChangeRemove:
		if !a.HasOp(OpDelete) {
			addOp(OpDelete)
			a.DesiredRev++
		}
	case ChangeRefresh:
		// As RequestRefresh: split per feature.
		osmData, offline := a.HasFeature(FeatureOSMData), a.HasFeature(FeatureOfflineMap)
		if !osmData && !offline {
			return ErrNoOSMData
		}
		t := now
		if osmData {
			if reRequested(running, OpRedownload, true) {
				return ErrAreaWorking
			}
			a.RefreshRequestedAt = &t
		}
		if offline {
			a.OfflineRefreshRequestedAt = &t
		}
	case ChangeRedownload:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		if reRequested(running, OpRedownload, false) {
			return ErrAreaWorking
		}
		t := now
		a.RefreshRequestedAt = &t
		addOp(OpRedownload)
	case ChangeRebuild:
		if !HasDerivedData(*a, rules.buildsSegments) {
			return ErrNothingToBuild
		}
		if reRequested(running, OpRebuild, false) {
			return ErrAreaWorking
		}
		addOp(OpRebuild)
		a.DesiredRev++
	case ChangeReimport:
		if !a.HasFeature(FeatureOSMData) {
			return ErrNoOSMData
		}
		if reRequested(running, OpReimport, false) {
			return ErrAreaWorking
		}
		addOp(OpReimport)
		a.DesiredRev++
	case ChangeRetry:
		if !a.Pending() {
			return ErrNothingPending
		}
	default:
		return fmt.Errorf("%w: change %q", ErrInvalidArea, c.Op)
	}
	return nil
}
