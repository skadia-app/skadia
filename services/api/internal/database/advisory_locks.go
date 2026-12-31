package database

import (
	"context"
	"crypto/sha256"
	"encoding/binary"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// Advisory lock IDs for pg_advisory_xact_lock and, where noted, for
// session-level locks.
//
// Postgres advisory locks use int64 keys. We allocate each feature a unique
// key so that different features can't accidentally block each other.
//
// Rules:
//   - Only add new constants here — never reuse existing ones
//   - Use a descriptive name starting with 'Lock'
//   - Add a brief comment explaining which feature uses it
const (
	// LockBootstrapAdmin serializes the first-admin creation path in
	// CreateBootstrapAdmin and startup dev-user reconciliation so concurrent
	// replicas cannot race between removing the dev placeholder and creating
	// the first administrator.
	LockBootstrapAdmin int64 = 0x666974706970655f // "skadia_" as int64

	// LockGDPRTransferAdmission serializes GDPR export/import admission checks
	// that enforce server-wide active transfer limits.
	LockGDPRTransferAdmission int64 = 0x6669747069705f02

	// LockTilesRolePassword serializes the startup update of the tile server
	// role password across API replicas (EnsureTilesRolePassword).
	LockTilesRolePassword int64 = 0x6669747069705f03

	// LockDeveloperFieldReimport lets only one API instance run the one-off
	// developer field re-import (session-level pg_try_advisory_lock).
	LockDeveloperFieldReimport int64 = 0x6669747069705f04

	// LockAdminStreamDedup ensures at most one admin stream deduplication job
	// runs across all API replicas at a time (session-level pg_try_advisory_lock).
	LockAdminStreamDedup int64 = 0x6669747069705f05

	// LockCountryBoundaryIndex lets only one process build the country
	// boundary index at a time (session-level lock, held by the osm package,
	// which defines the value because it cannot import this package).
	LockCountryBoundaryIndex int64 = osm.CountryBoundaryIndexLockKey

	// LockBackgroundJobRetention lets only one API instance at a time run
	// the finished background job cleanup (session-level pg_try_advisory_lock).
	LockBackgroundJobRetention int64 = 0x6669747069705f06

	// LockOSMRequiredIndexes lets only one process at a time build missing
	// required OSM indexes (session-level lock, held by the osm package,
	// which defines the value because it cannot import this package).
	LockOSMRequiredIndexes int64 = osm.OSMRequiredIndexesLockKey

	// LockGovernanceDerivation makes changes to governance scopes, roles and
	// bindings take turns with each other while the rights derived from them
	// are rebuilt (lockGovernanceDerivationTx).
	LockGovernanceDerivation int64 = 0x6669747069705f08

	// LockRoutePlaceReferences and LockRoutePreviewReferences make handing out
	// the references of one kind and removing expired ones take turns
	// (IssueRouteReferences, SweepRouteReferences).
	LockRoutePlaceReferences   int64 = 0x6669747069705f09
	LockRoutePreviewReferences int64 = 0x6669747069705f0a

	// LockSchemaMigrations lets only one process at a time apply migrations
	// (session-level lock, held by the migrate package; see the constant in
	// dbutil for why it is defined there).
	LockSchemaMigrations int64 = dbutil.SchemaMigrationsLockKey
)

// TryAcquireHotfolderFileLock coordinates replicas even when their mount
// paths differ. The caller must release the claim when acquired is true.
func (db *DB) TryAcquireHotfolderFileLock(ctx context.Context, userID, filename string) (unlock func(), acquired bool, err error) {
	sum := sha256.Sum256([]byte("hotfolder:" + userID + ":" + filename))
	guard, err := userPurgeLockKey(ctx, db.Pool, userID)
	if err != nil {
		return nil, false, err
	}
	file := int64(binary.BigEndian.Uint64(sum[:8]))
	lock, err := dbutil.TrySharedSessionLock(ctx, db.Pool, guard, "hotfolder file", &file)
	if lock == nil {
		return nil, false, err
	}
	return func() { lock.Unlock() }, true, nil
}
