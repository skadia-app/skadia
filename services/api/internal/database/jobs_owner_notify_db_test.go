package database

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestNotifyJobOwner(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	newUser := func() string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			id, "own_"+id[:8], "own_"+id[:8]+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}
	owner, other := newUser(), newUser()

	type row struct{ category, key, jobType, entity string }
	read := func(userID string) []row {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT category, data->>'key', data->'params'->>'jobType', COALESCE(data->'params'->>'entityName', '')
			  FROM notifications WHERE user_id = $1 ORDER BY created_at, id`, userID)
		if err != nil {
			t.Fatalf("query notifications: %v", err)
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.category, &r.key, &r.jobType, &r.entity); err != nil {
				t.Fatalf("scan: %v", err)
			}
			out = append(out, r)
		}
		return out
	}

	name := "Neuberechnung"
	if err := NotifyJobOwner(ctx, pool, owner, "activity_recompute", &name, false); err != nil {
		t.Fatalf("success: %v", err)
	}
	if err := NotifyJobOwner(ctx, pool, owner, "activity_recompute", nil, true); err != nil {
		t.Fatalf("failure: %v", err)
	}

	got := read(owner)
	want := []row{
		{"job", "notifications.jobs.completed", "activity_recompute", name},
		{"job_error", "notifications.jobs.failed", "activity_recompute", ""},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("owner notifications: got %+v, want %+v", got, want)
	}
	if n := len(read(other)); n != 0 {
		t.Fatalf("other user got %d notifications, want 0", n)
	}

	// Inside a rolled-back transaction nothing persists.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := NotifyJobOwner(ctx, tx, other, "activity_recompute", nil, false); err != nil {
		t.Fatalf("in tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if n := len(read(other)); n != 0 {
		t.Fatalf("rolled back: got %d notifications, want 0", n)
	}
}
