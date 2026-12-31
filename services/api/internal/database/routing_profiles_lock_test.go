package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// A profile that is being copied does not change before the copy is done, and
// one of another account does not exist for the copy.
func TestVisibleRoutingProfileStaysUnchangedWhileLocked(t *testing.T) {
	owner := testdb.Open(t)
	user, other := insertObjectAccessTestUser(t, &DB{Pool: owner}), insertObjectAccessTestUser(t, &DB{Pool: owner})
	db := strictDB(t)
	ctx, foreign := dbaccount.As(t.Context(), user), dbaccount.As(t.Context(), other)
	system := dbaccount.System(t.Context(), dbaccount.Maps)
	preds := []sport.Predicate{{Sport: "hiking"}}
	global := "global " + uuid.NewString()
	t.Cleanup(func() {
		_, _ = owner.Exec(context.Background(), `DELETE FROM routing_profiles WHERE name = $1`, global)
	})
	own, err := db.CreateRoutingProfile(ctx, user, "Own", "hiking", preds, sport.ModifierFilters{}, []byte(`{"turn_cost":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateRoutingProfile(ctx, user, "Own", "hiking", preds, sport.ModifierFilters{}, []byte(`{}`)); !errors.Is(err, ErrRoutingProfileNameTaken) {
		t.Fatalf("second profile of that name = %v", err)
	}
	shared, err := db.UpsertGlobalProfile(system, global, "hiking", preds, sport.ModifierFilters{}, []byte(`{"turn_cost":1}`), "system")
	if err != nil {
		t.Fatal(err)
	}

	err = pgx.BeginFunc(foreign, db.Pool, func(tx pgx.Tx) error {
		p, err := LockVisibleRoutingProfileTx(foreign, tx, other, own.ID)
		if p != nil {
			t.Error("a profile of another account is visible")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	changed := []byte(`{"turn_cost":2}`)
	for _, tc := range []struct {
		name, id string
		change   func(context.Context) error
	}{
		{"update", own.ID, func(ctx context.Context) error {
			_, err := db.UpdateRoutingProfile(dbaccount.As(ctx, user), own.ID, "Own", preds, sport.ModifierFilters{}, changed)
			return err
		}},
		{"upsert", shared.ID, func(ctx context.Context) error {
			_, err := db.UpsertGlobalProfile(dbaccount.System(ctx, dbaccount.Maps), global, "hiking", preds, sport.ModifierFilters{}, changed, "system")
			return err
		}},
		{"delete", own.ID, func(ctx context.Context) error {
			return db.DeleteRoutingProfile(dbaccount.As(ctx, user), own.ID, user)
		}},
	} {
		checkWaitsForCopy(ctx, t, db, user, tc.name, tc.id, tc.change)
	}
}

func checkWaitsForCopy(ctx context.Context, t *testing.T, db *DB, user, name, id string, change func(context.Context) error) {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err := LockVisibleRoutingProfileTx(ctx, tx, user, id)
	if err != nil || before == nil {
		t.Fatalf("%s: %v, %v", name, before, err)
	}
	short, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	if err := change(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%s did not wait for the copy: %v", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := change(t.Context()); err != nil {
		t.Errorf("%s after the copy: %v", name, err)
	}
}
