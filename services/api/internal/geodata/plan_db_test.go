package geodata

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fakeSizes is a SizeProber with fixed answers that counts its calls.
type fakeSizes struct {
	sizes map[string]int64
	calls int
}

func (f *fakeSizes) ContentLength(_ context.Context, url string) (int64, error) {
	f.calls++
	if n, ok := f.sizes[url]; ok {
		return n, nil
	}
	return 0, errors.New("no answer")
}

func planTestEnv(tx pgx.Tx, d Dirs, sizes SizeProber, check func(context.Context, tasks.DiskNeed) tasks.DiskCheck) PlanEnv {
	return PlanEnv{
		DB: tx, Volumes: Volumes{Dirs: d, Probe: fakeProbe(5 << 30)}, CheckDisk: check, Sizes: sizes,
		Now: func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
	}
}

func okCheck(context.Context, tasks.DiskNeed) tasks.DiskCheck { return tasks.DiskCheck{OK: true} }

func TestPlanDB_AddRegionProbesSizeOnce(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	url := "https://download.geofabrik.de/europe/liechtenstein-latest.osm.pbf"
	sizes := &fakeSizes{sizes: map[string]int64{url: 3 * mb}}
	var seen tasks.DiskNeed
	check := func(_ context.Context, n tasks.DiskNeed) tasks.DiskCheck {
		seen = n
		return tasks.DiskCheck{OK: false, Missing: []tasks.DiskShortfall{{Volumes: []string{tasks.VolumeOSM}, Bytes: 1}}}
	}
	env := planTestEnv(tx, d, sizes, check)
	changes := []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{Kind: AreaKindCatalog, RegionID: "liechtenstein",
		Features: []string{"osm_data", "elevation"}}}}
	p, err := BuildPlan(ctx, env, changes)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Areas) != 1 || p.Areas[0].ID != "liechtenstein" || p.OK {
		t.Fatalf("plan = %+v", p)
	}
	if p.Totals.DownloadBytes != 3*mb || p.Totals.DatabaseBytes != 2*5*3*mb {
		t.Fatalf("totals = %+v", p.Totals)
	}
	if len(p.Totals.FileSystems) != 1 || p.Totals.FileSystems[0].OK || p.Totals.FileSystems[0].FreeBytes != 5<<30 {
		t.Fatalf("file systems = %+v", p.Totals.FileSystems)
	}
	if seen.DatabasePersistent != 15*mb || len(seen.Volumes) == 0 {
		t.Fatalf("checked need = %+v", seen)
	}
	s, err := GetSource(ctx, tx, "liechtenstein")
	if err != nil || s.State != SourceKnown || s.SizeBytes == nil || *s.SizeBytes != 3*mb || s.SizeCheckedAt == nil {
		t.Fatalf("stored size = %+v %v", s, err)
	}
	// The remembered size is used for a week.
	if _, err := BuildPlan(ctx, env, changes); err != nil || sizes.calls != 1 {
		t.Fatalf("second plan: %d calls, %v", sizes.calls, err)
	}
	// Nothing else was written: no area.
	if _, err := GetArea(ctx, tx, "liechtenstein"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plan created the area: %v", err)
	}
}

func TestPlanDB_MeasuredFiguresAndLongRun(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	// A present 4.5 GB source with an adopted area, and stats of earlier runs
	// in another area.
	if err := UpsertSource(ctx, tx, Source{ID: "germany", PBFURL: "https://example.invalid/de.pbf", State: SourcePresent,
		SizeBytes: ptr(int64(4500 * mb)), Sequence: ptr(int64(1)),
		SourceTimestamp: ptr(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}); err != nil {
		t.Fatal(err)
	}
	de := adoptedArea(FeatureOSMData)
	de.ID, de.SourceIDs, de.Label = "germany", []string{"germany"}, "Deutschland"
	de.OSMImportedSources = map[string]ImportedSource{"germany": {Sequence: ptr(int64(1)),
		SourceTimestamp: ptr(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}}
	if err := InsertAreaRow(ctx, tx, de); err != nil {
		t.Fatal(err)
	}
	other := adoptedArea(FeatureOSMData)
	other.ID, other.SourceIDs = "testland-stats", []string{}
	other.LastRunStats = map[string]StepStats{
		string(StepOSMImport): {Seconds: 2000, SourceBytes: 100 * mb, DBBytes: 300 * mb, DBPeakBytes: 700 * mb},
		string(StepOSMEnrich): {Seconds: 100, SourceBytes: 100 * mb},
	}
	if err := InsertAreaRow(ctx, tx, other); err != nil {
		t.Fatal(err)
	}
	env := planTestEnv(tx, d, nil, okCheck)
	p, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: "germany"}})
	if err != nil {
		t.Fatal(err)
	}
	ap := p.Areas[0]
	imp := findStep(t, ap, StepOSMImport)
	if imp.Basis != BasisMeasured || imp.DatabaseTransient != 7*4500*mb || imp.DatabasePersistent != 0 {
		t.Fatalf("import = %+v", imp)
	}
	// 20 s/MB import + 1 s/MB enrichment, every step measured.
	if ap.Basis != BasisMeasured || ap.Seconds != 21*4500 {
		t.Fatalf("duration = %v %s", ap.Seconds, ap.Basis)
	}
	if !p.OK || len(p.Warnings) != 1 || p.Warnings[0].Code != WarnLongRun {
		t.Fatalf("ok %v warnings %+v", p.OK, p.Warnings)
	}
	if got := TimeLimit(nil, ap); got != 3*94500*time.Second {
		t.Fatalf("time limit = %v", got)
	}

	// The stored area as the apply run sees it: nothing pending, no steps.
	stored, err := PlanArea(ctx, env, mustArea(t, tx, "germany"))
	if err != nil || len(stored.Steps) != 0 {
		t.Fatalf("stored plan = %+v %v", stored, err)
	}
}
