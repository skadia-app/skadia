package geodata

import (
	"context"
	"maps"
	"slices"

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
