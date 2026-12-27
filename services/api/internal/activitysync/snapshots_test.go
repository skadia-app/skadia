package activitysync

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestReconcileSnapshotsContinuesAndChecksOwnership(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	seed := testdb.SeedOutings(t, pool)
	ctx := t.Context()
	missing := uuid.NewString()
	valid := seed.Activities["triathlon run"]
	before, err := db.GetActivity(ctx, valid)
	if err != nil || before == nil {
		t.Fatalf("before: %v", err)
	}
	before.Tags = []string{"Previous"}
	calls := 0
	r := &Reconciler{RefreshFilePath: func(_ context.Context, user, id string) error {
		calls++
		if user != seed.UserID || id != valid {
			t.Fatalf("unexpected refresh for %s/%s", user, id)
		}
		return nil
	}}
	snapshots := map[string]*model.Activity{valid: before, missing: {ID: missing, UserID: seed.UserID}}
	err = r.ReconcileSnapshots(ctx, db, seed.UserID, []string{uuid.NewString(), missing, strings.ToUpper(valid)}, snapshots, SnapshotOptions{})
	if !errors.Is(err, database.ErrNotFound) || !strings.Contains(err.Error(), "missing before-snapshot") || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	if err := r.ReconcileSnapshots(ctx, db, seed.UserID, []string{missing, valid}, snapshots, SnapshotOptions{SkipDeleted: true, SkipFilePath: true}); err != nil || calls != 1 {
		t.Fatalf("deferred: calls=%d err=%v", calls, err)
	}
	foreign := seed.Activities["other triathlon"]
	snapshots[foreign] = &model.Activity{ID: foreign, UserID: seed.UserID}
	before.UserID = seed.OtherID
	for _, id := range []string{valid, foreign} {
		if err := r.ReconcileSnapshots(ctx, db, seed.UserID, []string{id}, snapshots, SnapshotOptions{SkipDeleted: true}); !errors.Is(err, database.ErrNotFound) || calls != 1 {
			t.Fatalf("foreign activity %s: calls=%d err=%v", id, calls, err)
		}
	}
}
