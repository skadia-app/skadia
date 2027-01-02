package handler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
)

// An archive with changed resting pulses recomputes the training load of the
// account once, and not at all if it brings nothing new.
func TestGarminArchiveRecomputesTheLoadOnce(t *testing.T) {
	seed := testdb.Open(t)
	user := insertTestUser(t, seed)
	t.Cleanup(func() {
		if _, err := seed.Exec(context.Background(), `DELETE FROM health_daily_summary WHERE user_id = $1`, user); err != nil {
			t.Error(err)
		}
	})
	pool, accounts := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: accounts}}
	ctx := dbaccount.As(t.Context(), user)
	if _, err := seed.Exec(t.Context(), `INSERT INTO activities(user_id, sport_type, started_at) VALUES($1, 'running', '2026-06-15T10:00:00Z')`, user); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Aggregator", "UDSFile_2026-06-01_2026-09-01.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	cb := h.garminJobCallbacks()
	for _, run := range []struct{ pulse, lastDay, requests int }{{50, 20, 1}, {50, 20, 0}, {48, 21, 1}} {
		export := fmt.Sprintf(`[{"calendarDate":"2026-06-14","currentDayRestingHeartRate":%[1]d},{"calendarDate":"2026-06-15","currentDayRestingHeartRate":%[1]d},
			{"calendarDate":"2026-06-%[2]d","currentDayRestingHeartRate":60}]`, run.pulse, run.lastDay)
		if err := os.WriteFile(file, []byte(export), 0o644); err != nil {
			t.Fatal(err)
		}
		job, err := cb.createJob(ctx, user, "")
		if err != nil {
			t.Fatal(err)
		}
		h.runGarminImport(ctx, cb, "test", []string{"health"}, garmin.ImportParams{DB: h.DB, UserID: user, JobID: job, Source: garmin.NewDirSource(dir)})
		var status string
		var requests, single int
		if err := seed.QueryRow(t.Context(), `WITH requests AS (DELETE FROM background_jobs WHERE user_id::text = $1::text AND job_type = $2 RETURNING 1)
			SELECT (SELECT status FROM garmin_import_jobs WHERE id = $3), (SELECT count(*) FROM requests),
			       (SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id::text = $1::text)`,
			user, database.JobTypeLoadRecompute, job).Scan(&status, &requests, &single); err != nil {
			t.Fatal(err)
		}
		if status != "completed" || requests != run.requests || single != 0 {
			t.Errorf("pulse %d: import %s, %d requests, %d single activities; want %d requests", run.pulse, status, requests, single, run.requests)
		}
	}
}
