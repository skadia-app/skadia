package settings

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// writeLockName names the advisory lock that serializes settings writes
// across processes. A write takes it exclusively for its transaction, so
// that it reads the stored values, checks them together with its updates
// and writes without another write in between (no lost update, and a rule
// over several keys holds after two concurrent writes). A transaction that
// must see the stored values unchanged until it ends takes it shared
// (LockStoredShared).
const writeLockName = "server_settings_write"

// Querier is the transaction a settings write and its checks run in;
// pgx.Tx implements it.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LockStoredShared takes the settings write lock shared for the transaction
// q: until q ends no settings write commits, so values q reads from
// server_settings stay the stored ones, and a write that starts later sees
// what q wrote. Writes wait for it; shared holders do not wait for each
// other.
func LockStoredShared(ctx context.Context, q Querier) error {
	_, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtext($1))`, writeLockName)
	return err
}

// lockWrite takes the settings write lock exclusively for the transaction q.
func lockWrite(ctx context.Context, q Querier) error {
	_, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, writeLockName)
	return err
}

// Current returns the value of a registered key as it is stored when a
// write starts (env > DB > default, as Get resolves it), read inside the
// write's transaction.
type Current func(key string) string

// Write is a settings write as its checks see it.
type Write struct {
	// Before and After hold the value of every registered key before and
	// after the write (env > DB > default).
	Before, After map[string]string
	// Updated holds the keys the write names (a deleted key is named too).
	Updated map[string]bool
}

// Named reports whether the write names one of keys.
func (w Write) Named(keys ...string) bool {
	for _, k := range keys {
		if w.Updated[k] {
			return true
		}
	}
	return false
}

// changes reports whether the write gives one of keys another value.
func (w Write) changes(keys ...string) bool {
	for _, k := range keys {
		if w.Before[k] != w.After[k] {
			return true
		}
	}
	return false
}

// WriteCheck checks a settings write inside its transaction q, under the
// exclusive write lock, after the per-key validation and the cross-field
// rules of this package. An error aborts the write; an error meant for the
// caller wraps ErrValidation.
type WriteCheck func(ctx context.Context, q Querier, w Write) error

var writeChecks struct {
	sync.RWMutex
	list []WriteCheck
}

// RegisterWriteCheck adds a check every settings write runs, whatever
// route it comes through. Packages that own rules over settings keys
// register their check from init, so that every process linking them
// enforces the rules.
func RegisterWriteCheck(c WriteCheck) {
	writeChecks.Lock()
	defer writeChecks.Unlock()
	writeChecks.list = append(writeChecks.list, c)
}

// CheckWrite runs the registered write checks in the order they were
// registered and returns the first error. The settings store calls it in
// every write; tests of callers that fake the store call it to apply the
// same rules.
func CheckWrite(ctx context.Context, q Querier, w Write) error {
	writeChecks.RLock()
	list := append([]WriteCheck(nil), writeChecks.list...)
	writeChecks.RUnlock()
	for _, c := range list {
		if err := c(ctx, q, w); err != nil {
			return err
		}
	}
	return nil
}
