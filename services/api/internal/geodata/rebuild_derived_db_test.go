package geodata

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// rebuildRun runs geodata.rebuild_derived as an admin started it under
// policy p on the harness's transaction and returns the run requests it
// made.
func (h *recHarness) rebuildRun(p Policy) []tasks.RequestMode {
	h.t.Helper()
	return h.rebuildRunBy(p, tasks.TriggerManual)
}

// rebuildRunBy is rebuildRun with the run's trigger.
func (h *recHarness) rebuildRunBy(p Policy, trigger string) []tasks.RequestMode {
	h.t.Helper()
	var modes []tasks.RequestMode
	r := NewDerivedRebuilder(RebuildDerivedConfig{DB: h.tx, Policy: func() Policy { return p },
		RequestRun: func(_ context.Context, m tasks.RequestMode) error {
			modes = append(modes, m)
			return nil
		}})
	if err := r.Run(context.Background(), tasks.RunContext{
		JobID: h.newJob(RebuildDerivedKey, "running", "", time.Time{}), UserID: tasks.SystemUserID,
		TriggeredBy: trigger,
	}); err != nil {
		h.t.Fatalf("rebuild run: %v", err)
	}
	return modes
}

func (h *recHarness) moveArea(id string, minLon float64) {
	h.exec(`UPDATE geo_areas SET min_lon = $2::float8, max_lon = $2::float8 + 0.6 WHERE id = $1`, id, minLon)
}

func TestRebuildDerived_MarksAreasWithOutdatedCells(t *testing.T) {
	h := newRecHarness(t)
	monthly := Policy{DerivedRebuild: DerivedRebuildMonthly, BRouterMode: BRouterModeDownload}
	h.addArea("rd-out", FeatureOSMData, FeatureCoverage)
	h.addArea("rd-busy", FeatureOSMData, FeatureCoverage) // shares rd-out's cell
	h.addArea("rd-del", FeatureOSMData, FeatureCoverage)  // shares rd-out's cell
	h.addArea("rd-cur", FeatureOSMData, FeatureCoverage)
	h.addArea("rd-seg", FeatureRoutingBRouter)
	h.addArea("rd-dem", FeatureElevation)
	h.moveArea("rd-cur", 30.2)
	h.moveArea("rd-seg", 50.2)
	h.moveArea("rd-dem", 70.2)
	h.settle("rd-out")
	for _, id := range []string{"rd-busy", "rd-del", "rd-cur", "rd-seg", "rd-dem"} {
		if a := h.area(id); a.Pending() {
			t.Fatalf("%s still pending", id)
		}
	}
	// rd-out imported again without rebuilding: its cell is outdated, also
	// for the two areas sharing it.
	h.exec(`UPDATE geo_areas SET osm_generation = osm_generation + 1 WHERE id = 'rd-out'`)
	h.exec(`UPDATE geo_areas SET working_job_id = $1 WHERE id = 'rd-busy'`, h.newJob("x", "running", "", time.Time{}))
	h.exec(`UPDATE geo_areas SET requested_ops = '{delete}', desired_rev = desired_rev + 1 WHERE id = 'rd-del'`)
	before := map[string]Area{}
	for _, id := range []string{"rd-out", "rd-busy", "rd-del", "rd-cur", "rd-seg", "rd-dem"} {
		before[id] = h.area(id)
	}

	// Any other policy: a scheduled run does nothing.
	for _, p := range []Policy{
		{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload},
		{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload},
		{},
	} {
		if modes := h.rebuildRunBy(p, tasks.TriggerSchedule); len(modes) != 0 {
			t.Fatalf("policy %+v requested %v", p, modes)
		}
		for id, b := range before {
			if a := h.area(id); a.DesiredRev != b.DesiredRev || !slices.Equal(a.RequestedOps, b.RequestedOps) {
				t.Fatalf("policy %+v changed %s: rev %d ops %v", p, id, a.DesiredRev, a.RequestedOps)
			}
		}
	}

	// Monthly: the outdated area and the downloaded segments (checked
	// upstream); not the busy, deleted, current or elevation-only ones.
	if modes := h.rebuildRunBy(monthly, tasks.TriggerSchedule); !slices.Equal(modes, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("requests = %v", modes)
	}
	for id, b := range before {
		a := h.area(id)
		marked := id == "rd-out" || id == "rd-seg"
		if got := a.HasOp(OpRebuildOutdated); got != marked {
			t.Errorf("%s: rebuild_outdated = %v (ops %v)", id, got, a.RequestedOps)
		}
		wantRev := b.DesiredRev
		if marked {
			wantRev++
		}
		if a.DesiredRev != wantRev {
			t.Errorf("%s: rev %d, want %d", id, a.DesiredRev, wantRev)
		}
		if marked && a.ManualRequestedAt != nil {
			t.Errorf("%s: manual marker set", id)
		}
	}

	// A waiting op is not bumped again.
	h.rebuildRun(monthly)
	if a := h.area("rd-out"); a.DesiredRev != before["rd-out"].DesiredRev+1 ||
		!slices.Equal(a.RequestedOps, []Op{OpRebuildOutdated}) {
		t.Fatalf("second run: rev %d ops %v", a.DesiredRev, a.RequestedOps)
	}

	// Segments built here: a segment without version is outdated (it was
	// downloaded); nothing changes for the areas already marked.
	res, err := MarkOutdatedAreas(context.Background(), h.tx,
		VersionEnv{Mode: BRouterModeBuild, Dirs: Dirs{DEM: t.TempDir()}},
		Policy{DerivedRebuild: DerivedRebuildMonthly, BRouterMode: BRouterModeBuild})
	if err != nil || !slices.Equal(res.Areas, []string{"rd-out", "rd-seg"}) || res.Landmarks {
		t.Fatalf("build mode = %+v, %v", res, err)
	}
}

func TestRebuildDerived_LandmarksAlone(t *testing.T) {
	h := newRecHarness(t)
	monthly := Policy{DerivedRebuild: DerivedRebuildMonthly, BRouterMode: BRouterModeBuild}
	h.addArea("rl-tiles", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	h.settle("rl-tiles")

	// No landmark row while tiles are wanted: the run phase has work, a
	// reconcile run is requested although no area is marked.
	res, err := MarkOutdatedAreas(context.Background(), h.tx, monthly.VersionEnv(VersionEnv{}), monthly)
	if err != nil || len(res.Areas) != 0 || !res.Landmarks {
		t.Fatalf("missing landmarks = %+v, %v", res, err)
	}
	if modes := h.rebuildRun(monthly); !slices.Equal(modes, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("requests = %v", modes)
	}
	if a := h.area("rl-tiles"); a.Pending() {
		t.Fatalf("area marked: ops %v", a.RequestedOps)
	}

	// Present landmarks over unversioned tiles are current.
	if err := UpsertArtifacts(context.Background(), h.tx, []Artifact{
		{Kind: KindRoutingLandmarks, Cell: LandmarksCell, State: ArtifactPresent},
	}); err != nil {
		t.Fatal(err)
	}
	if modes := h.rebuildRun(monthly); len(modes) != 0 {
		t.Fatalf("current landmarks requested %v", modes)
	}
}
