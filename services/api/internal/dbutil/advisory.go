package dbutil

import (
	"context"
	"fmt"
	"hash/fnv"
)

// AdvisoryLockKey derives a stable int64 lock key from a string via FNV-64a.
// Use this with pg_advisory_lock / pg_advisory_unlock to avoid importing hash/fnv
// in call sites.
func AdvisoryLockKey(key string) int64 {
	h := fnv.New64a()
	h.Write([]byte(key)) //nolint:errcheck
	return int64(h.Sum64())
}

// ServerAdvisoryLockKey asks the server for an advisory lock key that it
// computes from keySQL, an SQL expression of type bigint over the parameters
// args, such as hashtextextended('name:' || $1, 0). It serves a lock whose
// key other statements or other versions of the program compute in SQL: the
// expression stays the one definition of the key. keySQL is text of the
// program, never input. name names the lock in the error.
func ServerAdvisoryLockKey(ctx context.Context, db sessionLockQuerier, name, keySQL string, args ...any) (int64, error) {
	var key int64
	if err := db.QueryRow(ctx, `SELECT `+keySQL, args...).Scan(&key); err != nil {
		return 0, fmt.Errorf("key of the %s lock: %w", name, err)
	}
	return key, nil
}

// SchemaMigrationsLockKey is the session-level advisory lock that lets only
// one process at a time apply migrations to a database. The migrate package
// holds it and the database package lists it with the other lock keys. It is
// defined here and not in migrate: the tests of that package import database,
// so database cannot import it.
const SchemaMigrationsLockKey int64 = 0x6669747069705f07
