package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopJournalIntegrity(t *testing.T) {
	db := mapLayerTestDB(t)
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	ctx := t.Context()
	at := time.Date(2026, 1, 1, 12, 15, 0, 123456789, time.UTC)
	req := uuid.NewString()
	first, second := uuid.NewString(), uuid.NewString()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, userID := range []string{owner, other} {
		if _, err := tx.Exec(ctx, `INSERT INTO workshop_accounts (user_id) VALUES($1) ON CONFLICT DO NOTHING`, userID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO workshop_requests(user_id,id,operation_count) VALUES($1,$2,2)`, userID, req); err != nil {
			t.Fatal(err)
		}
	}
	op := workshop.Operation{ID: first, RequestID: req, At: at, Sequence: 1, Kind: "zone", Source: "manual", Version: 1, Target: workshop.Target{Kind: "account", ID: owner}, Data: json.RawMessage(`{"zone":"UTC"}`)}
	if err := appendWorkshopOperations(ctx, tx, owner, []workshop.Operation{op}); err != nil {
		t.Fatal(err)
	}
	op.ID = second
	op.Sequence++
	op.BeforeID = first
	sub, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := appendWorkshopOperations(ctx, sub, other, []workshop.Operation{op}); err == nil {
		t.Fatal("accepted another account's order anchor")
	}
	if err := sub.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := appendWorkshopOperations(ctx, tx, owner, []workshop.Operation{op}); err != nil {
		t.Fatal(err)
	}
	history, err := loadWorkshopOperations(ctx, tx, owner)
	if err != nil {
		t.Fatal(err)
	}
	active, err := workshop.ActiveOperations(history)
	if err != nil || len(active) != 2 || active[0].ID != second || !active[0].At.Equal(at) || active[1].ID != first {
		t.Fatalf("history %+v: %v", active, err)
	}
	if ops, err := loadWorkshopOperations(ctx, tx, other); err != nil || len(ops) != 0 {
		t.Fatalf("other account: %v %v", ops, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM workshop_operations WHERE user_id=$1) + (SELECT count(*) FROM workshop_requests WHERE user_id=$1)`, owner).Scan(&count); err != nil || count != 0 {
		t.Fatalf("records after deletion %d: %v", count, err)
	}
}
