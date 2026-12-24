package dbutil_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// The key that the server computes is the one that a statement finds with
// the same expression, and a failed statement keeps its cause.
func TestServerAdvisoryLockKey(t *testing.T) {
	const keySQL = `hashtextextended('dbutil_test:' || $1, 0)`
	pool := testdb.Open(t)
	key, err := dbutil.ServerAdvisoryLockKey(t.Context(), pool, "test", keySQL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	held := func() (held bool) {
		t.Helper()
		if err := pool.QueryRow(t.Context(),
			`SELECT `+keySQL+` IN (`+dbutil.HeldSessionLockKeysSQL+`)`, "synthetic").Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if held() {
		t.Fatal("the lock is held before the test took it")
	}
	lock, err := dbutil.TrySessionLock(t.Context(), pool, key, "test")
	if err != nil || lock == nil {
		t.Fatalf("lock on the key of the server: acquired = %t, error = %v", lock != nil, err)
	}
	defer lock.Unlock()
	if !held() {
		t.Error("the expression does not find the lock on the key of the server")
	}
	if !lock.Unlock() {
		t.Fatal("release not confirmed")
	}

	_, err = dbutil.ServerAdvisoryLockKey(t.Context(), testdb.OpenFailing(t, "hashtextextended"), "test", keySQL, "synthetic")
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "key of the test lock") {
		t.Fatalf("failed key statement = %v, want the name of the lock and context.Canceled", err)
	}
}
