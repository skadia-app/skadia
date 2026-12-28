package database

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestNotifyAdminsKeyed_ActiveAdminsOnly(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	newUser := func(admin, deleted bool) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, deleted_at)
			VALUES ($1, $2, $3, true, 'test', $4, CASE WHEN $5::boolean THEN now() END)`,
			id, "nadm_"+id[:8], "nadm_"+id[:8]+"@example.com", admin, deleted); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}
	admin1 := newUser(true, false)
	admin2 := newUser(true, false)
	deletedAdmin := newUser(true, true)
	plainUser := newUser(false, false)

	key := "notifications.test.adminsKeyed"
	marker := uuid.NewString()
	params := map[string]any{"label": "Testland", "marker": marker, "add_features": []string{"elevation"}}

	program, _ := strict.Open(t)
	maps := dbaccount.System(ctx, dbaccount.Maps)
	tx, err := program.Begin(maps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	n, err := NotifyAdminsKeyed(maps, tx, "geodata", "Titel", "", key, params)
	if err != nil {
		t.Fatalf("NotifyAdminsKeyed: %v", err)
	}
	if n < 2 {
		t.Fatalf("created %d notifications, want at least the two test admins", n)
	}
	var canRead bool
	if err := tx.QueryRow(maps, `SELECT has_column_privilege('public.users','is_admin','SELECT')`).Scan(&canRead); err != nil || canRead {
		t.Fatal("map identity after notification", canRead, err)
	}
	if err := tx.Commit(maps); err != nil {
		t.Fatal(err)
	}

	count := func(userID string) int {
		t.Helper()
		var c int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM notifications WHERE user_id = $1 AND data->'params'->>'marker' = $2`,
			userID, marker).Scan(&c); err != nil {
			t.Fatalf("count: %v", err)
		}
		return c
	}
	for u, want := range map[string]int{admin1: 1, admin2: 1, deletedAdmin: 0, plainUser: 0} {
		if got := count(u); got != want {
			t.Errorf("user %s: %d notifications, want %d", u, got, want)
		}
	}

	// The stored row carries the key, the params and the category as given.
	var (
		category, title, body string
		raw                   []byte
	)
	if err := pool.QueryRow(ctx, `
		SELECT category, title, body, data FROM notifications WHERE user_id = $1 AND data->'params'->>'marker' = $2`,
		admin1, marker).Scan(&category, &title, &body, &raw); err != nil {
		t.Fatal(err)
	}
	var data struct {
		Key    string         `json:"key"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if category != "geodata" || title != "Titel" || body != "" || data.Key != key || data.Params["label"] != "Testland" {
		t.Fatalf("row = %q %q %q %+v", category, title, body, data)
	}
	if fs, ok := data.Params["add_features"].([]any); !ok || len(fs) != 1 || fs[0] != "elevation" {
		t.Fatalf("add_features = %#v", data.Params["add_features"])
	}

	// A rolled-back transaction leaves nothing behind.
	tx2, err := program.Begin(maps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NotifyAdminsKeyed(maps, tx2, "geodata", "Titel", "", key, params); err != nil {
		t.Fatal(err)
	}
	_ = tx2.Rollback(maps)
	if got := count(admin1); got != 1 {
		t.Fatalf("after rollback admin has %d notifications, want 1", got)
	}
}

func TestNotifyUserKeyed_OneUserInTransaction(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	newUser := func() string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source)
			VALUES ($1, $2, $3, true, 'test')`,
			id, "nusr_"+id[:8], "nusr_"+id[:8]+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}
	target := newUser()
	other := newUser()
	key := "notifications.test.userKeyed"
	marker := uuid.NewString()
	count := func(userID string) int {
		t.Helper()
		var c int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM notifications
			 WHERE user_id = $1 AND category = 'geodata' AND data->>'key' = $2 AND data->'params'->>'marker' = $3`,
			userID, key, marker).Scan(&c); err != nil {
			t.Fatalf("count: %v", err)
		}
		return c
	}

	// A rolled-back transaction leaves nothing behind.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := NotifyUserKeyed(ctx, tx, target, "geodata", "Titel", "", key, map[string]any{"marker": marker}); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	if got := count(target); got != 0 {
		t.Fatalf("after rollback: %d notifications, want 0", got)
	}

	if err := NotifyUserKeyed(ctx, pool, target, "geodata", "Titel", "", key, map[string]any{"marker": marker}); err != nil {
		t.Fatal(err)
	}
	if got := count(target); got != 1 {
		t.Fatalf("target has %d notifications, want 1", got)
	}
	if got := count(other); got != 0 {
		t.Fatalf("another user has %d notifications, want 0", got)
	}
}
