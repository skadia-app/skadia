package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The account role may not call set_config. Work of an account sets its
// transaction settings through the session helper.
func TestAccountWorkSetsLocalSettings(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), e.user)
	id := e.activity(vtAct{})

	t.Run("value check store", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cache := &lockTimeoutProbeCache{}
		storeValueCheckBestEffort(ctx, tx, cache, id, e.user, "h", valuecheck.Result{})
		if err := tx.Commit(ctx); err != nil || cache.during != "200ms" {
			t.Fatalf("lock_timeout during the store %q, %v", cache.during, err)
		}
		if hash, _, _, err := (PgValueCheckCache{}).Get(ctx, db.Pool, id); err != nil || hash != "h" {
			t.Fatalf("stored result %q, %v", hash, err)
		}
	})
	t.Run("gear merge", func(t *testing.T) {
		primary := gearMergeCreateGear(t, e.db, e.user, "Gravel bike")
		secondary := gearMergeCreateGear(t, e.db, e.user, "Gravel bike (copy)")
		if err := mergeGearNow(ctx, db, e.user, primary, secondary); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("reverted fusion result", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		deletion, err := DeleteRevertedFusionTx(ctx, tx, e.user, id, nil)
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil || len(deletion.deletedIDs) != 1 {
			t.Fatal(deletion.deletedIDs, err)
		}
	})
}
