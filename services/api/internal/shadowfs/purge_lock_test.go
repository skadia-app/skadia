package shadowfs

import (
	"os"
	"strings"
	"testing"
	"time"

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
	userID := createShadowFSTestUser(t, pool)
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

func TestPurgeChecksLockBeforeNextRemoval(t *testing.T) {
	for _, step := range []string{"file removed", "registrations removed"} {
		t.Run(step, func(t *testing.T) {
			u, id, _ := purgeFixture(t, "local", 21)
			dir := id
			if step == "registrations removed" {
				dir = "former"
				storageSQL(t, u.pool, "UPDATE user_files SET storage_path=replace(storage_path,$1,'former')", id)
			}
			for i := 1; i <= 21; i++ {
				putLibraryFile(t, u.basePath, purgeKey(dir, i))
			}
			ctx := t.Context()
			lock, err := dbutil.AcquireSessionLock(ctx, u.pool, dbutil.AdvisoryLockKey("shadowfs:"+id), "test purge")
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Unlock()
			root, err := os.OpenRoot(u.basePath)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			p := accountPurge{UnifiedShadowFS: u, user: id, root: root, lock: lock, roots: []string{id}, places: map[storageLocation]*purgePlace{}}
			var removed int
			p.changed = func(event string) {
				if event == "file removed" {
					removed++
				}
				if event == step {
					if _, err := lock.Conn().Exec(ctx, "SELECT pg_advisory_unlock_all()"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := p.inventoryFiles(ctx); err != nil {
				t.Fatal(err)
			}
			if err := p.prepare(ctx); err != nil {
				t.Fatal(err)
			}
			if err := p.run(ctx); err == nil || !strings.Contains(err.Error(), "lock failure") {
				t.Fatalf("lock lost: %v", err)
			}
			want := 1
			if step == "registrations removed" {
				want = 20
			}
			if removed != want {
				t.Fatalf("removed %d, want %d", removed, want)
			}
		})
	}
}

func TestPurgeChecksLockBeforeMarkerRename(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	ctx := t.Context()
	lock, err := dbutil.AcquireSessionLock(ctx, u.pool, dbutil.AdvisoryLockKey("shadowfs:"+id), "test purge")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	root, err := os.OpenRoot(u.basePath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p := accountPurge{UnifiedShadowFS: u, user: id, root: root, lock: lock, places: map[storageLocation]*purgePlace{}}
	p.changed = func(event string) {
		if event == "marker staged" {
			if _, err := lock.Conn().Exec(ctx, "SELECT pg_advisory_unlock_all()"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := p.writeMarker(ctx, p.place("local", "")); err == nil {
		t.Fatal("published a marker without the account lock")
	}
	checkLibraryFile(t, u.basePath, markerDir+"/"+id, false)
}
