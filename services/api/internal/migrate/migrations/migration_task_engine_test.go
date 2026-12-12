package migrations_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestMigration_TaskEngine_SchemaAndConstraints(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	for _, table := range []string{"task_workers", "task_schedules"} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("expected table %s", table)
		}
	}
	// task_schedules is readable by skadia_readonly since the
	// task_schedules_user_access migration; task_workers never is.
	var roSelect bool
	if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), 'task_workers', 'SELECT')`).Scan(&roSelect); err != nil {
		t.Fatalf("query readonly privilege for task_workers: %v", err)
	}
	if roSelect {
		t.Fatal("skadia_readonly must NOT have SELECT privilege on task_workers")
	}

	for _, c := range []struct{ table, column string }{
		{"background_jobs", "task_key"},
		{"background_jobs", "schedule_id"},
		{"background_jobs", "triggered_by"},
		{"background_jobs", "attempt"},
		{"background_jobs", "resource_class"},
		{"background_jobs", "worker_id"},
		{"background_jobs", "cancellable"},
		{"background_jobs", "cancel_requested_at"},
		{"background_jobs", "writer_role"},
		{"background_jobs", "writer_addr"},
		{"garmin_import_jobs", "worker_id"},
		{"garmin_import_jobs", "writer_role"},
		{"garmin_import_jobs", "writer_addr"},
		{"strava_import_jobs", "worker_id"},
		{"strava_import_jobs", "writer_role"},
		{"strava_import_jobs", "writer_addr"},
		{"osm_import_regions", "update_duration_s"},
	} {
		var exists bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM information_schema.columns
			                WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2)`,
			c.table, c.column).Scan(&exists); err != nil {
			t.Fatalf("check column %s.%s: %v", c.table, c.column, err)
		}
		if !exists {
			t.Fatalf("expected column %s.%s", c.table, c.column)
		}
	}

	var seeded int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM task_schedules
		 WHERE builtin_key = 'geodata.osm_update' AND task_key = 'geodata.osm_update'
		   AND scope = 'system' AND kind = 'calendar' AND timezone = 'UTC'`).Scan(&seeded); err != nil {
		t.Fatalf("count seeded schedule: %v", err)
	}
	if seeded != 1 {
		t.Fatalf("seeded OSM schedule rows = %d, want 1", seeded)
	}

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "mig_tasks_"+userID[:8], "mig_tasks_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM task_schedules WHERE user_id = $1", userID)
		_, _ = pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	mustFail := func(name, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, "SAVEPOINT sp"); err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		_, err := tx.Exec(ctx, sql, args...)
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp"); rbErr != nil {
			t.Fatalf("rollback to savepoint: %v", rbErr)
		}
		if err == nil {
			t.Fatalf("%s: insert accepted, want check violation", name)
		}
	}
	mustFail("user scope without user", `
		INSERT INTO task_schedules (task_key, scope, kind, interval_seconds)
		VALUES ('t', 'user', 'interval', 600)`)
	mustFail("system scope with user", `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, interval_seconds)
		VALUES ('t', 'system', $1, 'interval', 600)`, userID)
	mustFail("interval below 60 s", `
		INSERT INTO task_schedules (task_key, scope, kind, interval_seconds)
		VALUES ('t', 'system', 'interval', 30)`)
	mustFail("calendar without timezone", `
		INSERT INTO task_schedules (task_key, scope, kind, cal_frequency, cal_time)
		VALUES ('t', 'system', 'calendar', 'daily', '03:00')`)
	mustFail("weekly without weekday", `
		INSERT INTO task_schedules (task_key, scope, kind, cal_frequency, cal_time, timezone)
		VALUES ('t', 'system', 'calendar', 'weekly', '03:00', 'UTC')`)
	mustFail("monthly without day", `
		INSERT INTO task_schedules (task_key, scope, kind, cal_frequency, cal_time, timezone)
		VALUES ('t', 'system', 'calendar', 'monthly', '03:00', 'UTC')`)
	mustFail("cal_every without anchor", `
		INSERT INTO task_schedules (task_key, scope, kind, cal_frequency, cal_every, cal_time, timezone)
		VALUES ('t', 'system', 'calendar', 'daily', 2, '03:00', 'UTC')`)
	mustFail("once without run_at", `
		INSERT INTO task_schedules (task_key, scope, kind) VALUES ('t', 'system', 'once')`)
	mustFail("event without key", `
		INSERT INTO task_schedules (task_key, scope, kind) VALUES ('t', 'system', 'event')`)
	mustFail("unknown next_trigger", `
		INSERT INTO task_schedules (task_key, scope, kind, interval_seconds, next_trigger)
		VALUES ('t', 'system', 'interval', 600, 'schedule')`)

	if _, err := tx.Exec(ctx, `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, cal_frequency, cal_every, cal_anchor, cal_weekday, cal_time, timezone)
		VALUES ('t', 'user', $1, 'calendar', 'weekly', 2, '2026-01-05', 1, '03:00', 'Europe/Berlin')`, userID); err != nil {
		t.Fatalf("valid user calendar schedule rejected: %v", err)
	}
}

func TestMigration_TaskEngine_StampTrigger(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	owner := "mig-task-" + uuid.NewString()[:8]
	insert := func(status string) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := tx.Exec(ctx, `
			INSERT INTO background_jobs (id, user_id, job_type, status)
			VALUES ($1, $2, $3, $4)`, id, owner, "mig_task_engine_"+id[:8], status); err != nil {
			t.Fatalf("insert job: %v", err)
		}
		return id
	}
	workerOf := func(id string) *string {
		t.Helper()
		var w *string
		if err := tx.QueryRow(ctx, `SELECT worker_id FROM background_jobs WHERE id = $1`, id).Scan(&w); err != nil {
			t.Fatalf("read worker_id: %v", err)
		}
		return w
	}

	unstamped := insert("running")
	if w := workerOf(unstamped); w != nil {
		t.Fatalf("unstamped session worker_id = %q, want NULL", *w)
	}

	if _, err := tx.Exec(ctx, `SELECT set_config('skadia.worker_id', 'worker-a', true)`); err != nil {
		t.Fatalf("set worker: %v", err)
	}
	stamped := insert("running")
	if w := workerOf(stamped); w == nil || *w != "worker-a" {
		t.Fatalf("stamped insert worker_id = %v, want worker-a", w)
	}
	queued := insert("queued")
	if w := workerOf(queued); w != nil {
		t.Fatalf("queued insert worker_id = %q, want NULL", *w)
	}
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET status = 'running' WHERE id = $1`, queued); err != nil {
		t.Fatalf("queued -> running: %v", err)
	}
	if w := workerOf(queued); w == nil || *w != "worker-a" {
		t.Fatalf("queued -> running worker_id = %v, want worker-a", w)
	}

	// Other updates by another worker keep the owner.
	if _, err := tx.Exec(ctx, `SELECT set_config('skadia.worker_id', 'worker-b', true)`); err != nil {
		t.Fatalf("set worker: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET status = 'running', progress_current = 5 WHERE id = $1`, stamped); err != nil {
		t.Fatalf("running -> running: %v", err)
	}
	if w := workerOf(stamped); w == nil || *w != "worker-a" {
		t.Fatalf("running -> running worker_id = %v, want worker-a", w)
	}
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1`, stamped); err != nil {
		t.Fatalf("running -> failed: %v", err)
	}
	if w := workerOf(stamped); w == nil || *w != "worker-a" {
		t.Fatalf("running -> failed worker_id = %v, want worker-a", w)
	}

	// Lease jobs (run_params set) belong to their lease, not to the inserting
	// worker: they stay unstamped in a stamped session.
	leaseID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status, run_params)
		VALUES ($1, $2, $3, 'running', '{}'::jsonb)`, leaseID, owner, "mig_task_engine_lease_"+leaseID[:8]); err != nil {
		t.Fatalf("insert lease job: %v", err)
	}
	if w := workerOf(leaseID); w != nil {
		t.Fatalf("lease job worker_id = %q, want NULL", *w)
	}
	// The import tables have no run_params and are still stamped.
	userID := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "mig_taskst_"+userID[:8], "mig_taskst_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	for _, table := range []string{"garmin_import_jobs", "strava_import_jobs"} {
		var w *string
		if err := tx.QueryRow(ctx, `
			INSERT INTO `+pgx.Identifier{table}.Sanitize()+` (user_id, source_path, status, started_at)
			VALUES ($1, '/tmp/x', 'running', now()) RETURNING worker_id`, userID).Scan(&w); err != nil {
			t.Fatalf("insert %s: %v", table, err)
		}
		if w == nil || *w != "worker-b" {
			t.Fatalf("%s worker_id = %v, want worker-b", table, w)
		}
	}
}

// TestMigration_TaskEngine_StampTriggerRecordsUnstampedWriter checks that a
// row an unstamped session sets running carries that session's login role
// and client address, and that stamped rows and lease jobs carry none.
func TestMigration_TaskEngine_StampTriggerRecordsUnstampedWriter(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	var role string
	var addr *string
	if err := tx.QueryRow(ctx, `SELECT session_user::text, host(inet_client_addr())`).Scan(&role, &addr); err != nil {
		t.Fatalf("session identity: %v", err)
	}
	owner := "mig-writer-" + uuid.NewString()[:8]
	type writer struct {
		role *string
		addr *string
	}
	insert := func(status, runParams string) (string, writer) {
		t.Helper()
		id := uuid.NewString()
		var w writer
		if err := tx.QueryRow(ctx, `
			INSERT INTO background_jobs (id, user_id, job_type, status, run_params)
			VALUES ($1, $2, $3, $4, NULLIF($5, '')::jsonb)
			RETURNING writer_role, host(writer_addr)`, id, owner, "mig_writer_"+id[:8], status, runParams).
			Scan(&w.role, &w.addr); err != nil {
			t.Fatalf("insert job: %v", err)
		}
		return id, w
	}
	wantWriter := func(what string, w writer) {
		t.Helper()
		if w.role == nil || *w.role != role {
			t.Fatalf("%s writer_role = %v, want %q", what, w.role, role)
		}
		if (w.addr == nil) != (addr == nil) || (addr != nil && *w.addr != *addr) {
			t.Fatalf("%s writer_addr = %v, want %v", what, w.addr, addr)
		}
	}
	wantNoWriter := func(what string, w writer) {
		t.Helper()
		if w.role != nil || w.addr != nil {
			t.Fatalf("%s writer = %v/%v, want none", what, w.role, w.addr)
		}
	}

	_, w := insert("running", "")
	wantWriter("unstamped running insert", w)
	_, w = insert("running", "{}")
	wantNoWriter("lease job", w)
	queued, w := insert("queued", "")
	wantNoWriter("queued insert", w)

	if _, err := tx.Exec(ctx, `SELECT set_config('skadia.worker_id', 'worker-a', true)`); err != nil {
		t.Fatalf("set worker: %v", err)
	}
	_, w = insert("running", "")
	wantNoWriter("stamped insert", w)
	// A stamped transition clears a writer recorded before.
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET status = 'running' WHERE id = $1`, queued); err != nil {
		t.Fatalf("queued -> running: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT writer_role, host(writer_addr) FROM background_jobs WHERE id = $1`, queued).
		Scan(&w.role, &w.addr); err != nil {
		t.Fatalf("read writer: %v", err)
	}
	wantNoWriter("stamped queued -> running", w)
	if _, err := tx.Exec(ctx, `SELECT set_config('skadia.worker_id', '', true)`); err != nil {
		t.Fatalf("clear worker: %v", err)
	}

	userID := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "mig_taskwr_"+userID[:8], "mig_taskwr_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	for _, table := range []string{"garmin_import_jobs", "strava_import_jobs"} {
		if err := tx.QueryRow(ctx, `
			INSERT INTO `+pgx.Identifier{table}.Sanitize()+` (user_id, source_path, status, started_at)
			VALUES ($1, '/tmp/x', 'running', now()) RETURNING writer_role, host(writer_addr)`, userID).
			Scan(&w.role, &w.addr); err != nil {
			t.Fatalf("insert %s: %v", table, err)
		}
		wantWriter(table, w)
	}
}

func TestMigration_TaskEngine_DownUpCleanupAndSeed(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "task_engine")
	// The up seeds the schedule from the per-region schedule columns, which a
	// later migration drops; its down brings them back first.
	_, cellConsistencyDown := migrationSQLFilesByTopic(t, "geodata_cell_consistency")

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "mig_taskdn_"+userID[:8], "mig_taskdn_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	})

	type seedCase struct {
		name    string
		regions []string // INSERT statements
		want    map[string]any
		wantNil bool
	}
	cases := []seedCase{
		{
			name: "no regions",
			want: map[string]any{"freq": "weekly", "weekday": 1, "day": 1, "time": "03:00:00", "enabled": false},
		},
		{
			name: "imported region preferred over older failed one",
			regions: []string{
				`INSERT INTO osm_import_regions (region_id, label, continent, imported_at, status, update_interval, update_weekday, update_day, update_hour)
				 VALUES ('mig-a', 'A', 'europe', now() - interval '10 days', 'failed', 'manual', 1, 1, 3)`,
				`INSERT INTO osm_import_regions (region_id, label, continent, imported_at, status, update_interval, update_weekday, update_day, update_hour)
				 VALUES ('mig-b', 'B', 'europe', now() - interval '5 days', 'imported', 'monthly', 3, 31, 5)`,
			},
			want: map[string]any{"freq": "monthly", "weekday": 3, "day": 31, "time": "05:00:00", "enabled": true},
		},
		{
			name: "out-of-range values fall back",
			regions: []string{
				`INSERT INTO osm_import_regions (region_id, label, continent, status, update_interval, update_weekday, update_day, update_hour)
				 VALUES ('mig-c', 'C', 'europe', 'imported', 'weekly', 0, 40, 25)`,
			},
			want: map[string]any{"freq": "weekly", "weekday": 1, "day": 1, "time": "03:00:00", "enabled": true},
		},
		{
			name: "an unknown interval other than manual enables a weekly schedule",
			regions: []string{
				`INSERT INTO osm_import_regions (region_id, label, continent, status, update_interval, update_weekday, update_day, update_hour)
				 VALUES ('mig-d', 'D', 'europe', 'imported', 'daily', 2, 1, 4)`,
			},
			want: map[string]any{"freq": "weekly", "weekday": 2, "day": 1, "time": "04:00:00", "enabled": true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)

			if _, err := tx.Exec(ctx, cellConsistencyDown); err != nil {
				t.Fatalf("geodata_cell_consistency down.sql failed: %v", err)
			}
			if _, err := tx.Exec(ctx, downSQL); err != nil {
				t.Fatalf("down.sql failed: %v", err)
			}
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass('public.task_schedules') IS NOT NULL`).Scan(&exists); err != nil {
				t.Fatalf("check dropped: %v", err)
			}
			if exists {
				t.Fatal("task_schedules still exists after down.sql")
			}

			if _, err := tx.Exec(ctx, `DELETE FROM osm_import_regions`); err != nil {
				t.Fatalf("clear regions: %v", err)
			}
			for _, stmt := range tc.regions {
				if _, err := tx.Exec(ctx, stmt); err != nil {
					t.Fatalf("insert region: %v", err)
				}
			}

			owner := "mig-taskdn-" + uuid.NewString()[:8]
			var clipID, otherID, leaseID, garminID, stravaID string
			if err := tx.QueryRow(ctx, `
				INSERT INTO background_jobs (user_id, job_type, status) VALUES ($1, 'photo_clip_embed', 'running') RETURNING id`,
				owner).Scan(&clipID); err != nil {
				t.Fatalf("insert clip job: %v", err)
			}
			if err := tx.QueryRow(ctx, `
				INSERT INTO background_jobs (user_id, job_type, status) VALUES ($1, 'osm_import', 'running') RETURNING id`,
				owner).Scan(&otherID); err != nil {
				t.Fatalf("insert job: %v", err)
			}
			if err := tx.QueryRow(ctx, `
				INSERT INTO background_jobs (user_id, job_type, status, run_params) VALUES ($1, 'value_check', 'running', '{}'::jsonb) RETURNING id`,
				owner).Scan(&leaseID); err != nil {
				t.Fatalf("insert lease job: %v", err)
			}
			if err := tx.QueryRow(ctx, `
				INSERT INTO garmin_import_jobs (user_id, source_path, status, started_at) VALUES ($1, '/tmp/x', 'running', now()) RETURNING id`,
				userID).Scan(&garminID); err != nil {
				t.Fatalf("insert garmin job: %v", err)
			}
			if err := tx.QueryRow(ctx, `
				INSERT INTO strava_import_jobs (user_id, source_path, status, started_at) VALUES ($1, '/tmp/x', 'running', now()) RETURNING id`,
				userID).Scan(&stravaID); err != nil {
				t.Fatalf("insert strava job: %v", err)
			}

			if _, err := tx.Exec(ctx, upSQL); err != nil {
				t.Fatalf("up.sql failed: %v", err)
			}

			var status string
			var errText *string
			if err := tx.QueryRow(ctx, `SELECT status, error FROM background_jobs WHERE id = $1`, clipID).Scan(&status, &errText); err != nil {
				t.Fatalf("read clip job: %v", err)
			}
			if status != "running" {
				t.Fatalf("photo_clip_embed status = %q, want running", status)
			}
			if err := tx.QueryRow(ctx, `SELECT status, error FROM background_jobs WHERE id = $1`, otherID).Scan(&status, &errText); err != nil {
				t.Fatalf("read job: %v", err)
			}
			if status != "failed" || errText == nil || *errText != "interrupted" {
				t.Fatalf("job = (%q, %v), want (failed, interrupted)", status, errText)
			}
			// Lease jobs survive the upgrade: a process claims them once their lease is absent or expired.
			if err := tx.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, leaseID).Scan(&status); err != nil {
				t.Fatalf("read lease job: %v", err)
			}
			if status != "running" {
				t.Fatalf("lease job status = %q, want running", status)
			}
			for table, id := range map[string]string{"garmin_import_jobs": garminID, "strava_import_jobs": stravaID} {
				var errs []byte
				if err := tx.QueryRow(ctx, `SELECT status, errors FROM `+pgx.Identifier{table}.Sanitize()+` WHERE id = $1`, id).Scan(&status, &errs); err != nil {
					t.Fatalf("read %s: %v", table, err)
				}
				var list []string
				if err := json.Unmarshal(errs, &list); err != nil {
					t.Fatalf("%s errors not a string array: %v (%s)", table, err, errs)
				}
				if status != "failed" || len(list) != 1 {
					t.Fatalf("%s = (%q, %v), want failed with one reason", table, status, list)
				}
			}

			var (
				count   int
				freq    string
				weekday int
				day     int
				calTime string
				enabled bool
			)
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE builtin_key = 'geodata.osm_update'`).Scan(&count); err != nil {
				t.Fatalf("count schedules: %v", err)
			}
			if count != 1 {
				t.Fatalf("seeded schedules = %d, want 1", count)
			}
			if err := tx.QueryRow(ctx, `
				SELECT cal_frequency, cal_weekday, cal_day, cal_time::text, enabled
				  FROM task_schedules WHERE builtin_key = 'geodata.osm_update'`).
				Scan(&freq, &weekday, &day, &calTime, &enabled); err != nil {
				t.Fatalf("read schedule: %v", err)
			}
			got := map[string]any{"freq": freq, "weekday": weekday, "day": day, "time": calTime, "enabled": enabled}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("schedule %s = %v, want %v (row %v)", k, got[k], v, got)
				}
			}
		})
	}
}
