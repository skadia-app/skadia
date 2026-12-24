package database

import (
	"context"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The marks have to change with every change of a list, and with nothing else.
func TestListedJobMarksChangeExactlyWithTheLists(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	newUser := func() string {
		id := uuid.NewString()
		exec(`INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1::uuid, $1::text, $1::text || '@example.com', true, 'test')`, id)
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}
	userID, other := newUser(), newUser()
	jobID, hiddenID, systemID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, systemID)
	})
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Example climb")
	activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC))
	hidden := []string{"example.hidden"}

	type view struct {
		lists map[JobSource][]BackgroundJob
		marks JobMarks
	}
	read := func(isAdmin bool) view {
		t.Helper()
		// Both users share the probe, as streams of one process do.
		marks, err := db.ListedJobMarks(ctx, []string{other, userID}, isAdmin, hidden)
		if err != nil {
			t.Fatalf("ListedJobMarks: %v", err)
		}
		v := view{lists: map[JobSource][]BackgroundJob{}, marks: marks.For(userID, isAdmin)}
		for _, source := range JobSources {
			if v.lists[source], err = db.ListActiveJobs(ctx, source, userID, isAdmin, hidden); err != nil {
				t.Fatalf("list %s: %v", source, err)
			}
		}
		return v
	}

	background, garmin, strava, segments := JobSourceBackground, JobSourceGarminImport, JobSourceStravaImport, JobSourceSegments
	steps := []struct {
		name    string
		sql     string
		args    []any
		changed JobSource // "" for none
	}{
		{"job starts", `INSERT INTO background_jobs (id, user_id, job_type) VALUES ($1, $2, 'osm_import')`, []any{jobID, userID}, background},
		{"job phase", `UPDATE background_jobs SET phase = 'import' WHERE id = $1`, []any{jobID}, background},
		{"job progress", `UPDATE background_jobs SET progress_current = 3 WHERE id = $1`, []any{jobID}, background},
		{"job total", `UPDATE background_jobs SET progress_total = 9 WHERE id = $1`, []any{jobID}, background},
		{"job metadata", `UPDATE background_jobs SET metadata = '{"params": {"failed": 1}}' WHERE id = $1`, []any{jobID}, background},
		{"job becomes cancellable", `UPDATE background_jobs SET cancellable = true WHERE id = $1`, []any{jobID}, background},
		{"heartbeat", `UPDATE background_jobs SET updated_at = NOW() + INTERVAL '1 second' WHERE id = $1`, []any{jobID}, ""},
		{"job of another user", `INSERT INTO background_jobs (user_id, job_type) VALUES ($1, 'osm_import')`, []any{other}, ""},
		{"job fails", `UPDATE background_jobs SET status = 'failed', error = 'example', finished_at = NOW() WHERE id = $1`, []any{jobID}, background},
		{"job is cancelled", `UPDATE background_jobs SET status = 'cancelled' WHERE id = $1`, []any{jobID}, background},
		{"job completes", `UPDATE background_jobs SET status = 'completed', error = NULL WHERE id = $1`, []any{jobID}, background},
		{"display window ends", `UPDATE background_jobs SET finished_at = NOW() - INTERVAL '301 seconds' WHERE id = $1`, []any{jobID}, background},
		{"job of a hidden task", `INSERT INTO background_jobs (id, user_id, job_type, task_key) VALUES ($1, $2, 'example.hidden', 'example.hidden')`, []any{hiddenID, userID}, ""},
		{"hidden task fails", `UPDATE background_jobs SET status = 'failed', finished_at = NOW() WHERE id = $1`, []any{hiddenID}, background},
		{"row is deleted", `DELETE FROM background_jobs WHERE id = $1`, []any{hiddenID}, background},
		{"import starts", `INSERT INTO garmin_import_jobs (user_id, source_path, status, started_at) VALUES ($1, 'example', 'running', NOW())`, []any{userID}, garmin},
		{"import progress", `UPDATE garmin_import_jobs SET completed_modules = 1 WHERE user_id = $1`, []any{userID}, garmin},
		{"import completes", `UPDATE garmin_import_jobs SET status = 'completed', completed_at = NOW() WHERE user_id = $1`, []any{userID}, garmin},
		{"import window ends", `UPDATE garmin_import_jobs SET completed_at = NOW() - INTERVAL '301 seconds' WHERE user_id = $1`, []any{userID}, garmin},
		{"second import starts", `INSERT INTO strava_import_jobs (user_id, source_path, status, started_at) VALUES ($1, 'example', 'running', NOW())`, []any{userID}, strava},
		{"second import fails", `UPDATE strava_import_jobs SET status = 'failed', completed_at = NOW() WHERE user_id = $1`, []any{userID}, strava},
		{"recalculation is queued", `WITH run AS (
				INSERT INTO segment_recalculation_runs (segment_id, actor_user_id, operation_key_hash, idempotency_key, generation, reason, total_activities, metadata)
				VALUES ($1::uuid, $2, $1::text, $1::text, 1, 'example', 5, '{"visibility": "user_visible", "own_activities_only": true}') RETURNING id)
			INSERT INTO segment_recalculation_run_activities (run_id, activity_id, user_id) SELECT id, $3, $2 FROM run`, []any{segmentID, userID, activityID}, segments},
		{"recalculation progress", `UPDATE segment_recalculation_runs SET processed_activities = 2 WHERE segment_id = $1`, []any{segmentID}, segments},
		{"recalculation completes", `UPDATE segment_recalculation_runs SET status = 'completed', completed_at = NOW() WHERE segment_id = $1`, []any{segmentID}, segments},
		{"recalculation window ends", `UPDATE segment_recalculation_runs SET completed_at = NOW() - INTERVAL '301 seconds' WHERE segment_id = $1`, []any{segmentID}, segments},
	}
	before := read(false)
	for _, step := range steps {
		exec(step.sql, step.args...)
		after := read(false)
		for _, source := range JobSources {
			listChanged := !reflect.DeepEqual(before.lists[source], after.lists[source])
			if listChanged != (source == step.changed) {
				t.Errorf("%s: list %s changed = %v", step.name, source, listChanged)
			}
			if markChanged := before.marks[source] != after.marks[source]; markChanged != listChanged {
				t.Errorf("%s: mark of %s changed = %v, list changed = %v", step.name, source, markChanged, listChanged)
			}
		}
		before = after
	}

	adminBefore := read(true)
	exec(`INSERT INTO background_jobs (id, user_id, job_type) VALUES ($1, $2, 'tile_build')`, systemID, SystemJobUserID)
	if after := read(false); !maps.Equal(before.marks, after.marks) {
		t.Error("a system job changed the marks of a user without administrator rights")
	}
	if after := read(true); adminBefore.marks[background] == after.marks[background] {
		t.Error("a system job left the marks of an administrator unchanged")
	}
}
