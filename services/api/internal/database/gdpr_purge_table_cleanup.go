package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// isTransientPgError reports whether a postgres error is the kind that may
// succeed on a retry: serialization failures, deadlocks, lock-not-available
// races. These are typically caused by concurrent activity on the same rows
// and resolve on their own.
//
// Permanent errors (constraint violations, missing columns, syntax errors,
// permission denied, etc.) return false and are not retried.
func isTransientPgError(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.Code {
	case "40001", // serialization_failure
		"40P01", // deadlock_detected
		"55P03": // lock_not_available
		return true
	}
	return false
}

// deleteUserDataPhase1 deletes non-cascading data on the locked connection.
// Each statement has its own transaction; errors are aggregated for the caller
// to abort before external cleanup or the final user transaction begins.
func (db *DB) deleteUserDataPhase1(ctx context.Context, conn *pgxpool.Conn, userID string) ([]string, []string, []string) {
	// ---- Phase 1: Hypertables + non-cascading dependents (with retry) ----
	//
	// Phase-1 errors are aggregated. Per-table transient errors (serialization
	// failures, deadlocks, lock-not-available) are retried up to 3× with linear
	// backoff. Permanent errors (constraint violations, missing columns) are
	// not retried — they will not succeed on a retry and would just delay the
	// failure report.
	//
	// If ANY delete still fails after retries, the purge aborts BEFORE Phase 1.5
	// and Phase 2 — the user row stays intact and a future cron-run can pick up
	// where this attempt left off (Phase 1 deletes are idempotent: DELETE WHERE
	// on an already-empty table is a no-op).
	var phase1Errors []string

	// Each delete runs in its own transaction configured by
	// configureAccountPurgeTx: the statements are prepared on this pooled
	// connection, and a generic plan would make TimescaleDB decompress nearly
	// every compressed chunk of activity_streams or health_monitoring_samples
	// instead of deleting this user's batches (see forceCustomPlanTx).
	execDelete := func(shared bool, sql string, args ...any) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := configureAccountPurgeTx(ctx, tx); err != nil {
			return err
		}
		execute := func(ctx context.Context) error { _, err := tx.Exec(ctx, sql, args...); return err }
		if shared {
			err = dbaccount.InSystem(ctx, tx, dbaccount.Removal, execute)
		} else {
			err = execute(ctx)
		}
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	retryDelete := func(shared bool, name, sql string, args ...any) {
		if ctx.Err() != nil {
			return // reported once, below
		}
		const maxAttempts = 3
		var lastErr error
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			if err := execDelete(shared, sql, args...); err != nil {
				lastErr = err
				if !isTransientPgError(err) || attempt == maxAttempts {
					break
				}
				backoff := time.Duration(attempt) * 250 * time.Millisecond
				slog.Warn("GDPR: phase1 delete transient error, retrying",
					"table", name, "attempt", attempt, "backoff_ms", backoff.Milliseconds(), "error", err)
				select {
				case <-ctx.Done():
				case <-time.After(backoff):
				}
				continue
			}
			return // success
		}
		slog.Error("GDPR: delete phase1 table failed permanently",
			"table", name, "error", lastErr)
		phase1Errors = append(phase1Errors, fmt.Sprintf("%s: %s", name, lastErr))
	}

	actIDs, err := db.purgeTargetIDs(ctx, "activities", `SELECT id::text FROM activities WHERE user_id = $1`, userID)
	if err != nil {
		return nil, nil, []string{err.Error()}
	}
	segIDs, err := db.purgeTargetIDs(ctx, "segments", `SELECT id::text FROM segments WHERE created_by = $1`, userID)
	if err != nil {
		return nil, nil, []string{err.Error()}
	}
	if len(actIDs) > 0 {
		retryDelete(false, "activity_streams",
			`DELETE FROM activity_streams WHERE activity_id = ANY($1)`, actIDs)
	}

	if len(segIDs) > 0 {
		var hasCourseEligibilityProjection bool
		if err := conn.QueryRow(ctx,
			`SELECT to_regclass('public.target_course_eligibility_projection') IS NOT NULL`).Scan(&hasCourseEligibilityProjection); err != nil {
			slog.Error("GDPR: detect target_course_eligibility_projection failed", "error", err)
			phase1Errors = append(phase1Errors, fmt.Sprintf("target_course_eligibility_projection: %s", err))
		} else if hasCourseEligibilityProjection {
			retryDelete(true, "target_course_eligibility_projection",
				`DELETE FROM target_course_eligibility_projection WHERE target_id = ANY($1)`, segIDs)
		}
		retryDelete(true, "segment_efforts(by_segment)",
			`DELETE FROM segment_efforts WHERE segment_id = ANY($1)`, segIDs)
		var hasLegacySubtypeHints bool
		if err := conn.QueryRow(ctx,
			`SELECT to_regclass('public.segments_legacy_sub_type_hints') IS NOT NULL`).Scan(&hasLegacySubtypeHints); err != nil {
			slog.Error("GDPR: detect segments_legacy_sub_type_hints failed", "error", err)
			phase1Errors = append(phase1Errors, fmt.Sprintf("segments_legacy_sub_type_hints: %s", err))
		} else if hasLegacySubtypeHints {
			retryDelete(false, "segments_legacy_sub_type_hints",
				`DELETE FROM segments_legacy_sub_type_hints WHERE segment_id = ANY($1)`, segIDs)
		}
	}
	if len(actIDs) > 0 {
		// On segments of others, the ranks and counts change. Record that for
		// the owner of each segment, whose counting refresh updates them, with one
		// row per segment so that it works through many in batches. The changes
		// recorded for the account itself go with it.
		retryDelete(true, "segment_efforts(by_activity)", `
			WITH gone AS (
				DELETE FROM segment_efforts WHERE activity_id = ANY($1) RETURNING segment_id
			)
			INSERT INTO counting_changes (user_id, segment_ids)
			SELECT created_by, ARRAY[id] FROM segments
			WHERE id IN (SELECT segment_id FROM gone) AND created_by <> $2`,
			actIDs, userID)
	}

	for _, table := range HealthHypertables {
		retryDelete(false, table,
			fmt.Sprintf(`DELETE FROM %s WHERE user_id = $1`, pgx.Identifier{table}.Sanitize()), userID)
	}
	for _, table := range HealthRegularTables {
		retryDelete(false, table,
			fmt.Sprintf(`DELETE FROM %s WHERE user_id = $1`, pgx.Identifier{table}.Sanitize()), userID)
	}

	// A canceled purge must not go on to the files. If a statement was running,
	// its error says so already.
	if err := ctx.Err(); err != nil && len(phase1Errors) == 0 {
		phase1Errors = append(phase1Errors, err.Error())
	}
	return actIDs, segIDs, phase1Errors
}
