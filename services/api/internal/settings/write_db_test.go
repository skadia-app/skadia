package settings

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Keys of the write tests: plain values without cross-field rules here.
const (
	writeTestKeyA = "tasks.min_free_disk_gb"
	writeTestKeyB = "tasks.geodata_max_runtime_hours"
)

// writeTestExclusion switches on the test write check: keyA and keyB must
// not both be "0" after a write that names either.
var writeTestExclusion atomic.Bool

var errWriteTestExcluded = fmt.Errorf("%w: both zero", ErrValidation)

func init() {
	RegisterWriteCheck(func(_ context.Context, _ Querier, w Write) error {
		if !writeTestExclusion.Load() || !w.Named(writeTestKeyA, writeTestKeyB) {
			return nil
		}
		if w.After[writeTestKeyA] == "0" && w.After[writeTestKeyB] == "0" {
			return errWriteTestExcluded
		}
		return nil
	})
}

func clearWriteTestKeys(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	del := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = ANY($1)`,
			[]string{writeTestKeyA, writeTestKeyB})
	}
	del()
	t.Cleanup(del)
}

// waitForLockWaiter blocks until some session of the test database waits
// for an advisory lock and reports whether one did within 10 s. Callers
// release what they hold before they fail, so that no goroutine keeps a
// connection the pool cleanup waits for.
func waitForLockWaiter(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		if err := pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
				 AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
			t.Error(err)
			return false
		}
		if waiting {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("no session waits for the settings write lock")
	return false
}

// Two concurrent read-modify-writes of one key: the second reads what the
// first wrote, so no change is lost.
func TestSettingsUpdate_NoLostUpdate(t *testing.T) {
	pool := settingsTestPool(t)
	clearWriteTestKeys(t, pool)
	store := newTestSettingsStore(t, pool)
	ctx := context.Background()
	v := "1"
	if _, err := store.Put(ctx, map[string]*string{writeTestKeyA: &v}, ""); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	increment := func(hold <-chan struct{}) error {
		_, err := store.Update(ctx, "", func(cur Current) (map[string]*string, error) {
			if hold != nil {
				close(entered)
				<-hold
			}
			n, err := strconv.Atoi(cur(writeTestKeyA))
			if err != nil {
				return nil, err
			}
			next := strconv.Itoa(n + 1)
			return map[string]*string{writeTestKeyA: &next}, nil
		})
		return err
	}
	hold := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Go(func() { errs[0] = increment(hold) })
	// The first write holds the lock inside fn; the second waits for it.
	<-entered
	wg.Go(func() { errs[1] = increment(nil) })
	waited := waitForLockWaiter(t, pool)
	close(hold)
	wg.Wait()
	if !waited {
		t.FailNow()
	}
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT value FROM server_settings WHERE key = $1`, writeTestKeyA).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "3" {
		t.Errorf("stored %s after two increments of 1, want 3", got)
	}
	if store.Get(writeTestKeyA).Value != "3" {
		t.Errorf("cache = %q, want 3", store.Get(writeTestKeyA).Value)
	}
}

// Two concurrent writes, each allowed on its own, that a write check
// refuses together: the second sees the first's value and is refused.
func TestSettingsUpdate_WriteCheckOnStoredValues(t *testing.T) {
	pool := settingsTestPool(t)
	clearWriteTestKeys(t, pool)
	writeTestExclusion.Store(true)
	t.Cleanup(func() { writeTestExclusion.Store(false) })
	store := newTestSettingsStore(t, pool)
	other := newTestSettingsStore(t, pool) // a second process with its own cache
	ctx := context.Background()
	zero := "0"

	hold, entered := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	var errA, errB error
	wg.Go(func() {
		_, errA = store.Update(ctx, "", func(Current) (map[string]*string, error) {
			close(entered)
			<-hold
			return map[string]*string{writeTestKeyA: &zero}, nil
		})
	})
	<-entered
	wg.Go(func() { _, errB = other.Put(ctx, map[string]*string{writeTestKeyB: &zero}, "") })
	waited := waitForLockWaiter(t, pool)
	close(hold)
	wg.Wait()
	if !waited {
		t.FailNow()
	}
	if errA != nil {
		t.Fatalf("first write: %v", errA)
	}
	if !errors.Is(errB, errWriteTestExcluded) || !errors.Is(errB, ErrValidation) {
		t.Fatalf("second write = %v, want the check's refusal", errB)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM server_settings WHERE key = $1`, writeTestKeyB).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("the refused write was stored")
	}

	// The check sees the stored value even when this process's cache is
	// stale: other never read keyA = 0.
	if other.Get(writeTestKeyA).Value == "0" {
		t.Skip("cache already refreshed")
	}
	if _, err := other.Put(ctx, map[string]*string{writeTestKeyB: &zero}, ""); !errors.Is(err, errWriteTestExcluded) {
		t.Errorf("stale cache write = %v, want the check's refusal", err)
	}
	// Deleting keyA (back to its default) makes the pair valid again.
	if _, err := other.Update(ctx, "", func(Current) (map[string]*string, error) {
		return map[string]*string{writeTestKeyA: nil, writeTestKeyB: &zero}, nil
	}); err != nil {
		t.Errorf("delete and write: %v", err)
	}
}

// A transaction holding the shared lock keeps writes out until it ends; an
// error of fn aborts the write without a change; an empty update writes
// nothing.
func TestSettingsUpdate_SharedLockAndAbort(t *testing.T) {
	pool := settingsTestPool(t)
	clearWriteTestKeys(t, pool)
	store := newTestSettingsStore(t, pool)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := LockStoredShared(ctx, tx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	five := "5"
	go func() {
		_, err := store.Put(ctx, map[string]*string{writeTestKeyA: &five}, "")
		done <- err
	}()
	waited := waitForLockWaiter(t, pool)
	select {
	case err := <-done:
		t.Fatalf("write finished while the shared lock was held: %v", err)
	default:
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || !waited {
		t.Fatal(err)
	}

	boom := errors.New("boom")
	if _, err := store.Update(ctx, "", func(Current) (map[string]*string, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Errorf("fn error = %v", err)
	}
	changed, err := store.Update(ctx, "", func(Current) (map[string]*string, error) { return nil, nil })
	if err != nil || changed != nil {
		t.Errorf("empty update = %v, %v", changed, err)
	}
	if store.Get(writeTestKeyA).Value != "5" {
		t.Errorf("value = %q, want 5", store.Get(writeTestKeyA).Value)
	}
}
