package geodata

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// planCellsOf returns the cells of step over the areas of p and whether
// each area lists the step.
func planCellsOf(p Plan, step StepID) (total int, per map[string]int) {
	per = map[string]int{}
	for _, ap := range p.Areas {
		if s, ok := ap.Step(step); ok {
			per[ap.ID] = s.Cells
			total += s.Cells
		}
	}
	return total, per
}

// planPersistent sums the persistent bytes of p's steps on volume.
func planPersistent(p Plan, volume string) int64 {
	var n int64
	for _, ap := range p.Areas {
		for _, s := range ap.Steps {
			for _, v := range s.Volumes {
				if v.Name == volume {
					n += v.Persistent
				}
			}
		}
	}
	return n
}

// Areas of one preview are applied in one run, which builds or downloads a
// cell they share once: the first area of the preview counts it, a later
// one does not (its figures, the totals and the disk check). A forced
// rebuild builds the shared cells again.
func TestPlanDB_SharedCellsCountOncePerPreview(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	fs := []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter}
	neighbour := BBox{MinLon: 10.2, MinLat: 47.3, MaxLon: 10.8, MaxLat: 47.7} // cell 47_10, shared with planTestBox
	insertPlanArea(t, tx, "ps-a", planTestBox, []string{}, fs...)             // cells 47_9, 47_10
	insertPlanArea(t, tx, "ps-b", neighbour, []string{}, fs...)
	var need tasks.DiskNeed
	env := planTestEnv(tx, inventoryTestDirs(t), nil, func(_ context.Context, n tasks.DiskNeed) tasks.DiskCheck {
		need = n
		return tasks.DiskCheck{OK: true}
	})
	alone := func(id string) Plan {
		t.Helper()
		p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	pa, pb := alone("ps-a"), alone("ps-b")

	p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: "ps-a"}, {Op: ChangeReimport, ID: "ps-b"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []StepID{StepDEMDownload, StepCoverageBuild, StepRoutingTiles} {
		total, per := planCellsOf(p, step)
		if total != 2 || per["ps-a"] != 2 || per["ps-b"] != 0 {
			t.Errorf("%s cells: total %d per area %v, want 2 (ps-a 2, ps-b 0)", step, total, per)
		}
	}
	// The elevation cell of ps-b is downloaded by ps-a: ps-b has no
	// download step; its coverage and tile steps stay (they record its
	// generation) with nothing to build.
	if _, ok := p.Areas[1].Step(StepDEMDownload); ok {
		t.Errorf("ps-b downloads elevation: %+v", p.Areas[1].Steps)
	}
	if _, ok := p.Areas[1].Step(StepCoverageBuild); !ok {
		t.Errorf("ps-b lacks its coverage step: %+v", p.Areas[1].Steps)
	}
	// Space: the union of the cells, as ps-a alone needs it; the disk check
	// gets the same.
	for _, vol := range []string{tasks.VolumeDEM, tasks.VolumeCoverage, tasks.VolumeRouting} {
		if got, want := planPersistent(p, vol), planPersistent(pa, vol); got != want || want == 0 {
			t.Errorf("%s persistent %d, want %d (ps-a alone; ps-b alone %d)", vol, got, want, planPersistent(pb, vol))
		}
		var checked int64
		for _, v := range need.Volumes {
			if v.Volume == vol {
				checked += v.Persistent
			}
		}
		if checked != planPersistent(pa, vol) {
			t.Errorf("%s disk check %d, want %d", vol, checked, planPersistent(pa, vol))
		}
	}
	// Nothing to build is no time either.
	for _, step := range []StepID{StepCoverageBuild, StepRoutingTiles} {
		alone, _ := pb.Areas[0].Step(step)
		if s, _ := p.Areas[1].Step(step); s.Seconds != 0 || alone.Seconds == 0 {
			t.Errorf("ps-b %s seconds %v (alone %v)", step, s.Seconds, alone.Seconds)
		}
	}

	// A forced rebuild of the second area builds its cells again.
	p, err = BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: "ps-a"}, {Op: ChangeRebuild, ID: "ps-b"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []StepID{StepCoverageBuild, StepRoutingTiles} {
		if total, per := planCellsOf(p, step); total != 3 || per["ps-b"] != 1 {
			t.Errorf("forced %s cells: total %d per area %v", step, total, per)
		}
	}
	// ... but the shared cell is on disk by then: no new space for it.
	if got, want := planPersistent(p, tasks.VolumeCoverage), planPersistent(pa, tasks.VolumeCoverage); got != want {
		t.Errorf("forced coverage persistent %d, want %d", got, want)
	}
}
