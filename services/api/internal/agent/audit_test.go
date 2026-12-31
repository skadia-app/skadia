package agent

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func auditWriterTestDB(t *testing.T) (*database.DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	userID := uuid.NewString()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "agent-audit-writer-"+userID[:8], "agent-audit-writer-"+userID[:8]+"@example.com")
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	program, sw := strict.Open(t)
	return &database.DB{Pool: program, Accounts: sw}, userID
}

func TestAuditSlotLockLifetime(t *testing.T) {
	db, owner := auditWriterTestDB(t)
	ctx := dbaccount.As(t.Context(), owner)
	session, call := uuid.NewString(), "pending"
	key := owner + ":" + session + ":" + call
	for _, lock := range []bool{false, true} {
		tx, err := db.BeginAuditSlot(ctx, owner, session, call, lock)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		check := func(want bool) {
			t.Helper()
			var ok bool
			if err := db.Pool.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtext($1))", key).Scan(&ok); err != nil || ok != want {
				t.Fatalf("available=%v, want %v: %v", ok, want, err)
			}
		}
		check(!lock)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		check(true)
	}
}
