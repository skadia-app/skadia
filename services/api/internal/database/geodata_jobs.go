package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// ResourceClassGeodata is the resource class of everything that writes OSM
// tables or geodata files. Cluster-wide, at most one such job runs at a time.
const ResourceClassGeodata = "geodata"

// LegacyGeodataJobTypes lists the job types that handlers insert for work
// on OSM tables or geodata files without a resource class on the row. A
// running row of one of these types occupies the geodata slot exactly like a
// running row with resource_class = 'geodata'. Child jobs started by a
// running umbrella job (osm_enrichment, coverage_build, tile_build after an
// import) are listed so the slot stays occupied while a child outlives its
// parent. osm_delete is written by the region deletion.
var LegacyGeodataJobTypes = []string{
	"osm_import",
	"osm_update",
	"osm_update_all",
	"osm_enrichment",
	"osm_delete",
	"tile_build",
	"coverage_build",
	"dem_download",
	"dem_import",
	"brouter_segment_download",
	"brouter_segment_build",
}

// ResourceLockName returns the name whose hashtext() keys the transaction
// advisory lock that serializes claims of a resource class. The SQL side
// always uses pg_advisory_xact_lock(hashtext(name)) or
// pg_try_advisory_xact_lock(hashtext(name)), so every caller must take the
// key through this function.
func ResourceLockName(class string) string {
	return "skadia.tasks.resource." + class
}

// geodataLockTimeout bounds the wait for the geodata claim lock. The lock is
// held only for the short claim transaction, never during the work.
const geodataLockTimeout = "5s"

// GeodataSlotBusy reports whether a job occupies the cluster-wide geodata
// slot: a running row with resource_class = 'geodata' or of one of the
// LegacyGeodataJobTypes. Call it while holding the geodata resource lock so
// that the answer stays valid until the claiming row is inserted.
func GeodataSlotBusy(ctx context.Context, q Querier) (bool, error) {
	var busy bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM background_jobs
			 WHERE status = 'running'
			   AND (resource_class = $1 OR job_type = ANY($2::text[]))
		)`, ResourceClassGeodata, LegacyGeodataJobTypes).Scan(&busy)
	if err != nil {
		return false, fmt.Errorf("check geodata slot: %w", err)
	}
	return busy, nil
}

// isLockTimeoutError reports whether a statement gave up after lock_timeout.
func isLockTimeoutError(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "55P03" // lock_not_available
}

// BeginGeodataJob runs fn, which inserts the top-level job row of a geodata
// job, only when the cluster-wide geodata slot is free. It opens a short
// transaction, takes the geodata resource lock (waiting at most 5 s),
// checks the slot, runs fn and commits. The lock is released at commit; from
// then on the inserted running row occupies the slot.
//
// busy is true, with a nil error, when the lock could not be obtained in time
// or another geodata job is running; fn is then not called. An error from fn
// is returned unchanged and rolls the transaction back.
func (db *DB) BeginGeodataJob(ctx context.Context, fn func(tx pgx.Tx) error) (busy bool, err error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin geodata job: %w", err)
	}
	defer tx.Rollback(ctx)

	var previous string
	if err := tx.QueryRow(ctx, "SHOW lock_timeout").Scan(&previous); err != nil {
		return false, fmt.Errorf("read lock timeout: %w", err)
	}
	if err := dbaccount.SetLocal(ctx, tx, "lock_timeout", geodataLockTimeout); err != nil {
		return false, fmt.Errorf("set lock timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, ResourceLockName(ResourceClassGeodata)); err != nil {
		if isLockTimeoutError(err) {
			return true, nil
		}
		return false, fmt.Errorf("lock geodata slot: %w", err)
	}
	busy, err = GeodataSlotBusy(ctx, tx)
	if err != nil {
		return false, err
	}
	if busy {
		return true, nil
	}
	// The timeout only guards the claim lock; fn's statements wait normally.
	if err := dbaccount.SetLocal(ctx, tx, "lock_timeout", previous); err != nil {
		return false, fmt.Errorf("reset lock timeout: %w", err)
	}
	if err := fn(tx); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit geodata job: %w", err)
	}
	return false, nil
}
