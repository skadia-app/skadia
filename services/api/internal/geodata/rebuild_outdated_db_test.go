package geodata

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// An admin's start of geodata.rebuild_derived marks the areas with outdated
// cells under every policy; the scheduled run keeps to monthly.
func TestRebuildDerived_AdminStartUnderEveryPolicy(t *testing.T) {
	for _, p := range []Policy{
		{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload},
		{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeDownload},
		{},
	} {
		// A subtest per policy: its transaction ends before the next one
		// adds the same area.
		t.Run(p.DerivedRebuild+"/"+p.BRouterMode, func(t *testing.T) { adminStartMarks(t, p) })
	}
}

func adminStartMarks(t *testing.T, p Policy) {
	h := newRecHarness(t)
	h.addArea("ro-out", FeatureOSMData, FeatureCoverage)
	h.settle("ro-out")
	h.exec(`UPDATE geo_areas SET osm_generation = osm_generation + 1 WHERE id = 'ro-out'`)
	rev := h.area("ro-out").DesiredRev

	if modes := h.rebuildRunBy(p, tasks.TriggerSchedule); len(modes) != 0 || h.area("ro-out").HasOp(OpRebuildOutdated) {
		t.Fatalf("policy %+v: scheduled run marked (requests %v)", p, modes)
	}
	if modes := h.rebuildRun(p); !slices.Equal(modes, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("policy %+v: admin start requested %v", p, modes)
	}
	a := h.area("ro-out")
	if !a.HasOp(OpRebuildOutdated) || a.HasOp(OpRebuild) || a.DesiredRev != rev+1 || a.ManualRequestedAt != nil {
		t.Fatalf("policy %+v: ops %v rev %d manual %v", p, a.RequestedOps, a.DesiredRev, a.ManualRequestedAt)
	}
}

// The area action "rebuild outdated cells" adds rebuild_outdated (not the
// forced rebuild) with the manual marker; asked again while it waits it
// bumps nothing.
func TestRequestRebuildOutdated(t *testing.T) {
	h := newRecHarness(t)
	ctx := context.Background()
	h.addArea("ra-tiles", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	h.addArea("ra-seg", FeatureRoutingBRouter)
	h.addArea("ra-dem", FeatureElevation)
	for _, id := range []string{"ra-tiles", "ra-seg", "ra-dem"} {
		h.settle(id)
	}
	tx := txDB{h.tx}

	before := h.area("ra-tiles")
	a, err := RequestRebuildOutdated(ctx, tx, "ra-tiles", ActionOptions{IgnoreDisk: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.RequestedOps, []Op{OpRebuildOutdated}) || a.DesiredRev != before.DesiredRev+1 ||
		a.ManualRequestedAt == nil || !a.ManualIgnoreDisk {
		t.Fatalf("area %+v", a)
	}
	again, err := RequestRebuildOutdated(ctx, tx, "ra-tiles", ActionOptions{})
	if err != nil || again.DesiredRev != a.DesiredRev || !slices.Equal(again.RequestedOps, a.RequestedOps) {
		t.Fatalf("asked again: %+v, %v", again, err)
	}

	// Downloaded segments are checked upstream: offered for BRouter routing
	// alone, in either segment mode.
	if _, err := RequestRebuildOutdated(ctx, tx, "ra-seg", ActionOptions{}); err != nil {
		t.Fatalf("segments: %v", err)
	}
	if _, err := RequestRebuildOutdated(ctx, tx, "ra-dem", ActionOptions{}); !errors.Is(err, ErrNothingToBuild) {
		t.Fatalf("elevation only: %v", err)
	}
	h.exec(`UPDATE geo_areas SET requested_ops = '{delete}' WHERE id = 'ra-seg'`)
	if _, err := RequestRebuildOutdated(ctx, tx, "ra-seg", ActionOptions{}); !errors.Is(err, ErrAreaDeleting) {
		t.Fatalf("deleting: %v", err)
	}
}
