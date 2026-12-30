package backfill

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

func activityEnrichmentsTestDB(t *testing.T) *database.DB {
	t.Helper()

	dsn := testdb.RequireSafeDSN(t)

	db, err := database.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect to test DB: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

func insertBackfillTestUser(t *testing.T, db *database.DB) string {
	t.Helper()

	userID := uuid.NewString()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')
	`, userID, "backfill_"+userID[:8], "backfill_"+userID[:8]+"@example.com")
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", userID)
	})
	return userID
}

func insertBackfillTestActivity(t *testing.T, db *database.DB, userID string, startedAt time.Time) string {
	t.Helper()

	activityID := uuid.NewString()
	// has_gps=true so the candidate predicate considers the activity at all.
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO activities (id, user_id, title, sport_type, started_at, created_at, has_gps)
		VALUES ($1, $2, $3, 'cycling', $4, $4, true)
	`, activityID, userID, "backfill test activity", startedAt)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

// TestListActivityEnrichmentBackfillCandidates_MetaRowMarksConverged verifies
// the convergence anchor: an activity with an activity_enrichment_meta row is
// considered done (regardless of which categories were materialized in
// activity_enrichments), while an activity with no meta row stays a candidate.
//
// This replaces the old "surface rows don't count as enriched" test which
// checked the legacy category-presence predicate. The category-presence
// predicate was wrong: a road-bike ride on asphalt has zero SAC/MTB/VF
// content and would never get those rows materialized — the predicate would
// flag it as missing-scales forever, never converging.
func TestListActivityEnrichmentBackfillCandidates_MetaRowMarksConverged(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)

	pendingID := insertBackfillTestActivity(t, db, userID, time.Now().Add(-2*time.Hour))
	convergedID := insertBackfillTestActivity(t, db, userID, time.Now().Add(-time.Hour))

	_, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_enrichment_meta (activity_id, path, resample_spacing_m)
		VALUES ($1, 'sql', 25.0)
	`, convergedID)
	if err != nil {
		t.Fatalf("insert enrichment meta: %v", err)
	}

	candidates, err := listActivityEnrichmentBackfillCandidates(ctx, db, false)
	if err != nil {
		t.Fatalf("list candidates: %v", err)
	}

	if !candidateContains(candidates, pendingID) {
		t.Fatalf("pending activity %s (no meta row) should be a candidate", pendingID)
	}
	if candidateContains(candidates, convergedID) {
		t.Fatalf("activity %s with meta row should not be a candidate without force", convergedID)
	}

	forced, err := listActivityEnrichmentBackfillCandidates(ctx, db, true)
	if err != nil {
		t.Fatalf("list forced candidates: %v", err)
	}
	if !candidateContains(forced, convergedID) {
		t.Fatalf("force=true should include converged activity %s", convergedID)
	}
}

func TestRunActivityEnrichmentsBackfill_DryRunDoesNotCreateSettings(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)
	insertBackfillTestActivity(t, db, userID, time.Now())

	if err := RunActivityEnrichmentsBackfill(ctx, strictBackfillDB(t), enrichment.TrackSources{}, BackfillOptions{DryRun: true}); err != nil {
		t.Fatalf("dry-run backfill: %v", err)
	}

	var settingsRows int
	if err := db.Pool.QueryRow(ctx,
		"SELECT COUNT(*) FROM user_enrichment_settings WHERE user_id = $1", userID,
	).Scan(&settingsRows); err != nil {
		t.Fatalf("count settings: %v", err)
	}
	if settingsRows != 0 {
		t.Fatalf("dry-run should not create user_enrichment_settings, got %d rows", settingsRows)
	}
}

func TestRunActivityEnrichmentsBackfill_RefusesWhenTileBuildRunning(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)
	jobID := uuid.NewString()

	_, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status)
		VALUES ($1, $2, 'tile_build', 'running')
	`, jobID, userID)
	if err != nil {
		t.Fatalf("insert running tile_build: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id = $1", jobID)
	})

	err = RunActivityEnrichmentsBackfill(ctx, db, enrichment.TrackSources{}, BackfillOptions{DryRun: true})
	if !errors.Is(err, ErrTileBuildRunning) {
		t.Fatalf("expected ErrTileBuildRunning, got %v", err)
	}
}

func TestRunActivityEnrichmentsBackfill_RefusesWhenBackfillRunning(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)
	jobID := uuid.NewString()

	_, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status)
		VALUES ($1, $2, $3, 'running')
	`, jobID, userID, activityEnrichmentsJobType)
	if err != nil {
		t.Fatalf("insert running backfill: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id = $1", jobID)
	})

	err = RunActivityEnrichmentsBackfill(ctx, db, enrichment.TrackSources{}, BackfillOptions{DryRun: true})
	if !errors.Is(err, ErrBackfillRunning) {
		t.Fatalf("expected ErrBackfillRunning, got %v", err)
	}
}

func TestRunActivityEnrichmentsBackfill_AllowsOwnedBackgroundJob(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)
	jobID := uuid.NewString()

	_, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status)
		VALUES ($1, $2, $3, 'running')
	`, jobID, userID, activityEnrichmentsJobType)
	if err != nil {
		t.Fatalf("insert owned running backfill: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id = $1", jobID)
	})

	err = RunActivityEnrichmentsBackfill(ctx, db, enrichment.TrackSources{}, BackfillOptions{DryRun: true, OwnedJobID: jobID})
	if err != nil {
		t.Fatalf("owned running job should not self-block: %v", err)
	}

	otherUserID := insertBackfillTestUser(t, db)
	otherJobID := uuid.NewString()
	_, err = db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status)
		VALUES ($1, $2, $3, 'running')
	`, otherJobID, otherUserID, activityEnrichmentsJobType)
	if err != nil {
		t.Fatalf("insert other running backfill: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id = $1", otherJobID)
	})

	err = RunActivityEnrichmentsBackfill(ctx, db, enrichment.TrackSources{}, BackfillOptions{DryRun: true, OwnedJobID: jobID})
	if !errors.Is(err, ErrBackfillRunning) {
		t.Fatalf("expected ErrBackfillRunning for another running job, got %v", err)
	}
}

// TestWriteBackfillResult_MetadataShape verifies that writeBackfillResult stores
// the expected JSON structure in the job metadata column.
func TestWriteBackfillResult_MetadataShape(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)
	jobID := uuid.NewString()

	_, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status, progress_total)
		VALUES ($1, $2, $3, 'running', 10)
	`, jobID, userID, activityEnrichmentsJobType)
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id = $1", jobID)
	})

	failedIDs := []string{"aaa", "bbb"}
	if err := writeBackfillResult(ctx, db, jobID, 8, 2, 10, failedIDs, false); err != nil {
		t.Fatalf("writeBackfillResult: %v", err)
	}

	var meta string
	if err := db.Pool.QueryRow(ctx,
		"SELECT metadata::text FROM background_jobs WHERE id = $1", jobID,
	).Scan(&meta); err != nil {
		t.Fatalf("read metadata: %v", err)
	}

	var got struct {
		Processed int      `json:"processed"`
		Failed    int      `json:"failed"`
		Total     int      `json:"total"`
		FailedIDs []string `json:"failed_ids"`
	}
	if err := json.Unmarshal([]byte(meta), &got); err != nil {
		t.Fatalf("decode metadata %q: %v", meta, err)
	}
	if got.Processed != 8 || got.Failed != 2 || got.Total != 10 {
		t.Fatalf("metadata counts = processed:%d failed:%d total:%d, want 8/2/10", got.Processed, got.Failed, got.Total)
	}
	if len(got.FailedIDs) != 2 || got.FailedIDs[0] != "aaa" || got.FailedIDs[1] != "bbb" {
		t.Fatalf("metadata failed_ids = %#v, want [aaa bbb]", got.FailedIDs)
	}
}

// TestWriteBackfillResult_AbortedReturnsError verifies that writeBackfillResult
// returns a non-nil error when the backfill is aborted due to high failure rate.
func TestWriteBackfillResult_AbortedReturnsError(t *testing.T) {
	// No DB needed — use empty jobID to skip DB write.
	err := writeBackfillResult(context.Background(), nil, "", 3, 7, 10, nil, true)
	if err == nil {
		t.Fatal("expected error for aborted=true, got nil")
	}
}

// TestEnrichOneCandidate_NoSettings verifies that enrichOneCandidate treats
// nil settings as a no-op (not an error) to avoid counting disabled-users
// as failures.
func TestEnrichOneCandidate_NoSettings(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)
	actID := insertBackfillTestActivity(t, db, userID, time.Now())

	// No user_enrichment_settings row → GetEnrichmentSettings returns nil → should be no-op.
	err := enrichOneCandidate(ctx, strictBackfillDB(t), enrichment.TrackSources{}, activityEnrichmentBackfillCandidate{
		ActivityID: actID,
		UserID:     userID,
	})
	if err != nil {
		t.Fatalf("enrichOneCandidate with nil settings should succeed silently, got: %v", err)
	}
}

// The installation-wide backfill hands the track analysis the coverage reader
// of its process: without routing tiles the shares are measured there.
func TestEnrichOneCandidate_MeasuresSharesInCoverage(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	ctx := context.Background()
	userID := insertBackfillTestUser(t, db)
	actID := insertBackfillTestActivity(t, db, userID, time.Now())
	const line, wayID = "LINESTRING(-140.5 12.6, -140.499 12.6)", -8302001
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, track_full, point_count)
		VALUES ($1, ST_GeomFromText($2, 4326), 2)`, actID, line); err != nil {
		t.Fatalf("insert track: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO osm_ways (osm_id, highway, surface, geom)
		VALUES ($1, 'path', 'gravel', ST_GeomFromText($2, 4326))`, wayID, line); err != nil {
		t.Fatalf("insert way: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id = $1`, wayID)
	})

	// Forest everywhere in the tile of the track, no protected area.
	dir := t.TempDir()
	header := coverage.FCOVHeader{Magic: [4]byte{'F', 'C', 'O', 'V'}, ResM: 100, Rows: 1, Cols: 1, MinLat: 12, MinLon: -141, MaxLat: 13, MaxLon: -140}
	for layer, value := range map[string]uint8{coverage.LayerForest: 1, coverage.LayerProtected: 0} {
		if err := coverage.WriteFCOV(filepath.Join(dir, layer, "12_-141.bin"), header, []uint8{value}); err != nil {
			t.Fatalf("write coverage file: %v", err)
		}
	}
	landscape := coverage.NewReloadable(dir, 16)
	t.Cleanup(landscape.Close)

	err := enrichOneCandidate(ctx, strictBackfillDB(t), enrichment.TrackSources{Landscape: landscape}, activityEnrichmentBackfillCandidate{
		ActivityID: actID,
		UserID:     userID,
	})
	if err != nil {
		t.Fatalf("enrichOneCandidate: %v", err)
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT category, percentage FROM activity_enrichments
		WHERE activity_id = $1 AND category IN ('forest_pct', 'protected_pct')`, actID)
	if err != nil {
		t.Fatalf("read shares: %v", err)
	}
	got := map[string]float64{}
	var category string
	var percentage float64
	if _, err := pgx.ForEachRow(rows, []any{&category, &percentage}, func() error {
		got[category] = percentage
		return nil
	}); err != nil {
		t.Fatalf("read shares: %v", err)
	}
	if forest, ok := got["forest_pct"]; !ok || forest != 100 {
		t.Errorf("forest share = %v (stored: %v), want 100", forest, ok)
	}
	if protected, ok := got["protected_pct"]; !ok || protected != 0 {
		t.Errorf("protected share = %v (stored: %v), want a measured 0", protected, ok)
	}
}

func candidateContains(candidates []activityEnrichmentBackfillCandidate, activityID string) bool {
	for _, c := range candidates {
		if c.ActivityID == activityID {
			return true
		}
	}
	return false
}

func strictBackfillDB(t *testing.T) *database.DB {
	db := &database.DB{}
	db.Pool, db.Accounts = strict.Open(t)
	return db
}

func TestCountryBackfillIdentity(t *testing.T) {
	fixture, db := activityEnrichmentsTestDB(t), strictBackfillDB(t)
	ctx := t.Context()
	var ids []string
	for range 2 {
		id := insertBackfillTestActivity(t, fixture, insertBackfillTestUser(t, fixture), time.Now())
		ids = append(ids, id)
	}
	if _, err := fixture.Pool.Exec(ctx, "UPDATE activities SET start_country_code='IT' WHERE id=ANY($1::uuid[])", ids); err != nil {
		t.Fatal(err)
	}
	if res, err := RunActivityCountriesBackfill(ctx, db, ActivityCountriesOptions{}); err != nil || res.Processed < 2 {
		t.Fatal(res, err)
	}
	var updated int
	if err := fixture.Pool.QueryRow(ctx, "SELECT count(*) FROM activities WHERE id=ANY($1::uuid[]) AND visited_country_codes=ARRAY['IT']::text[]", ids).Scan(&updated); err != nil || updated != 2 {
		t.Fatal(updated, err)
	}
}
