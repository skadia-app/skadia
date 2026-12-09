package geodata

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// storeTestTx returns a transaction that is rolled back when the test ends.
func storeTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func newTestArea(id string, features ...Feature) NewArea {
	return NewArea{
		ID: id, Kind: AreaKindCatalog, Label: "Testland " + id,
		BBox:       BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 11.8, MaxLat: 47.4},
		Features:   features,
		AutoUpdate: true,
		Sources:    []NewSource{{ID: id, PBFURL: "https://example.invalid/" + id + "-latest.osm.pbf"}},
	}
}

// settle marks every pending change of the area as applied and clears the
// manual marker, as a successful run would.
func settle(t *testing.T, tx pgx.Tx, id string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		UPDATE geo_areas SET applied_rev = desired_rev, refresh_requested_at = NULL, requested_ops = '{}',
		       manual_requested_at = NULL, manual_ignore_disk = false WHERE id = $1`, id); err != nil {
		t.Fatalf("settle: %v", err)
	}
}

func mustArea(t *testing.T, tx pgx.Tx, id string) Area {
	t.Helper()
	a, err := GetArea(context.Background(), tx, id)
	if err != nil {
		t.Fatalf("get area %s: %v", id, err)
	}
	return a
}

func TestStore_CreateArea(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()

	a, err := CreateArea(ctx, tx, newTestArea("st-create", FeatureOSMData, FeatureElevation), ActionOptions{IgnoreDisk: true})
	if err != nil {
		t.Fatalf("CreateArea: %v", err)
	}
	if a.DesiredRev != 1 || a.AppliedRev != 0 || !a.Pending() {
		t.Fatalf("revisions = %d/%d", a.DesiredRev, a.AppliedRev)
	}
	if a.ManualRequestedAt == nil || !a.ManualIgnoreDisk {
		t.Fatalf("manual marker = %v, %v", a.ManualRequestedAt, a.ManualIgnoreDisk)
	}
	if len(a.Categories) != 0 || !slices.Equal(a.EffectiveCategories(), osm.CategoryIDs()) {
		t.Fatalf("categories = %v", a.Categories)
	}
	if !slices.Equal(a.SourceIDs, []string{"st-create"}) || !slices.Equal(a.Features, []Feature{FeatureOSMData, FeatureElevation}) {
		t.Fatalf("sources %v features %v", a.SourceIDs, a.Features)
	}
	s, err := GetSource(ctx, tx, "st-create")
	if err != nil || s.State != SourceKnown || s.PBFURL != "https://example.invalid/st-create-latest.osm.pbf" {
		t.Fatalf("source = %+v, %v", s, err)
	}

	if _, err := CreateArea(ctx, tx, newTestArea("st-create", FeatureOSMData), ActionOptions{}); !errors.Is(err, ErrAreaExists) {
		t.Fatalf("duplicate = %v, want ErrAreaExists", err)
	}
	bad := newTestArea("st-bad", FeatureOSMData)
	bad.ID = "St_Bad"
	if _, err := CreateArea(ctx, tx, bad, ActionOptions{}); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("invalid id = %v", err)
	}
	bad = newTestArea("st-bad", FeatureOSMData)
	bad.BBox = BBox{MinLon: 1, MinLat: 1, MaxLon: 1, MaxLat: 2}
	if _, err := CreateArea(ctx, tx, bad, ActionOptions{}); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("invalid bbox = %v", err)
	}
	var fe *FeatureError
	if _, err := CreateArea(ctx, tx, newTestArea("st-bad", FeatureCoverage), ActionOptions{}); !errors.As(err, &fe) {
		t.Fatalf("requirement = %v", err)
	}
	cats := newTestArea("st-bad", FeatureOSMData)
	cats.Categories = []string{"ways", "nope"}
	var ce *CategoryError
	if _, err := CreateArea(ctx, tx, cats, ActionOptions{}); !errors.As(err, &ce) {
		t.Fatalf("category = %v", err)
	}
	if _, err := GetArea(ctx, tx, "st-bad"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected area stored: %v", err)
	}
}

func TestStore_RenameAndAutoUpdateSetNoMarker(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-label", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-label")

	label, off := "Neuer Name", false
	a, err := PatchArea(ctx, tx, "st-label", AreaPatch{Label: &label, AutoUpdate: &off}, ActionOptions{IgnoreDisk: true})
	if err != nil {
		t.Fatalf("PatchArea: %v", err)
	}
	if a.Label != label || a.AutoUpdate || a.DesiredRev != 1 || a.Pending() || a.ManualRequestedAt != nil || a.ManualIgnoreDisk {
		t.Fatalf("after rename: %+v", a)
	}
	// Same features and the full list in place of '{}' change nothing.
	all := osm.CategoryIDs()
	a, err = PatchArea(ctx, tx, "st-label", AreaPatch{Features: []Feature{FeatureOSMData}, Categories: &all}, ActionOptions{})
	if err != nil || a.DesiredRev != 1 || a.ManualRequestedAt != nil {
		t.Fatalf("no-op patch: rev %d marker %v err %v", a.DesiredRev, a.ManualRequestedAt, err)
	}
	// A rename of an area with pending work still sets no marker.
	if _, err := BumpRevision(ctx, tx, "st-label"); err != nil {
		t.Fatal(err)
	}
	label = "Noch ein Name"
	a, err = PatchArea(ctx, tx, "st-label", AreaPatch{Label: &label}, ActionOptions{})
	if err != nil || a.ManualRequestedAt != nil {
		t.Fatalf("rename while pending: marker %v err %v", a.ManualRequestedAt, err)
	}
	empty := "  "
	if _, err := PatchArea(ctx, tx, "st-label", AreaPatch{Label: &empty}, ActionOptions{}); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("empty label = %v", err)
	}
}

func TestStore_PatchFeaturesAndCategoriesBump(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-feat", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-feat")

	a, err := PatchArea(ctx, tx, "st-feat", AreaPatch{Features: []Feature{FeatureCoverage, FeatureOSMData}}, ActionOptions{IgnoreDisk: true})
	if err != nil {
		t.Fatalf("add coverage: %v", err)
	}
	if a.DesiredRev != 2 || !a.Pending() || a.ManualRequestedAt == nil || !a.ManualIgnoreDisk || len(a.RequestedOps) != 0 {
		t.Fatalf("after feature change: %+v", a)
	}
	settle(t, tx, "st-feat")

	sub := []string{"routes", "ways"}
	a, err = PatchArea(ctx, tx, "st-feat", AreaPatch{Categories: &sub}, ActionOptions{})
	if err != nil || a.DesiredRev != 3 || a.ManualRequestedAt == nil || a.ManualIgnoreDisk || !slices.Equal(a.Categories, []string{"ways", "routes"}) {
		t.Fatalf("category change: %+v, %v", a, err)
	}
	settle(t, tx, "st-feat")
	none := []string{}
	a, err = PatchArea(ctx, tx, "st-feat", AreaPatch{Categories: &none}, ActionOptions{})
	if err != nil || a.DesiredRev != 4 || len(a.Categories) != 0 {
		t.Fatalf("back to all: %+v, %v", a, err)
	}

	var fe *FeatureError
	if _, err := PatchArea(ctx, tx, "st-feat", AreaPatch{Features: []Feature{FeatureCoverage}}, ActionOptions{}); !errors.As(err, &fe) || fe.Code != CodeRequirementMissing {
		t.Fatalf("requirement = %v", err)
	}
	if _, err := PatchArea(ctx, tx, "st-missing", AreaPatch{}, ActionOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing area = %v", err)
	}
}

func TestStore_RemoveOSMAndTakeBack(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-osm", FeatureOSMData, FeatureElevation, FeatureCoverage), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-osm")
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET osm_generation = 1 WHERE id = 'st-osm'`); err != nil {
		t.Fatal(err)
	}

	elevationOnly := []Feature{FeatureElevation}
	if _, err := PatchArea(ctx, tx, "st-osm", AreaPatch{Features: elevationOnly}, ActionOptions{}); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("without confirmation = %v", err)
	}
	if a := mustArea(t, tx, "st-osm"); a.DesiredRev != 1 || len(a.RequestedOps) != 0 {
		t.Fatalf("refused patch changed the area: %+v", a)
	}
	a, err := PatchArea(ctx, tx, "st-osm", AreaPatch{Features: elevationOnly, ConfirmRemoveOSM: true}, ActionOptions{})
	if err != nil || !slices.Equal(a.RequestedOps, []Op{OpRemoveOSM}) || a.DesiredRev != 2 || a.HasFeature(FeatureOSMData) {
		t.Fatalf("remove osm_data: %+v, %v", a, err)
	}
	// Selecting osm_data again before the run takes remove_osm back.
	a, err = PatchArea(ctx, tx, "st-osm", AreaPatch{Features: []Feature{FeatureOSMData, FeatureElevation}}, ActionOptions{})
	if err != nil || len(a.RequestedOps) != 0 || a.DesiredRev != 3 || !a.HasFeature(FeatureOSMData) {
		t.Fatalf("take back: %+v, %v", a, err)
	}
	// Other ops survive a take-back.
	if err := AddOps(ctx, tx, "st-osm", OpReimport); err != nil {
		t.Fatal(err)
	}
	if _, err := PatchArea(ctx, tx, "st-osm", AreaPatch{Features: elevationOnly, ConfirmRemoveOSM: true}, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	a, err = PatchArea(ctx, tx, "st-osm", AreaPatch{Features: []Feature{FeatureOSMData, FeatureElevation}}, ActionOptions{})
	if err != nil || !slices.Equal(a.RequestedOps, []Op{OpReimport}) {
		t.Fatalf("take back with reimport: %v, %v", a.RequestedOps, err)
	}
}

// Taking osm_data from an area that has nothing to delete needs no
// confirmation and no removal step.
func TestStore_RemoveOSMWithoutData(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-nodata", FeatureOSMData, FeatureElevation), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	a, err := PatchArea(ctx, tx, "st-nodata", AreaPatch{Features: []Feature{FeatureElevation}}, ActionOptions{})
	if err != nil || len(a.RequestedOps) != 0 || a.HasFeature(FeatureOSMData) {
		t.Fatalf("never imported: %+v, %v", a, err)
	}
	// A source file of its own on disk is deleted: that needs the removal.
	if _, err := PatchArea(ctx, tx, "st-nodata", AreaPatch{Features: []Feature{FeatureOSMData, FeatureElevation}}, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_sources SET state = 'present', size_bytes = 10 WHERE id = 'st-nodata'`); err != nil {
		t.Fatal(err)
	}
	if _, err := PatchArea(ctx, tx, "st-nodata", AreaPatch{Features: []Feature{FeatureElevation}}, ActionOptions{}); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("own source on disk = %v", err)
	}
	// The same file listed by another area (a rectangle) is kept: nothing
	// to delete.
	if err := InsertAreaRow(ctx, tx, Area{ID: "area-5d0a7a02", Kind: AreaKindBBox, Label: "Rectangle",
		BBox: BBox{MinLon: 10.5, MinLat: 46.8, MaxLon: 11, MaxLat: 47.1}, Features: []Feature{FeatureOSMData},
		SourceIDs: []string{"st-nodata"}, AutoUpdate: true, DesiredRev: 1}); err != nil {
		t.Fatal(err)
	}
	a, err = PatchArea(ctx, tx, "st-nodata", AreaPatch{Features: []Feature{FeatureElevation}}, ActionOptions{})
	if err != nil || len(a.RequestedOps) != 0 {
		t.Fatalf("shared source: %+v, %v", a, err)
	}
}

// Requests for work that the running attempt has captured already are
// refused; other requests stay allowed during a run.
func TestStore_ReRequestsDuringRun(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-rereq", FeatureOSMData, FeatureCoverage), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-rereq")
	jobID := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, 'system', 'st_geodata_test', 'running')`, jobID); err != nil {
		t.Fatal(err)
	}
	run := func(attempt string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `UPDATE geo_areas SET working_job_id = $2, attempt = $3::jsonb WHERE id = $1`,
			"st-rereq", jobID, attempt); err != nil {
			t.Fatal(err)
		}
	}
	run(`{"rev": 2, "refresh_at": "2026-12-08T10:00:00Z", "ops": ["reimport", "rebuild", "redownload"]}`)
	for name, fn := range map[string]func(context.Context, DB, string, ActionOptions) (Area, error){
		"refresh": RequestRefresh, "redownload": RequestRedownload, "rebuild": RequestRebuild, "reimport": RequestReimport,
	} {
		if _, err := fn(ctx, tx, "st-rereq", ActionOptions{}); !errors.Is(err, ErrAreaWorking) {
			t.Errorf("%s during a run holding it = %v", name, err)
		}
	}
	// The preview answers alike.
	env := PlanEnv{DB: tx, Volumes: Volumes{}, CheckDisk: okCheck}
	if _, err := BuildPlan(ctx, env, []PlanChange{{Op: ChangeReimport, ID: "st-rereq"}}); !errors.Is(err, ErrAreaWorking) {
		t.Errorf("preview of a re-request = %v", err)
	}

	// A run that holds none of them lets them through.
	run(`{"rev": 2}`)
	for name, fn := range map[string]func(context.Context, DB, string, ActionOptions) (Area, error){
		"refresh": RequestRefresh, "redownload": RequestRedownload, "rebuild": RequestRebuild, "reimport": RequestReimport,
	} {
		if _, err := fn(ctx, tx, "st-rereq", ActionOptions{}); err != nil {
			t.Errorf("%s during a run without it = %v", name, err)
		}
	}

	// Selecting osm_data again while the run removes the map data.
	settle(t, tx, "st-rereq")
	if _, err := PatchArea(ctx, tx, "st-rereq", AreaPatch{Features: []Feature{FeatureElevation}, ConfirmRemoveOSM: true},
		ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	run(`{"rev": 3, "ops": ["remove_osm"]}`)
	if _, err := PatchArea(ctx, tx, "st-rereq", AreaPatch{Features: []Feature{FeatureOSMData, FeatureElevation}}, ActionOptions{}); !errors.Is(err, ErrAreaWorking) {
		t.Fatalf("re-select during removal = %v", err)
	}
	// Once the run ended, the take-back works.
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET status = 'completed' WHERE id = $1`, jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := PatchArea(ctx, tx, "st-rereq", AreaPatch{Features: []Feature{FeatureOSMData, FeatureElevation}}, ActionOptions{}); err != nil {
		t.Fatalf("re-select after the run = %v", err)
	}
}

func TestStore_RowActions(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-act", FeatureOSMData, FeatureElevation, FeatureCoverage), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-act")

	a, err := RequestRefresh(ctx, tx, "st-act", ActionOptions{IgnoreDisk: true})
	if err != nil || a.RefreshRequestedAt == nil || a.DesiredRev != 1 || a.ManualRequestedAt == nil || !a.ManualIgnoreDisk {
		t.Fatalf("refresh: %+v, %v", a, err)
	}
	// A later action overwrites the marker and the override.
	a, err = RequestReimport(ctx, tx, "st-act", ActionOptions{})
	if err != nil || a.DesiredRev != 2 || !slices.Equal(a.RequestedOps, []Op{OpReimport}) || a.ManualIgnoreDisk {
		t.Fatalf("reimport: %+v, %v", a, err)
	}
	a, err = RequestRebuild(ctx, tx, "st-act", ActionOptions{})
	if err != nil || a.DesiredRev != 3 || !slices.Equal(a.RequestedOps, []Op{OpReimport, OpRebuild}) {
		t.Fatalf("rebuild: %+v, %v", a, err)
	}
	a, err = RequestRedownload(ctx, tx, "st-act", ActionOptions{})
	if err != nil || a.DesiredRev != 3 || !slices.Equal(a.RequestedOps, []Op{OpReimport, OpRebuild, OpRedownload}) || a.RefreshRequestedAt == nil {
		t.Fatalf("redownload: %+v, %v", a, err)
	}
	a, err = RequestRedownload(ctx, tx, "st-act", ActionOptions{})
	if err != nil || len(a.RequestedOps) != 3 {
		t.Fatalf("redownload twice: %v, %v", a.RequestedOps, err)
	}

	if _, err := CreateArea(ctx, tx, newTestArea("st-route", FeatureRoutingBRouter), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	for name, fn := range map[string]func(context.Context, DB, string, ActionOptions) (Area, error){
		"refresh": RequestRefresh, "redownload": RequestRedownload, "reimport": RequestReimport,
	} {
		if _, err := fn(ctx, tx, "st-route", ActionOptions{}); !errors.Is(err, ErrNoOSMData) {
			t.Errorf("%s on routing-only area = %v", name, err)
		}
	}
	if _, err := RequestRebuild(ctx, tx, "st-route", ActionOptions{}); !errors.Is(err, ErrNothingToBuild) {
		t.Errorf("rebuild on routing-only area = %v", err)
	}
	// Segments built here are derived data: the rebuild builds them again.
	a, err = RequestRebuild(ctx, tx, "st-route", ActionOptions{BuildsSegments: true})
	if err != nil || !slices.Equal(a.RequestedOps, []Op{OpRebuild}) {
		t.Errorf("rebuild on routing-only area in build mode = %+v, %v", a.RequestedOps, err)
	}
}

func TestStore_DeleteAndRetry(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-del", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-del")

	if _, err := Retry(ctx, tx, "st-del", ActionOptions{}); !errors.Is(err, ErrNothingPending) {
		t.Fatalf("retry without work = %v", err)
	}

	jobID := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, 'system', 'st_geodata_test', 'running')`, jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET working_job_id = $2, working_step = 'osm_import' WHERE id = $1`, "st-del", jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestDelete(ctx, tx, "st-del", ActionOptions{}); !errors.Is(err, ErrAreaWorking) {
		t.Fatalf("delete while working = %v", err)
	}
	// A working_job_id of an ended job does not block.
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1`, jobID); err != nil {
		t.Fatal(err)
	}
	a, err := RequestDelete(ctx, tx, "st-del", ActionOptions{})
	if err != nil || !slices.Equal(a.RequestedOps, []Op{OpDelete}) || a.DesiredRev != 2 || a.ManualRequestedAt == nil {
		t.Fatalf("delete: %+v, %v", a, err)
	}
	a, err = RequestDelete(ctx, tx, "st-del", ActionOptions{})
	if err != nil || a.DesiredRev != 2 || len(a.RequestedOps) != 1 {
		t.Fatalf("delete twice: %+v, %v", a, err)
	}
	label := "x"
	if _, err := PatchArea(ctx, tx, "st-del", AreaPatch{Label: &label}, ActionOptions{}); !errors.Is(err, ErrAreaDeleting) {
		t.Fatalf("patch while deleting = %v", err)
	}
	if _, err := RequestRefresh(ctx, tx, "st-del", ActionOptions{}); !errors.Is(err, ErrAreaDeleting) {
		t.Fatalf("refresh while deleting = %v", err)
	}

	// Retry keeps the attempt and clears the error and the wait.
	if _, err := tx.Exec(ctx, `
		UPDATE geo_areas SET manual_requested_at = NULL, last_error = '{"code":"cancelled","step":"osm_remove"}',
		       next_attempt_at = now() + interval '1 day', attempt = '{"rev":2,"done":["osm_remove"]}'
		 WHERE id = $1`, "st-del"); err != nil {
		t.Fatal(err)
	}
	a, err = Retry(ctx, tx, "st-del", ActionOptions{IgnoreDisk: true})
	if err != nil || a.LastError != nil || a.NextAttemptAt != nil || a.ManualRequestedAt == nil || !a.ManualIgnoreDisk {
		t.Fatalf("retry: %+v, %v", a, err)
	}
	if a.Attempt.Rev != 2 || !a.Attempt.IsDone("osm_remove") || a.DesiredRev != 2 {
		t.Fatalf("retry changed the attempt or revision: %+v", a.Attempt)
	}
}

func TestStore_LowLevelAndRoundTrip(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()

	seq := int64(4760)
	ts := time.Date(2026, 4, 21, 0, 30, 0, 0, time.UTC)
	started := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	job := uuid.NewString()
	step := "coverage_build"
	in := Area{
		ID: "st-row", Kind: AreaKindCatalog, Label: "Row", BBox: BBox{MinLon: 9.47, MinLat: 47.05, MaxLon: 9.64, MaxLat: 47.27},
		Features: []Feature{FeatureCoverage, FeatureOSMData}, Categories: []string{"ways"}, SourceIDs: []string{"st-row"},
		AutoUpdate: true, DesiredRev: 3, AppliedRev: 2, RequestedOps: []Op{OpRebuild, OpReimport},
		Attempt: Attempt{Rev: 3, Ops: []Op{OpReimport, OpRebuild}, Done: []string{"source_fetch"},
			StepStarted: map[string]time.Time{"osm_import": started}, DEMAdded: true,
			Stats: map[string]StepStats{"source_fetch": {Seconds: 12.5, VolumeBytes: map[string]int64{"osm": 1000}, SourceBytes: 1000}}},
		OSMGeneration: 1, EnrichedGeneration: 1, OSMSourceTimestamp: &ts,
		OSMImportedSources: map[string]ImportedSource{"st-row": {Sequence: &seq, SourceTimestamp: &ts}},
		DerivedGeneration:  map[Feature]int64{FeatureCoverage: 1},
		WorkingJobID:       &job, WorkingStep: &step,
		LastError:    &ErrorInfo{Code: CodeFailedBeforeAdoption, Step: "osm_import", Params: map[string]any{"n": float64(2)}},
		LastRunStats: map[string]StepStats{"osm_import": {Seconds: 767, DBBytes: 5000, DBPeakBytes: 9000, SourceBytes: 1000}},
	}
	if err := InsertAreaRow(ctx, tx, in); err != nil {
		t.Fatalf("InsertAreaRow: %v", err)
	}
	if err := InsertAreaRow(ctx, tx, in); !errors.Is(err, ErrAreaExists) {
		t.Fatalf("duplicate = %v", err)
	}
	got := mustArea(t, tx, "st-row")
	if !slices.Equal(got.Features, []Feature{FeatureOSMData, FeatureCoverage}) || !slices.Equal(got.RequestedOps, []Op{OpReimport, OpRebuild}) {
		t.Fatalf("features %v ops %v", got.Features, got.RequestedOps)
	}
	if !got.Attempt.Matches(3, nil, []Op{OpRebuild, OpReimport}) || got.Attempt.Matches(3, &ts, got.RequestedOps) || got.Attempt.Matches(4, nil, got.RequestedOps) {
		t.Fatalf("attempt match: %+v", got.Attempt)
	}
	if !got.Attempt.StepStarted["osm_import"].Equal(started) || !got.Attempt.DEMAdded || got.Attempt.Stats["source_fetch"].VolumeBytes["osm"] != 1000 {
		t.Fatalf("attempt = %+v", got.Attempt)
	}
	if s := got.OSMImportedSources["st-row"]; s.Sequence == nil || *s.Sequence != seq || !s.SourceTimestamp.Equal(ts) {
		t.Fatalf("imported sources = %+v", got.OSMImportedSources)
	}
	if got.DerivedGeneration[FeatureCoverage] != 1 || got.WorkingJobID == nil || *got.WorkingJobID != job || *got.WorkingStep != step {
		t.Fatalf("derived %v working %v", got.DerivedGeneration, got.WorkingJobID)
	}
	if got.LastError == nil || got.LastError.Code != CodeFailedBeforeAdoption || got.LastError.Params["n"] != float64(2) {
		t.Fatalf("last error = %+v", got.LastError)
	}
	if got.LastRunStats["osm_import"].DBPeakBytes != 9000 {
		t.Fatalf("stats = %+v", got.LastRunStats)
	}

	rev, err := BumpRevision(ctx, tx, "st-row")
	if err != nil || rev != 4 {
		t.Fatalf("BumpRevision = %d, %v", rev, err)
	}
	if _, err := BumpRevision(ctx, tx, "st-none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bump missing = %v", err)
	}
	if err := AddOps(ctx, tx, "st-row", OpDelete, OpReimport, OpRemoveOSM); err != nil {
		t.Fatal(err)
	}
	if got := mustArea(t, tx, "st-row"); !slices.Equal(got.RequestedOps, []Op{OpReimport, OpRebuild, OpDelete, OpRemoveOSM}) || got.ManualRequestedAt != nil {
		t.Fatalf("AddOps = %v marker %v", got.RequestedOps, got.ManualRequestedAt)
	}
	if err := AddOps(ctx, tx, "st-row", Op("refresh")); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("unknown op = %v", err)
	}
	if err := AddOps(ctx, tx, "st-none", OpReimport); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AddOps missing = %v", err)
	}
	areas, err := ListAreas(ctx, tx)
	if err != nil || !slices.ContainsFunc(areas, func(a Area) bool { return a.ID == "st-row" }) {
		t.Fatalf("ListAreas = %d areas, %v", len(areas), err)
	}
}

func TestStore_SourcesAndArtifacts(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()

	if err := EnsureSource(ctx, tx, "st-src", "https://example.invalid/a.osm.pbf"); err != nil {
		t.Fatal(err)
	}
	size, seq := int64(3372150), int64(4758)
	ts := time.Date(2026, 4, 20, 23, 37, 0, 0, time.UTC)
	repl := "https://example.invalid/updates"
	if err := UpsertSource(ctx, tx, Source{ID: "st-src", PBFURL: "https://example.invalid/b.osm.pbf", ReplicationURL: &repl,
		State: SourcePresent, SizeBytes: &size, Sequence: &seq, SourceTimestamp: &ts, PatchedAt: &ts,
		Error: &ErrorInfo{Code: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSource(ctx, tx, "st-src", "https://example.invalid/c.osm.pbf"); err != nil {
		t.Fatal(err)
	}
	s, err := GetSource(ctx, tx, "st-src")
	if err != nil || s.State != SourcePresent || s.PBFURL != "https://example.invalid/b.osm.pbf" || *s.Sequence != seq ||
		!s.SourceTimestamp.Equal(ts) || *s.ReplicationURL != repl || s.Error == nil || s.Error.Code != "x" {
		t.Fatalf("source = %+v, %v", s, err)
	}
	if err := EnsureSource(ctx, tx, "st-src2", "https://example.invalid/d.osm.pbf"); err != nil {
		t.Fatal(err)
	}
	list, err := ListSources(ctx, tx, []string{"st-src2", "st-src"})
	if err != nil || len(list) != 2 || list[0].ID != "st-src" || list[1].ID != "st-src2" {
		t.Fatalf("ListSources = %+v, %v", list, err)
	}
	if all, err := ListSources(ctx, tx, nil); err != nil || len(all) < 2 {
		t.Fatalf("ListSources(nil) = %d, %v", len(all), err)
	}
	if _, err := GetSource(ctx, tx, "st-none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing source = %v", err)
	}
	if err := EnsureSource(ctx, tx, "../x", "u"); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("invalid source id = %v", err)
	}

	origin := OriginDownload
	sz := int64(25_934_402)
	if err := UpsertArtifacts(ctx, tx, []Artifact{
		{Kind: KindDEMCell, Cell: "N88E170", State: ArtifactPresent, Origin: &origin, SizeBytes: &sz},
		{Kind: KindDEMCell, Cell: "N88E171", State: ArtifactEmpty, Origin: &origin},
		{Kind: KindDEMCell, Cell: "N88E172", State: ArtifactFailed, Error: &ErrorInfo{Code: "http_500"}},
		{Kind: KindRoutingLandmarks, Cell: LandmarksCell, State: ArtifactPresent},
	}); err != nil {
		t.Fatalf("UpsertArtifacts: %v", err)
	}
	// A retry that succeeds replaces the failed row.
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindDEMCell, Cell: "N88E172", State: ArtifactPresent, Origin: &origin}}); err != nil {
		t.Fatal(err)
	}
	cells := []string{"N88E170", "N88E171", "N88E172", "N88E173"}
	arts, err := ListArtifacts(ctx, tx, KindDEMCell, cells)
	if err != nil || len(arts) != 3 || *arts["N88E170"].SizeBytes != sz || arts["N88E172"].Error != nil || arts["N88E172"].State != ArtifactPresent {
		t.Fatalf("ListArtifacts = %+v, %v", arts, err)
	}
	c, err := CountCells(ctx, tx, KindDEMCell, cells)
	if err != nil || c != (CellCounts{Present: 2, Empty: 1, Failed: 0, Total: 4}) {
		t.Fatalf("CountCells = %+v, %v", c, err)
	}
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindDEMCell, Cell: "../N88E170", State: ArtifactPresent}}); err == nil {
		t.Fatal("invalid cell id accepted")
	}
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindDEMCell, Cell: "N88E170", State: "missing"}}); err == nil {
		t.Fatal("invalid state accepted")
	}
}

func TestStore_ArtifactCleanupAndVersions(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()

	origin := OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{
		{Kind: KindRoutingTile, Cell: "88_170", State: ArtifactPresent, Origin: &origin},
		{Kind: KindRoutingTile, Cell: "88_171", State: ArtifactEmpty, Origin: &origin},
		{Kind: KindCoverageTile, Cell: "88_170", State: ArtifactPresent, Origin: &origin},
	}); err != nil {
		t.Fatal(err)
	}

	if err := SetInputVersions(ctx, tx, KindRoutingTile, map[string]string{"88_170": "v-a", "88_171": "v-b"}); err != nil {
		t.Fatalf("SetInputVersions: %v", err)
	}
	if err := SetInputVersions(ctx, tx, KindRoutingTile, map[string]string{"88_172": "v-c"}); err == nil {
		t.Fatal("version for a cell without row accepted")
	}
	if err := SetInputVersions(ctx, tx, KindRoutingTile, map[string]string{"88_170": ""}); err == nil {
		t.Fatal("empty version accepted")
	}
	if err := SetInputVersions(ctx, tx, KindRoutingTile, map[string]string{"../88_170": "v"}); err == nil {
		t.Fatal("invalid cell id accepted")
	}
	arts, err := ListArtifacts(ctx, tx, KindRoutingTile, []string{"88_170", "88_171"})
	if err != nil || arts["88_170"].InputVersion == nil || *arts["88_170"].InputVersion != "v-a" ||
		arts["88_171"].InputVersion == nil || *arts["88_171"].InputVersion != "v-b" {
		t.Fatalf("versions after SetInputVersions = %+v, %v", arts, err)
	}

	n, err := RequestCleanup(ctx, tx, KindRoutingTile, []string{"88_170", "88_172"})
	if err != nil || n != 1 {
		t.Fatalf("RequestCleanup = %d, %v; want 1", n, err)
	}
	if _, err := RequestCleanup(ctx, tx, KindRoutingTile, []string{"*"}); err == nil {
		t.Fatal("wildcard cell accepted")
	}
	arts, _ = ListArtifacts(ctx, tx, KindRoutingTile, []string{"88_170"})
	first := arts["88_170"].CleanupRequestedAt
	if first == nil {
		t.Fatal("cleanup_requested_at not set")
	}
	// A second request keeps the time of the first.
	if _, err := RequestCleanup(ctx, tx, KindRoutingTile, []string{"88_170"}); err != nil {
		t.Fatal(err)
	}

	all, err := ListAllArtifacts(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	var mine []Artifact
	for _, a := range all {
		if a.Cell == "88_170" || a.Cell == "88_171" {
			mine = append(mine, a)
		}
	}
	if len(mine) != 3 || mine[0].Kind != KindCoverageTile || mine[1].Cell != "88_170" || mine[2].Cell != "88_171" ||
		mine[1].CleanupRequestedAt == nil || !mine[1].CleanupRequestedAt.Equal(*first) || mine[0].CleanupRequestedAt != nil {
		t.Fatalf("ListAllArtifacts rows = %+v", mine)
	}

	// Writing the row again (a step wrote the cell) takes the request back;
	// so does clearing it.
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: "88_170", State: ArtifactPresent, Origin: &origin}}); err != nil {
		t.Fatal(err)
	}
	arts, _ = ListArtifacts(ctx, tx, KindRoutingTile, []string{"88_170"})
	if arts["88_170"].CleanupRequestedAt != nil {
		t.Fatal("upsert kept the cleanup request")
	}
	if _, err := RequestCleanup(ctx, tx, KindRoutingTile, []string{"88_170"}); err != nil {
		t.Fatal(err)
	}
	if err := ClearCleanupRequest(ctx, tx, KindRoutingTile, []string{"88_170"}); err != nil {
		t.Fatal(err)
	}
	arts, _ = ListArtifacts(ctx, tx, KindRoutingTile, []string{"88_170"})
	if arts["88_170"].CleanupRequestedAt != nil {
		t.Fatal("cleanup request not cleared")
	}

	if ok, err := DeleteArtifactRow(ctx, tx, KindRoutingTile, "88_170"); err != nil || !ok {
		t.Fatalf("DeleteArtifactRow = %v, %v", ok, err)
	}
	if ok, err := DeleteArtifactRow(ctx, tx, KindRoutingTile, "88_170"); err != nil || ok {
		t.Fatalf("DeleteArtifactRow of a missing row = %v, %v", ok, err)
	}
	if _, err := DeleteArtifactRow(ctx, tx, KindRoutingTile, "../88_170"); err == nil {
		t.Fatal("invalid cell id accepted")
	}
	arts, _ = ListArtifacts(ctx, tx, KindCoverageTile, []string{"88_170"})
	if len(arts) != 1 {
		t.Fatal("deleting a routing tile row removed the coverage row")
	}
}

func TestStore_EditArea(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-edit", FeatureOSMData, FeatureElevation), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-edit")
	notOffered := map[string]bool{}
	configured := func(c string) bool { return !notOffered[c] }

	// A set and a change of features together are refused.
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{Features: []string{"osm_data"}, AddFeatures: []string{"coverage"}},
		configured, ActionOptions{}); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("set and change = %v", err)
	}
	var fe *FeatureError
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{Features: []string{"osm_data", "sea"}}, configured,
		ActionOptions{}); !errors.As(err, &fe) || fe.Code != CodeUnknownFeature {
		t.Fatalf("unknown feature = %v", err)
	}
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{Features: []string{}}, configured,
		ActionOptions{}); !errors.As(err, &fe) || fe.Code != CodeNoFeature {
		t.Fatalf("empty set = %v", err)
	}

	// A feature the area gains must be offered; one it keeps need not be.
	notOffered[capabilities.KeyCoverage] = true
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{Features: []string{"osm_data", "elevation", "coverage"}},
		configured, ActionOptions{}); !errors.As(err, &fe) || fe.Code != CodeFeatureNotOffered || fe.Feature != FeatureCoverage {
		t.Fatalf("not offered = %v", err)
	}
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{AddFeatures: []string{"coverage"}},
		configured, ActionOptions{}); !errors.As(err, &fe) || fe.Code != CodeFeatureNotOffered {
		t.Fatalf("not offered as a change = %v", err)
	}
	// nil configured skips the check.
	a, err := EditArea(ctx, tx, "st-edit", EditRequest{AddFeatures: []string{"coverage"}}, nil, ActionOptions{IgnoreDisk: true})
	if err != nil || !slices.Equal(a.Features, []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage}) {
		t.Fatalf("add without check: %+v, %v", a.Features, err)
	}
	// An admin's edit sets the manual marker.
	if a.ManualRequestedAt == nil || !a.ManualIgnoreDisk || a.DesiredRev != 2 {
		t.Fatalf("admin edit: marker %v/%v, rev %d", a.ManualRequestedAt, a.ManualIgnoreDisk, a.DesiredRev)
	}
	a, err = EditArea(ctx, tx, "st-edit", EditRequest{Features: []string{"osm_data", "elevation", "coverage"}, Label: new("Kept")},
		configured, ActionOptions{})
	if err != nil || a.Label != "Kept" || a.DesiredRev != 2 {
		t.Fatalf("keeping a feature no longer offered: %+v, %v", a, err)
	}

	// The change is computed on the stored set: removing osm_data while
	// coverage stays breaks a requirement.
	settle(t, tx, "st-edit")
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{RemoveFeatures: []string{"osm_data"}, ConfirmRemoveOSM: true},
		configured, ActionOptions{}); !errors.As(err, &fe) || fe.Code != CodeRequirementMissing {
		t.Fatalf("requirement = %v", err)
	}
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{AddFeatures: []string{"elevation"}, RemoveFeatures: []string{"elevation"}},
		configured, ActionOptions{}); !errors.As(err, &fe) || fe.Code != CodeDuplicateFeature {
		t.Fatalf("added and removed = %v", err)
	}
	// An automatic edit bumps without the marker.
	a, err = EditArea(ctx, tx, "st-edit", EditRequest{RemoveFeatures: []string{"coverage", "routing_brouter"}}, configured,
		ActionOptions{Automatic: true, IgnoreDisk: true})
	if err != nil || !slices.Equal(a.Features, []Feature{FeatureOSMData, FeatureElevation}) || a.DesiredRev != 3 ||
		!a.Pending() || a.ManualRequestedAt != nil || a.ManualIgnoreDisk {
		t.Fatalf("automatic edit: %+v, %v", a, err)
	}
	// Removing osm_data needs the confirmation (the area has no data, but
	// its source file is its own and present).
	if _, err := tx.Exec(ctx, `UPDATE geo_sources SET state = 'present' WHERE id = 'st-edit'`); err != nil {
		t.Fatal(err)
	}
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{RemoveFeatures: []string{"osm_data"}}, configured,
		ActionOptions{Automatic: true}); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("remove osm_data without confirmation = %v", err)
	}
	a, err = EditArea(ctx, tx, "st-edit", EditRequest{RemoveFeatures: []string{"osm_data"}, ConfirmRemoveOSM: true}, configured,
		ActionOptions{Automatic: true})
	if err != nil || !a.HasOp(OpRemoveOSM) || a.ManualRequestedAt != nil {
		t.Fatalf("remove osm_data: %+v, %v", a, err)
	}

	// Automatic removal: no marker; asked again while it waits it is
	// refused, while an admin's request renews the marker.
	a, err = RequestDelete(ctx, tx, "st-edit", ActionOptions{Automatic: true})
	if err != nil || !a.HasOp(OpDelete) || a.ManualRequestedAt != nil {
		t.Fatalf("automatic delete: %+v, %v", a, err)
	}
	if _, err := RequestDelete(ctx, tx, "st-edit", ActionOptions{Automatic: true}); !errors.Is(err, ErrAreaDeleting) {
		t.Fatalf("automatic delete twice = %v", err)
	}
	if a, err = RequestDelete(ctx, tx, "st-edit", ActionOptions{}); err != nil || a.ManualRequestedAt == nil {
		t.Fatalf("admin delete after automatic: %+v, %v", a, err)
	}
	if _, err := EditArea(ctx, tx, "st-edit", EditRequest{Label: new("x")}, configured, ActionOptions{}); !errors.Is(err, ErrAreaDeleting) {
		t.Fatalf("edit while deleting = %v", err)
	}

	// Bound to a creation time: another one counts as missing.
	created := a.CreatedAt
	other := created.Add(time.Second)
	if _, err := Retry(ctx, tx, "st-edit", ActionOptions{CreatedAt: &other}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bound to another creation = %v", err)
	}
	if _, err := Retry(ctx, tx, "st-edit", ActionOptions{CreatedAt: &created}); err != nil {
		t.Fatalf("bound to its creation = %v", err)
	}
	if _, err := EditArea(ctx, tx, "st-missing", EditRequest{Label: new("x")}, configured, ActionOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing area = %v", err)
	}
}
