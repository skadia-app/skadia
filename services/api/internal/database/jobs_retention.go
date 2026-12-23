package database

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// backgroundJobTerminalStatuses lists background_jobs statuses after which a
// job never runs again. Unknown statuses are never deleted by retention.
var backgroundJobTerminalStatuses = []string{"completed", "completed_with_errors", "failed", "cancelled"}

// BackgroundJobReportTypes are job types whose finished row is itself a
// record someone reads later, so they follow the longer report retention:
//   - admin_stream_dedup: the latest row backs the admin dedup report
//     (GET /api/v1/admin/streams/dedup/latest).
//   - recalc_best_efforts_all: the all-users best-efforts recalculation run
//     by admins.
//   - gdpr_purge: the purge tracking row kept after an account is deleted.
var BackgroundJobReportTypes = []string{"admin_stream_dedup", "recalc_best_efforts_all", "gdpr_purge"}

// BackgroundJobRetention is the retention policy for finished background
// jobs, in whole days. A value of 0 disables deletion for that class.
type BackgroundJobRetention struct {
	// Days applies to every job type not in BackgroundJobReportTypes.
	Days int
	// ReportDays applies to BackgroundJobReportTypes.
	ReportDays int
}

const (
	// backgroundJobRetentionBatchSize bounds the rows removed by one DELETE
	// so a large backlog never holds locks or produces WAL in one statement.
	backgroundJobRetentionBatchSize = 1000
	// backgroundJobRetentionBatchPause spaces full batches so a backlog does
	// not saturate the database.
	backgroundJobRetentionBatchPause = 100 * time.Millisecond
	// backgroundJobRetentionMaxDays mirrors config.MaxBackgroundJobRetentionDays
	// (this package cannot import config).
	backgroundJobRetentionMaxDays = 36500
)

// backgroundJobAgePredicates select expired rows in two index-backed passes:
// rows with finished_at use background_jobs_finished; terminal rows written
// without finished_at are aged by COALESCE(updated_at, started_at) through
// background_jobs_unfinished_activity. $2 is the retention in days.
var backgroundJobAgePredicates = []string{
	`j.finished_at < NOW() - make_interval(days => $2)`,
	`j.finished_at IS NULL AND COALESCE(j.updated_at, j.started_at) < NOW() - make_interval(days => $2)`,
}

// RunBackgroundJobRetention deletes expired finished background jobs under a
// cluster-wide session advisory lock, so one replica runs the cleanup at a
// time. It returns ran=false without deleting anything when another replica
// holds the lock.
func (db *DB) RunBackgroundJobRetention(ctx context.Context, policy BackgroundJobRetention) (deleted int64, ran bool, err error) {
	if err := policy.validate(); err != nil {
		return 0, false, err
	}
	if policy.Days == 0 && policy.ReportDays == 0 {
		return 0, true, nil
	}
	unlock, acquired, err := db.TryAcquireSessionAdvisoryLock(ctx, LockBackgroundJobRetention, "background_job_retention")
	if err != nil {
		return 0, false, err
	}
	if !acquired {
		return 0, false, nil
	}
	defer unlock()
	deleted, err = db.deleteExpiredBackgroundJobs(ctx, policy, backgroundJobRetentionBatchSize, backgroundJobRetentionBatchPause)
	return deleted, true, err
}

func (p BackgroundJobRetention) validate() error {
	for _, d := range []int{p.Days, p.ReportDays} {
		if d < 0 || d > backgroundJobRetentionMaxDays {
			return fmt.Errorf("background job retention must be 0..%d days, got %d", backgroundJobRetentionMaxDays, d)
		}
	}
	return nil
}

// deleteExpiredBackgroundJobs deletes finished background jobs older than
// the policy and returns the number of deleted rows.
//
// Jobs that still own GDPR export/import storage are kept until the
// artifact cleanup has released it: rows with a non-null artifact or a
// non-empty file_path in metadata, or with an unreleased
// gdpr_artifact_reservations row (which would otherwise cascade away).
//
// Batches are selected with FOR UPDATE SKIP LOCKED, so even without the
// advisory lock concurrent runs never delete a row twice or wait on each
// other's batch.
func (db *DB) deleteExpiredBackgroundJobs(ctx context.Context, policy BackgroundJobRetention, batchSize int, pause time.Duration) (int64, error) {
	if err := policy.validate(); err != nil {
		return 0, err
	}
	if batchSize < 1 {
		return 0, fmt.Errorf("background job retention batch size must be positive, got %d", batchSize)
	}
	classes := []struct {
		typeFilter string
		days       int
	}{
		{`NOT (j.job_type = ANY($4::text[]))`, policy.Days},
		{`j.job_type = ANY($4::text[])`, policy.ReportDays},
	}
	var total int64
	for _, class := range classes {
		if class.days == 0 {
			continue
		}
		for _, age := range backgroundJobAgePredicates {
			query := fmt.Sprintf(`
				WITH expired AS (
					SELECT j.id
					FROM background_jobs j
					WHERE j.status = ANY($1::text[])
					  AND %s
					  AND %s
					  AND COALESCE(j.metadata->'artifact', 'null'::jsonb) = 'null'::jsonb
					  AND NULLIF(j.metadata->>'file_path', '') IS NULL
					  AND NOT EXISTS (
					        SELECT 1
					        FROM gdpr_artifact_reservations r
					        WHERE r.job_id = j.id
					          AND r.released_at IS NULL
					      )
					LIMIT $3
					FOR UPDATE OF j SKIP LOCKED
				)
				DELETE FROM background_jobs b
				USING expired
				WHERE b.id = expired.id`, class.typeFilter, age)
			for {
				if err := ctx.Err(); err != nil {
					return total, err
				}
				tag, err := db.Pool.Exec(ctx, query,
					backgroundJobTerminalStatuses, class.days, batchSize, BackgroundJobReportTypes)
				if err != nil {
					return total, fmt.Errorf("delete expired background jobs: %w", err)
				}
				deleted := tag.RowsAffected()
				total += deleted
				if deleted < int64(batchSize) {
					break
				}
				if pause > 0 {
					select {
					case <-ctx.Done():
						return total, ctx.Err()
					case <-time.After(pause):
					}
				}
			}
		}
	}
	return total, nil
}

// TryAcquireSessionAdvisoryLock pins a pooled connection and tries the
// session-level advisory lock key on it. When acquired is true, the caller
// must call unlock, which releases the lock and returns the connection, or
// closes the backend session if the unlock fails so the lock cannot leak
// into a reused connection.
func (db *DB) TryAcquireSessionAdvisoryLock(ctx context.Context, key int64, name string) (unlock func(), acquired bool, err error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("acquire connection for %s lock: %w", name, err)
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&acquired); err != nil {
		if ctx.Err() != nil {
			destroyPooledConn(conn)
		} else {
			conn.Release()
		}
		return nil, false, fmt.Errorf("pg_try_advisory_lock %s: %w", name, err)
	}
	if !acquired {
		conn.Release()
		return nil, false, nil
	}
	return sessionAdvisoryUnlock(conn, key, name), true, nil
}

// AcquireSessionAdvisoryLock is TryAcquireSessionAdvisoryLock for a caller
// that waits for the lock: it returns when the lock is held or ctx ends.
// The caller must call unlock. For a waiter that gives up, pgx cancels the
// statement and closes the session, which drops a lock the server granted
// in the meantime.
func (db *DB) AcquireSessionAdvisoryLock(ctx context.Context, key int64, name string) (unlock func(), err error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection for %s lock: %w", name, err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		// The session may still be waiting for the lock or hold it: it is
		// closed so that the lock cannot stay on a reused connection.
		destroyPooledConn(conn)
		return nil, fmt.Errorf("pg_advisory_lock %s: %w", name, err)
	}
	return sessionAdvisoryUnlock(conn, key, name), nil
}

// sessionAdvisoryUnlock returns the release of a session-level advisory lock
// held on conn. It does not depend on the context of the caller, runs once,
// and returns the connection to the pool, or closes the backend session when
// the unlock fails so that the lock cannot leak into a reused connection.
func sessionAdvisoryUnlock(conn *pgxpool.Conn, key int64, name string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var unlocked bool
			if err := conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil || !unlocked {
				slog.Warn("advisory unlock failed; closing backend session", "lock", name, "unlocked", unlocked, "error", err)
				destroyPooledConn(conn)
				return
			}
			conn.Release()
		})
	}
}
