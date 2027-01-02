package main

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestDeleteExpiredOnceSchedules(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	insert := func(kind string, enabled bool, ageDays int, builtin bool) string {
		t.Helper()
		id := uuid.NewString()
		var builtinKey *string
		if builtin {
			k := "test.builtin." + id
			builtinKey = &k
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO task_schedules (id, task_key, scope, builtin_key, kind, run_at, interval_seconds, enabled, updated_at)
			VALUES ($1, 'test.once_retention', 'system', $2, $3,
			        CASE WHEN $3 = 'once' THEN now() - make_interval(days => $5) END,
			        CASE WHEN $3 = 'interval' THEN 3600 END,
			        $4, now() - make_interval(days => $5))`,
			id, builtinKey, kind, enabled, ageDays); err != nil {
			t.Fatalf("insert schedule: %v", err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM task_schedules WHERE id = $1`, id) })
		return id
	}
	oldOnce := insert("once", false, 40, false)
	waiting := insert("once", false, 40, false)
	if _, err := pool.Exec(ctx, `UPDATE task_schedules SET disabled_run_requested_at = updated_at WHERE id = $1`, waiting); err != nil {
		t.Fatal(err)
	}
	recentOnce := insert("once", false, 5, false)
	enabledOnce := insert("once", true, 40, false)
	oldInterval := insert("interval", false, 40, false)
	oldBuiltin := insert("once", false, 40, true)
	referenced := insert("once", false, 40, false)

	jobID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO background_jobs (id, job_type, user_id, status, started_at, schedule_id)
		VALUES ($1, 'test.once_retention', 'system', 'completed', now() - interval '40 days', $2)`, jobID, referenced); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID) })

	if n, err := deleteExpiredOnceSchedules(ctx, pool, 0); err != nil || n != 0 {
		t.Fatalf("days=0: deleted %d, err %v; want nothing", n, err)
	}
	if _, err := deleteExpiredOnceSchedules(ctx, pool, 30); err != nil {
		t.Fatalf("deleteExpiredOnceSchedules: %v", err)
	}
	for id, wantExists := range map[string]bool{
		oldOnce:     false,
		waiting:     true,
		recentOnce:  true,
		enabledOnce: true,
		oldInterval: true,
		oldBuiltin:  true,
		referenced:  true,
	} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_schedules WHERE id = $1)`, id).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != wantExists {
			t.Errorf("schedule %s exists = %v, want %v", id, exists, wantExists)
		}
	}
}

func TestScheduledExpiryAccess(t *testing.T) {
	id := uuid.NewString()
	db := &database.DB{}
	db.Pool, db.Accounts = strict.OpenFresh(t, func(ctx context.Context, pool *pgxpool.Pool) error {
		if err := migrate.Run(ctx, pool); err != nil {
			return err
		}
		_, err := pool.Exec(ctx, `WITH u AS (
			INSERT INTO users (id,username,email,registration_source) VALUES ($1,'expiry','expiry@example.invalid','test') RETURNING id)
			INSERT INTO agent_rate_limits(user_id,bucket_key,window_start,expires_at)
			SELECT id,k,now(),now()+age FROM u CROSS JOIN (VALUES ('old',interval '-1 day'),('live',interval '1 day')) AS a(k,age)`, id)
		return err
	})
	d := fullMaintenanceDeps()
	d.tokenCleanup, d.agentRateLimits, d.idempotencyKeys = db.CleanupExpiredTokens, db.CleanupExpiredAgentRateLimits, runIdempotencyKeyCleanup(db)
	cat := buildMaintenanceCatalog(t, d)
	for _, key := range []string{taskTokenCleanup, taskAgentRateLimits, taskIdempotencyKeys} {
		def, ok := cat.Lookup(key)
		if !ok || def.Work.Purpose != dbaccount.Cleanup {
			t.Fatalf("missing expiry task %s", key)
		}
		ctx, err := def.Work.Bind(t.Context(), db.Accounts, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := def.Run(ctx, tasks.RunContext{}); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	var remaining string
	if err := db.Pool.QueryRow(dbaccount.As(t.Context(), id), `SELECT string_agg(bucket_key,',') FROM agent_rate_limits WHERE user_id=$1`, id).Scan(&remaining); err != nil || remaining != "live" {
		t.Fatalf("remaining limits: %q %v", remaining, err)
	}
}
