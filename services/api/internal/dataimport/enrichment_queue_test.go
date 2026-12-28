package dataimport

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// An import queues what an earlier version may have stored by other rules: FIT
// recordings and every trimmed or split activity.
func TestImportQueuesDerivedRecompute(t *testing.T) {
	pool := testDB(t)
	user, src, trimmed := createTestUser(t, pool), uuid.NewString(), uuid.NewString()
	activity := func(id, title, format string) map[string]any {
		return map[string]any{"id": id, "user_id": src, "title": title, "sport_type": "cycling",
			"started_at": "2033-06-08T09:30:00Z", "original_file_format": format}
	}
	path := buildExportZip(t, zipBuildOpts{sourceUserID: src, schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{
			"activities":     {"id", "user_id", "title", "sport_type", "started_at", "original_file_format"},
			"activity_edits": {"id", "user_id", "activity_id", "edit_type", "edit_data"},
		},
		activities: []map[string]any{
			activity(uuid.NewString(), "fit", "fit"),
			activity(uuid.NewString(), "tcx", "tcx"),
			activity(trimmed, "trimmed tcx", "tcx"),
		},
		extraFiles: map[string][]byte{"data/activity_edits.json": mustMarshalJSON(t, []map[string]any{{
			"id": uuid.NewString(), "activity_id": trimmed, "user_id": src, "edit_type": "trim",
			"edit_data": map[string]any{"trim_start": "2033-06-08T09:30:00Z", "trim_end": "2033-06-08T09:40:00Z"},
		}})}})
	result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, path), TargetUserID: user})
	if err != nil {
		t.Fatal(err)
	}
	var jobs int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM background_jobs WHERE user_id=$1 AND job_type='recompute_all_tss' AND run_params IS NOT NULL`, user).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("restore queued %d load jobs, want one: %v", jobs, err)
	}
	rows, err := pool.Query(t.Context(), `SELECT a.title FROM activities a
		JOIN activity_derived_recompute_queue q ON q.activity_id = a.id
		WHERE a.user_id = $1 AND q.recompute_derived ORDER BY a.title`, user)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"fit", "trimmed tcx"}; !slices.Equal(queued, want) {
		t.Errorf("queued = %v, want %v (warnings %v)", queued, want, result.Warnings)
	}
}

func TestImportQueuesDerivedAfterLoadJobFailure(t *testing.T) {
	pool := testDB(t)
	user := createTestUser(t, pool)
	testdb.CleanupUserJobs(t, pool, user)
	if _, err := pool.Exec(t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,original_file_format) VALUES($1,'cycling',now(),'tcx')`, user); err != nil {
		t.Fatal(err)
	}
	engine := newEngine(testdb.OpenFailing(t, "jsonb_build_object('user_id'"))
	result := &ImportResult{}
	engine.triggerRecalculations(t.Context(), user, 1, NewIDMap(uuid.NewString(), user), result)
	var queued int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id=$1 AND recompute_derived", user).Scan(&queued); err != nil || queued != 1 || len(result.Warnings) != 1 {
		t.Fatalf("fallback queued %d, warnings %v, error %v", queued, result.Warnings, err)
	}
}
