package dbutil

import "hash/fnv"

// AdvisoryLockKey derives a stable int64 lock key from a string via FNV-64a.
// Use this with pg_advisory_lock / pg_advisory_unlock to avoid importing hash/fnv
// in call sites.
func AdvisoryLockKey(key string) int64 {
	h := fnv.New64a()
	h.Write([]byte(key)) //nolint:errcheck
	return int64(h.Sum64())
}

// SchemaMigrationsLockKey is the session-level advisory lock that lets only
// one process at a time apply migrations to a database. The migrate package
// holds it and the database package lists it with the other lock keys. It is
// defined here and not in migrate: the tests of that package import database,
// so database cannot import it.
const SchemaMigrationsLockKey int64 = 0x6669747069705f07
