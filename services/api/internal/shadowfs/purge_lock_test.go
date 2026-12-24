package shadowfs

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// The purge of an account waits for a purge that another session runs, and
// leaves the lock free when it is done.
func TestDeleteAllForUserWaitsForARunningPurge(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	base := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	userID := uuid.NewString()
	key := dbutil.AdvisoryLockKey("shadowfs:" + userID)

	holder, err := dbutil.TrySessionLock(ctx, pool, key, "running purge")
	if err != nil || holder == nil {
		t.Fatalf("lock of the running purge: %v, %v", holder, err)
	}
	// On a failed test the deferred release lets a waiting purge go on; the
	// context of the test then ends it before the pool closes.
	defer holder.Unlock()

	done := make(chan error, 1)
	go func() { done <- fs.DeleteAllForUser(ctx, userID) }()
	defer func() {
		// A purge that ended before it reached the lock explains a failure
		// of the wait below.
		if t.Failed() {
			select {
			case err := <-done:
				t.Logf("purge ended with: %v", err)
			default:
			}
		}
	}()
	// The key is new, so the session that blocks on it is the purge.
	testdb.WaitAdvisoryLockWaiter(t, pool, key)
	if !holder.Unlock() {
		t.Fatal("release not confirmed")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("purge after the release: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("purge did not run after the release")
	}

	again, err := dbutil.TrySessionLock(ctx, pool, key, "check")
	if err != nil || again == nil {
		t.Fatalf("lock after the purge: %v, %v", again, err)
	}
	again.Unlock()
}
