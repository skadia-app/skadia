package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// HealthHypertables lists health tables backed by TimescaleDB hypertables.
// These are deleted explicitly in Phase 1 of DeleteUserData because
// TimescaleDB hypertables can have issues with cascading deletes.
var HealthHypertables = []string{
	"health_daily_summary", "health_sleep", "health_snapshots",
	"health_hrv_night_values", "health_monitoring_samples",
}

// HealthRegularTables lists health tables stored as regular PostgreSQL tables.
var HealthRegularTables = []string{
	"health_weight_entries", "health_blood_pressure", "health_fitness_age",
	"health_stress_snapshots", "health_spo2_snapshots",
	"health_training_load", "health_readiness_scores",
}

// AllHealthTables returns a combined slice of all health tables (hypertables + regular).
func AllHealthTables() []string {
	return append(append([]string{}, HealthHypertables...), HealthRegularTables...)
}

// PurgeDeletedUsers finds users whose deleted_at is >30 days ago and purges them.
// Intended to be called by a daily cleanup job.
// storageCleanup is an optional callback that deletes all stored files for a user;
// pass nil to skip external storage cleanup.
func (db *DB) PurgeDeletedUsers(ctx context.Context, storageCleanup func(ctx context.Context, userID string) error) error {
	rows, err := db.Pool.Query(ctx,
		`SELECT id FROM users WHERE deleted_at IS NOT NULL AND deleted_at < NOW() - INTERVAL '30 days'`)
	if err != nil {
		return fmt.Errorf("query expired deleted users: %w", err)
	}
	defer rows.Close()

	var userIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			slog.Error("GDPR purge: scan user id failed", "error", err)
			continue
		}
		userIDs = append(userIDs, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate expired deleted users: %w", err)
	}

	for _, uid := range userIDs {
		if err := db.DeleteUserData(ctx, uid, storageCleanup); err != nil {
			if errors.Is(err, ErrPurgeSkipped) {
				slog.Info("GDPR purge skipped (user revoked deletion)", "user_id", uid)
			} else {
				slog.Error("GDPR purge failed for user", "user_id", uid, "error", err)
			}
			// Continue with other users — don't let one failure block the rest.
		}
	}
	return nil
}

// ErrPurgeSkipped is returned when a purge is requested but the user is no
// longer marked for deletion (or another worker holds the per-user advisory
// lock). Callers (notably PurgeDeletedUsers) should treat this as a non-error
// and continue with the next user.
var ErrPurgeSkipped = errors.New("GDPR: purge skipped: user not marked for deletion or already in progress")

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

// DeleteUserData performs a multi-phase GDPR data deletion for a single user.
//
// Audit-Trail (Option H — Audit-First architecture):
//
//	A persistent audit trail is written to auth_audit_log via LogAuthEvent.
//	auth_audit_log.user_id is ON DELETE SET NULL by design, so the audit
//	entries survive the user-row deletion. The events are:
//	  - gdpr_purge_started   — at the very beginning
//	  - gdpr_purge_skipped   — when the user is no longer marked for deletion
//	  - gdpr_purge_failed    — on any hard failure (with phase + error details)
//	  - gdpr_purge_completed — on success
//	background_jobs is used only as ephemeral live-status for the admin UI;
//	it is NOT the source of truth for audit (background_jobs rows are
//	disposable and may be cleaned up later).
//
// Phases:
//
//	Phase 1 (outside TX):
//	  Delete TimescaleDB hypertable rows + activity_streams + segment_efforts
//	  (own-segment + own-activity efforts) + health regular tables. Errors are
//	  AGGREGATED and trigger fail-fast: a single Phase 1 failure aborts the
//	  whole purge BEFORE Phase 1.5 / Phase 2 run, so the user row stays
//	  intact and a retry can pick up where this attempt left off (Phase 1
//	  deletes are idempotent — DELETE WHERE on already-empty table is a no-op).
//
//	Phase 1.5 (best-effort, outside TX):
//	  External storage cleanup via storageCleanup callback. Failures are
//	  logged as WARN but do NOT block the purge (best-effort by spec).
//
//	Phase 2 (TX):
//	  Transactional delete of everything else. The final DELETE FROM users
//	  cascades to ~45 dependent tables via ON DELETE CASCADE.
//
// storageCleanup is an optional callback that deletes all stored files for
// a user; pass nil to skip external storage cleanup.
func (db *DB) DeleteUserData(ctx context.Context, userID string, storageCleanup func(ctx context.Context, userID string) error) error {
	startedAt := time.Now()
	slog.Info("GDPR purge starting", "user_id", userID)

	// ---- Acquire dedicated connection + per-user advisory lock ----
	//
	// The advisory lock makes the entire purge per-user serialised across the
	// whole cluster: two pods (or two goroutines in the same pod) cannot purge
	// the same user concurrently. Without this, they would race on:
	//   - the unique partial index `idx_bg_jobs_one_running` (would reject the
	//     second INSERT with 23505 silently if we still ignored the error)
	//   - Phase 1 deletes (idempotent but doubly wasteful)
	//   - Phase 2 TX on the user row (FOR UPDATE serialises but only AFTER both
	//     pods have already done all of Phase 1's heavy lifting)
	//
	// The lock is held on a dedicated connection checked out from the pool for
	// the entire purge, then released on conn.Release() at the end. We use a
	// session-level lock (pg_try_advisory_lock) rather than transaction-level
	// because Phase 1 runs OUTSIDE any TX, so the lock has to outlive multiple
	// statements.
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("GDPR: acquire connection: %w", err)
	}
	defer conn.Release()

	var locked bool
	if err := conn.QueryRow(ctx,
		`SELECT pg_try_advisory_lock(hashtextextended('gdpr_purge:' || $1, 0))`, userID).Scan(&locked); err != nil {
		return fmt.Errorf("GDPR: acquire advisory lock: %w", err)
	}
	if !locked {
		slog.Warn("GDPR: another purge for this user is in progress, skipping", "user_id", userID)
		return ErrPurgeSkipped
	}
	defer func() {
		if _, err := conn.Exec(ctx,
			`SELECT pg_advisory_unlock(hashtextextended('gdpr_purge:' || $1, 0))`, userID); err != nil {
			slog.Warn("GDPR: release advisory lock failed", "user_id", userID, "error", err)
		}
	}()

	// ---- Audit: gdpr_purge_started (HARD-FAIL if the audit insert errors) ----
	//
	// The audit trail MUST exist for compliance. If we cannot write the
	// "started" event, abort BEFORE doing any data work — the absence of an
	// audit trail is itself a GDPR violation. LogAuthEventStrict returns the
	// error so we can fail fast here.
	if err := db.LogAuthEventStrict(ctx, userID, "gdpr_purge_started", "", "system", map[string]string{
		"user_id": userID, // also in details so it stays visible after FK SET NULL
	}); err != nil {
		slog.Error("GDPR_AUDIT_LOST: gdpr_purge_started insert failed, aborting purge",
			"user_id", userID, "error", err)
		return fmt.Errorf("GDPR: audit gdpr_purge_started: %w", err)
	}

	// ---- Insert tracking row (advisory-lock-protected, no race possible) ----
	//
	// The lock guarantees no concurrent INSERT, so we can safely DELETE any
	// leftover 'running' row from a crashed previous attempt and INSERT-RETURNING
	// our own. We capture the id explicitly so all subsequent UPDATEs target
	// THIS purge attempt and never accidentally hit a stale row.
	if _, err := conn.Exec(ctx, `DELETE FROM background_jobs
		WHERE job_type = 'gdpr_purge' AND user_id = $1 AND status = 'running'`, userID); err != nil {
		// A real database failure also fails the INSERT below, which records
		// gdpr_purge_failed; a leftover row alone does not block the purge.
		slog.Warn("GDPR: clear stale purge rows failed", "user_id", userID, "error", err)
	}
	var purgeJobID string
	if err := conn.QueryRow(ctx, `INSERT INTO background_jobs (id, job_type, user_id, status)
		VALUES (gen_random_uuid(), 'gdpr_purge', $1, 'running')
		RETURNING id`, userID).Scan(&purgeJobID); err != nil {
		// Tracking row failed — purge cannot proceed safely.
		if auditErr := db.LogAuthEventStrict(ctx, "", "gdpr_purge_failed", "", "system", map[string]string{
			"user_id": userID,
			"phase":   "init",
			"error":   err.Error(),
		}); auditErr != nil {
			slog.Error("GDPR_AUDIT_LOST: gdpr_purge_failed (init) insert failed",
				"user_id", userID, "error", auditErr)
		}
		return fmt.Errorf("GDPR: insert tracking job: %w", err)
	}

	// recordPurgeFailure marks the background_jobs row as failed AND writes
	// a persistent gdpr_purge_failed event to auth_audit_log with phase + error
	// details. Both writes happen on the locked connection so they remain
	// per-user serialised. If the audit insert ALSO fails, log at ERROR level
	// with a special "GDPR_AUDIT_LOST" tag so a centralised log alert can fire
	// — the caller is already in failure state and cannot meaningfully recover.
	//
	// Outside-TX background_jobs update: spec Phase 0.3 explicitly permits
	// this — a failed purge MUST be visible to admins even if the TX is
	// rolled back. Phase 0.3 forbids markJobDone (success) outside TX, NOT
	// the failure-status outside TX.
	//
	// Audit event uses user_id="" (NULL in DB) and stores the actual purged
	// user-id under details.user_id. This avoids FK violations when the failure
	// happens AFTER `DELETE FROM users` (the user row is gone but the audit
	// insert would otherwise FK-violate).
	//
	// The phase-2 transaction runs on conn as well, so a job status write on
	// conn while it is open would become part of it: it fails once the
	// transaction is aborted, and the deferred rollback discards it otherwise.
	// rollbackPhase2Tx ends that transaction first.
	var phase2Tx pgx.Tx
	rollbackPhase2Tx := func() {
		if phase2Tx != nil {
			_ = phase2Tx.Rollback(ctx)
			phase2Tx = nil
		}
	}
	recordPurgeFailure := func(phase, errMsg string) {
		rollbackPhase2Tx()
		if _, err := conn.Exec(ctx, `UPDATE background_jobs SET status = 'failed', error = $2, finished_at = NOW()
			WHERE id = $1`, purgeJobID, errMsg); err != nil {
			slog.Error("GDPR: recordPurgeFailure update failed", "user_id", userID, "error", err)
		}
		if err := db.LogAuthEventStrict(ctx, "", "gdpr_purge_failed", "", "system", map[string]string{
			"user_id": userID,
			"phase":   phase,
			"error":   errMsg,
		}); err != nil {
			slog.Error("GDPR_AUDIT_LOST: gdpr_purge_failed event could not be written",
				"user_id", userID, "phase", phase, "audit_error", err)
		}
	}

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
	execDelete := func(sql string, args ...any) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := configureAccountPurgeTx(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	retryDelete := func(name, sql string, args ...any) {
		const maxAttempts = 3
		var lastErr error
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			if err := execDelete(sql, args...); err != nil {
				lastErr = err
				if !isTransientPgError(err) || attempt == maxAttempts {
					break
				}
				backoff := time.Duration(attempt) * 250 * time.Millisecond
				slog.Warn("GDPR: phase1 delete transient error, retrying",
					"table", name, "attempt", attempt, "backoff_ms", backoff.Milliseconds(), "error", err)
				time.Sleep(backoff)
				continue
			}
			return // success
		}
		slog.Error("GDPR: delete phase1 table failed permanently",
			"table", name, "error", lastErr)
		phase1Errors = append(phase1Errors, fmt.Sprintf("%s: %s", name, lastErr))
	}

	actIDs := db.getUserActivityIDs(ctx, userID)
	if len(actIDs) > 0 {
		retryDelete("activity_streams",
			`DELETE FROM activity_streams WHERE activity_id = ANY($1)`, actIDs)
	}

	segIDs := db.getUserSegmentIDs(ctx, userID)
	if len(segIDs) > 0 {
		var hasCourseEligibilityProjection bool
		if err := conn.QueryRow(ctx,
			`SELECT to_regclass('public.target_course_eligibility_projection') IS NOT NULL`).Scan(&hasCourseEligibilityProjection); err != nil {
			slog.Error("GDPR: detect target_course_eligibility_projection failed", "error", err)
			phase1Errors = append(phase1Errors, fmt.Sprintf("target_course_eligibility_projection: %s", err))
		} else if hasCourseEligibilityProjection {
			retryDelete("target_course_eligibility_projection",
				`DELETE FROM target_course_eligibility_projection WHERE target_id = ANY($1)`, segIDs)
		}
		retryDelete("segment_efforts(by_segment)",
			`DELETE FROM segment_efforts WHERE segment_id = ANY($1)`, segIDs)
		var hasLegacySubtypeHints bool
		if err := conn.QueryRow(ctx,
			`SELECT to_regclass('public.segments_legacy_sub_type_hints') IS NOT NULL`).Scan(&hasLegacySubtypeHints); err != nil {
			slog.Error("GDPR: detect segments_legacy_sub_type_hints failed", "error", err)
			phase1Errors = append(phase1Errors, fmt.Sprintf("segments_legacy_sub_type_hints: %s", err))
		} else if hasLegacySubtypeHints {
			retryDelete("segments_legacy_sub_type_hints",
				`DELETE FROM segments_legacy_sub_type_hints WHERE segment_id = ANY($1)`, segIDs)
		}
	}
	if len(actIDs) > 0 {
		retryDelete("segment_efforts(by_activity)",
			`DELETE FROM segment_efforts WHERE activity_id = ANY($1)`, actIDs)
	}

	for _, table := range HealthHypertables {
		retryDelete(table,
			fmt.Sprintf(`DELETE FROM %s WHERE user_id = $1`, pgx.Identifier{table}.Sanitize()), userID)
	}
	for _, table := range HealthRegularTables {
		retryDelete(table,
			fmt.Sprintf(`DELETE FROM %s WHERE user_id = $1`, pgx.Identifier{table}.Sanitize()), userID)
	}

	if len(phase1Errors) > 0 {
		joined := strings.Join(phase1Errors, "; ")
		msg := fmt.Sprintf("phase1 failed: %d table(s) errored: %s", len(phase1Errors), joined)
		recordPurgeFailure("phase1_hypertables", msg)
		return fmt.Errorf("GDPR: %s", msg)
	}

	// ---- Phase 1.5: External storage (best-effort, outside TX) ----
	// ShadowFS.DeleteAllForUser queries user_files rows, which CASCADE-delete
	// with the user row. Run cleanup while those rows still exist.
	if storageCleanup != nil {
		if err := storageCleanup(ctx, userID); err != nil {
			slog.Warn("GDPR: file store cleanup failed", "user_id", userID, "error", err)
		} else {
			slog.Info("GDPR: file store cleanup complete", "user_id", userID)
		}
	}

	// ---- Phase 2: Transaction for everything else (on the locked connection) ----

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		recordPurgeFailure("phase2_begin_tx", err.Error())
		return fmt.Errorf("GDPR begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	phase2Tx = tx

	// DELETE FROM users cascades to activities and from there, per chunk, to
	// activity_streams (and to health_monitoring_samples). Those cascade
	// statements run once per activity and may move to a generic plan after
	// five runs, which would decompress nearly every compressed chunk (see
	// forceCustomPlanTx).
	if err := configureAccountPurgeTx(ctx, tx); err != nil {
		recordPurgeFailure("phase2_tx_settings", err.Error())
		return fmt.Errorf("GDPR: %w", err)
	}

	// Safety net — verify user is still marked for deletion.
	var deletedAt *time.Time
	if err := tx.QueryRow(ctx,
		`SELECT deleted_at FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&deletedAt); err != nil {
		recordPurgeFailure("phase2_user_lookup", err.Error())
		return fmt.Errorf("GDPR: user %s not found: %w", userID, err)
	}
	if deletedAt == nil {
		// Skipped is NOT a failure — the user revoked their deletion. The
		// user still exists at this point, so we can keep the FK on user_id
		// intact for the audit event.
		rollbackPhase2Tx()
		if _, err := conn.Exec(ctx,
			`UPDATE background_jobs SET status = 'completed', error = 'skipped: user not marked for deletion', finished_at = NOW()
			 WHERE id = $1`, purgeJobID); err != nil {
			slog.Warn("GDPR: mark skipped purge failed", "user_id", userID, "error", err)
		}
		if err := db.LogAuthEventStrict(ctx, userID, "gdpr_purge_skipped", "", "system", map[string]string{
			"user_id": userID,
			"reason":  "user no longer marked for deletion",
		}); err != nil {
			slog.Error("GDPR_AUDIT_LOST: gdpr_purge_skipped event could not be written",
				"user_id", userID, "error", err)
		}
		return ErrPurgeSkipped
	}

	// Tables without CASCADE on users that still need explicit deletion.
	// (best_efforts, best_effort_exclusions, activity_edits removed — they
	// have transitive CASCADE chains via users/activities.)

	// user_daily_features: no FK constraint at all (TEXT user_id).
	if _, err := tx.Exec(ctx, `DELETE FROM user_daily_features WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete user_daily_features failed", "error", err)
	}

	// llm_user_config: no FK constraint at all.
	if _, err := tx.Exec(ctx, `DELETE FROM llm_user_config WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete llm_user_config failed", "error", err)
	}

	// segment_efforts: user_id REFERENCES users(id) — NO ACTION (no CASCADE).
	// Covers efforts by this user on OTHER users' segments (own-segment efforts
	// already deleted in Phase 1, but the user_id FK still blocks user deletion).
	if _, err := tx.Exec(ctx, `DELETE FROM segment_efforts WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete segment_efforts by user_id failed", "error", err)
	}

	userPublicationWhere := `
		actor_user_id = $1
		OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		OR route_snapshot_id IN (
			SELECT id FROM planned_route_snapshots
			WHERE user_id = $1 OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		)
		OR course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
	`
	userAccessScopeWhere := `owner_user_id = $1 OR created_by = $1`

	for _, stmt := range []struct {
		name string
		sql  string
	}{
		{
			name: "target_places",
			sql: `
				WITH affected AS (
					UPDATE target_places
					SET visibility = 'private', access_scope_id = NULL
					WHERE access_scope_id IN (
						SELECT id FROM object_access_scopes
						WHERE owner_user_id = $1 OR created_by = $1
					)
					RETURNING id
				)
				UPDATE target_object_search_projection p
				SET visibility = 'private', access_scope_id = NULL
				FROM affected
				WHERE p.object_kind = 'place' AND p.object_id = affected.id
			`,
		},
		{
			name: "target_regions",
			sql: `
				WITH affected AS (
					UPDATE target_regions
					SET visibility = 'private', access_scope_id = NULL
					WHERE access_scope_id IN (
						SELECT id FROM object_access_scopes
						WHERE owner_user_id = $1 OR created_by = $1
					)
					RETURNING id
				)
				UPDATE target_object_search_projection p
				SET visibility = 'private', access_scope_id = NULL
				FROM affected
				WHERE p.object_kind = 'region' AND p.object_id = affected.id
			`,
		},
		{
			name: "target_collections",
			sql: `
				WITH affected AS (
					UPDATE target_collections
					SET visibility = 'private', access_scope_id = NULL
					WHERE access_scope_id IN (
						SELECT id FROM object_access_scopes
						WHERE owner_user_id = $1 OR created_by = $1
					)
					RETURNING id
				)
				UPDATE target_collection_summary_projection p
				SET visibility = 'private', access_scope_id = NULL
				FROM affected
				WHERE p.collection_id = affected.id
			`,
		},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, userID); err != nil {
			recordPurgeFailure("phase2_target_access_scopes", err.Error())
			return fmt.Errorf("GDPR: clear %s access scopes: %w", stmt.name, err)
		}
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_collection_members
		WHERE added_by = $1
		   OR collection_id IN (
			   SELECT id FROM target_collections
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   )
		   OR (member_kind = 'place' AND member_id IN (
			   SELECT id FROM target_places
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   ))
		   OR (member_kind = 'region' AND member_id IN (
			   SELECT id FROM target_regions
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   ))
		   OR (member_kind = 'collection' AND member_id IN (
			   SELECT id FROM target_collections
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   ))
		   OR (member_kind = 'course' AND member_id IN (
			   SELECT id FROM segments WHERE created_by = $1
		   ))
		   OR (member_kind = 'route_publication' AND member_id IN (
			   SELECT id FROM route_course_publications WHERE %s
		   ))
	`, userPublicationWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_collection_members", err.Error())
		return fmt.Errorf("GDPR: delete target collection members: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_collection_member_reverse_index
		WHERE collection_member_id NOT IN (
			SELECT id FROM target_collection_members WHERE removed_at IS NULL
		)
	`); err != nil {
		recordPurgeFailure("phase2_target_collection_reverse_index", err.Error())
		return fmt.Errorf("GDPR: delete target collection reverse index: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_actor_target_projection
		WHERE actor_user_id = $1
		   OR scope_id IN (
			   SELECT id FROM governance_scopes
			   WHERE owner_scope = 'user' AND owner_user_id = $1
		   )
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_projection", err.Error())
		return fmt.Errorf("GDPR: delete governance projection: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_scope_target_bindings
		WHERE created_by = $1
		   OR scope_id IN (
			   SELECT id FROM governance_scopes
			   WHERE owner_scope = 'user' AND owner_user_id = $1
		   )
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_bindings", err.Error())
		return fmt.Errorf("GDPR: delete governance bindings: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_actor_roles
		WHERE actor_user_id = $1
		   OR created_by = $1
		   OR scope_id IN (
			   SELECT id FROM governance_scopes
			   WHERE owner_scope = 'user' AND owner_user_id = $1
		   )
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_roles", err.Error())
		return fmt.Errorf("GDPR: delete governance roles: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_scopes
		WHERE owner_scope = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_scopes", err.Error())
		return fmt.Errorf("GDPR: delete governance scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE governance_scopes SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_governance_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize governance scope creators: %w", err)
	}
	userOverlaySubjectWhere := `
		(overlay_subject_kind = 'course' AND subject_id IN (SELECT id FROM segments WHERE created_by = $1))
		OR (overlay_subject_kind = 'route_publication' AND subject_id IN (
			SELECT id FROM route_course_publications
			WHERE actor_user_id = $1
			   OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
			   OR route_snapshot_id IN (
					SELECT id FROM planned_route_snapshots
					WHERE user_id = $1 OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
			   )
			   OR course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
		))
		OR (overlay_subject_kind = 'place' AND subject_id IN (
			SELECT id FROM target_places WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
		OR (overlay_subject_kind = 'region' AND subject_id IN (
			SELECT id FROM target_regions WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
		OR (overlay_subject_kind = 'collection' AND subject_id IN (
			SELECT id FROM target_collections WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
	`
	type overlaySummarySubject struct {
		kind      string
		id        string
		versionID *string
	}
	affectedOverlaySubjects := map[string]overlaySummarySubject{}
	affectedRows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT overlay_subject_kind, subject_id, target_version_id
		FROM target_activity_observations
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
		UNION
		SELECT overlay_subject_kind, subject_id, target_version_id
		FROM target_reports
		WHERE author_user_id = $1
		   OR source_activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
		UNION
		SELECT overlay_subject_kind, subject_id, target_version_id
		FROM target_user_content
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere, userOverlaySubjectWhere, userOverlaySubjectWhere), userID)
	if err != nil {
		recordPurgeFailure("phase2_target_overlay_summary_subjects", err.Error())
		return fmt.Errorf("GDPR: collect target overlay summary subjects: %w", err)
	}
	for affectedRows.Next() {
		var subject overlaySummarySubject
		if err := affectedRows.Scan(&subject.kind, &subject.id, &subject.versionID); err != nil {
			affectedRows.Close()
			recordPurgeFailure("phase2_target_overlay_summary_subjects", err.Error())
			return fmt.Errorf("GDPR: scan target overlay summary subjects: %w", err)
		}
		key := subject.kind + "\x00" + subject.id
		if subject.versionID != nil {
			key += "\x00" + *subject.versionID
		}
		affectedOverlaySubjects[key] = subject
	}
	if err := affectedRows.Err(); err != nil {
		affectedRows.Close()
		recordPurgeFailure("phase2_target_overlay_summary_subjects", err.Error())
		return fmt.Errorf("GDPR: scan target overlay summary subjects: %w", err)
	}
	affectedRows.Close()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_activity_observations
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_activity_observations", err.Error())
		return fmt.Errorf("GDPR: delete target activity observations: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_reports
		WHERE author_user_id = $1
		   OR source_activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_reports", err.Error())
		return fmt.Errorf("GDPR: delete target reports: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE target_report_status_events
		SET actor_user_id = NULL
		WHERE actor_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_report_status_events", err.Error())
		return fmt.Errorf("GDPR: anonymize target report status events: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_user_content
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_user_content", err.Error())
		return fmt.Errorf("GDPR: delete target user content: %w", err)
	}
	for _, subject := range affectedOverlaySubjects {
		if err := rebuildTargetOverlaySummaryTx(ctx, tx, subject.kind, subject.id, subject.versionID); err != nil {
			recordPurgeFailure("phase2_target_overlay_summaries", err.Error())
			return fmt.Errorf("GDPR: rebuild target overlay summary: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_overlay_summary_projection
		WHERE %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_overlay_summaries", err.Error())
		return fmt.Errorf("GDPR: delete target overlay summaries: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_change_events SET actor_user_id = NULL WHERE actor_user_id = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_change_events_actor", err.Error())
		return fmt.Errorf("GDPR: anonymize target change events: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		WITH doomed AS (
			SELECT id
			FROM target_revision_snapshots
			WHERE redaction_policy = 'owner_private'
			  AND (
				created_by = $1
				OR (subject_type = 'place' AND subject_id IN (
					SELECT id FROM target_places
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'region' AND subject_id IN (
					SELECT id FROM target_regions
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'collection' AND subject_id IN (
					SELECT id FROM target_collections
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
			  )
		)
		UPDATE target_change_events
		SET before_snapshot_id = NULL
		WHERE before_snapshot_id IN (SELECT id FROM doomed)
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_snapshot_links", err.Error())
		return fmt.Errorf("GDPR: clear target before-snapshot links: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		WITH doomed AS (
			SELECT id
			FROM target_revision_snapshots
			WHERE redaction_policy = 'owner_private'
			  AND (
				created_by = $1
				OR (subject_type = 'place' AND subject_id IN (
					SELECT id FROM target_places
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'region' AND subject_id IN (
					SELECT id FROM target_regions
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'collection' AND subject_id IN (
					SELECT id FROM target_collections
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
			  )
		)
		UPDATE target_change_events
		SET after_snapshot_id = NULL
		WHERE after_snapshot_id IN (SELECT id FROM doomed)
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_snapshot_links", err.Error())
		return fmt.Errorf("GDPR: clear target after-snapshot links: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_revision_snapshots
		WHERE redaction_policy = 'owner_private'
		  AND (
			created_by = $1
			OR (subject_type = 'place' AND subject_id IN (
				SELECT id FROM target_places
				WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
			))
			OR (subject_type = 'region' AND subject_id IN (
				SELECT id FROM target_regions
				WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
			))
			OR (subject_type = 'collection' AND subject_id IN (
				SELECT id FROM target_collections
				WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
			))
		  )
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_revision_snapshots", err.Error())
		return fmt.Errorf("GDPR: delete private target revision snapshots: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_revision_snapshots SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_revision_snapshot_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target revision snapshot creators: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_object_search_projection
		WHERE (object_kind = 'place' AND object_id IN (
			SELECT id FROM target_places
			WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
		   OR (object_kind = 'region' AND object_id IN (
			SELECT id FROM target_regions
			WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_search_projection", err.Error())
		return fmt.Errorf("GDPR: delete target search projections: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_collections
		WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_collections", err.Error())
		return fmt.Errorf("GDPR: delete target collections: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_regions
		WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_regions", err.Error())
		return fmt.Errorf("GDPR: delete target regions: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_places
		WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_places", err.Error())
		return fmt.Errorf("GDPR: delete target places: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_collections SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_collection_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target collection creators: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_regions SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_region_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target region creators: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_places SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_place_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target place creators: %w", err)
	}
	if err := rebuildAllTargetCollectionSummariesTx(ctx, tx); err != nil {
		recordPurgeFailure("phase2_target_collection_summaries", err.Error())
		return fmt.Errorf("GDPR: rebuild target collection summaries: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET visibility = 'private', access_scope_id = NULL
		WHERE access_scope_id IN (
			SELECT id FROM object_access_scopes
			WHERE owner_user_id = $1 OR created_by = $1
		)
	`, userID); err != nil {
		recordPurgeFailure("phase2_segment_access_scopes", err.Error())
		return fmt.Errorf("GDPR: clear segment access scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE route_course_profile_projection
		SET visibility = 'private', access_scope_id = NULL
		WHERE access_scope_id IN (
			SELECT id FROM object_access_scopes
			WHERE owner_user_id = $1 OR created_by = $1
		)
	`, userID); err != nil {
		recordPurgeFailure("phase2_route_course_projection_access_scopes", err.Error())
		return fmt.Errorf("GDPR: clear route course projection access scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE route_course_publications
		SET visibility_snapshot = 'private', access_scope_id_snapshot = NULL
		WHERE access_scope_id_snapshot IN (
			SELECT id FROM object_access_scopes
			WHERE owner_user_id = $1 OR created_by = $1
		)
	`, userID); err != nil {
		recordPurgeFailure("phase2_route_publication_access_scope_snapshots", err.Error())
		return fmt.Errorf("GDPR: clear route publication access scope snapshots: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM route_publication_events
		WHERE (subject_kind = 'planned_route'
		       AND subject_id IN (SELECT id FROM planned_routes WHERE user_id = $1))
		   OR (subject_kind = 'planned_route_snapshot'
		       AND subject_id IN (
			       SELECT id FROM planned_route_snapshots
			       WHERE user_id = $1 OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		       ))
		   OR (subject_kind = 'route_course_publication'
		       AND subject_id IN (SELECT id FROM route_course_publications WHERE %s))
		   OR (subject_kind = 'route_relationship'
		       AND subject_id IN (
			       SELECT id FROM route_relationships
			       WHERE actor_user_id = $1
			          OR source_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
			          OR target_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		       ))
		   OR (subject_kind = 'route_course_relationship'
		       AND subject_id IN (
			       SELECT id FROM route_course_relationships
			       WHERE actor_user_id = $1
			          OR source_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
			          OR target_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
			          OR source_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
			          OR target_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
		       ))
	`, userPublicationWhere, userPublicationWhere, userPublicationWhere), userID); err != nil {
		recordPurgeFailure("phase2_route_publication_events_subjects", err.Error())
		return fmt.Errorf("GDPR: delete route publication events for purged subjects: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM route_course_relationships
		WHERE actor_user_id = $1
		   OR source_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
		   OR target_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
		   OR source_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
		   OR target_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
	`, userPublicationWhere, userPublicationWhere), userID); err != nil {
		recordPurgeFailure("phase2_route_course_relationships", err.Error())
		return fmt.Errorf("GDPR: delete route course relationships: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM route_relationships
		WHERE actor_user_id = $1
		   OR source_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		   OR target_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
	`, userID); err != nil {
		recordPurgeFailure("phase2_route_relationships", err.Error())
		return fmt.Errorf("GDPR: delete route relationships: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM route_course_publications
		WHERE %s
	`, userPublicationWhere), userID); err != nil {
		recordPurgeFailure("phase2_route_course_publications", err.Error())
		return fmt.Errorf("GDPR: delete route course publications: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM planned_route_snapshots
		WHERE user_id = $1 OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
	`, userID); err != nil {
		recordPurgeFailure("phase2_planned_route_snapshots", err.Error())
		return fmt.Errorf("GDPR: delete planned route snapshots: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM object_access_grants WHERE principal_user_id = $1`, userID); err != nil {
		recordPurgeFailure("phase2_object_access_grants_principal", err.Error())
		return fmt.Errorf("GDPR: delete object access grants by principal: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM object_access_scopes
		WHERE %s
	`, userAccessScopeWhere), userID); err != nil {
		recordPurgeFailure("phase2_object_access_scopes", err.Error())
		return fmt.Errorf("GDPR: delete object access scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE route_publication_events SET actor_user_id = NULL WHERE actor_user_id = $1`, userID); err != nil {
		recordPurgeFailure("phase2_route_publication_events_actor", err.Error())
		return fmt.Errorf("GDPR: anonymize route publication event actors: %w", err)
	}

	// segment_versions: created_by REFERENCES users(id) — NO ACTION.
	if _, err := tx.Exec(ctx, `DELETE FROM segment_versions WHERE created_by = $1`, userID); err != nil {
		slog.Warn("GDPR: delete segment_versions failed", "error", err)
	}

	// segments: created_by REFERENCES users(id) — NO ACTION. Hard fail if
	// this DELETE errors out — without it, the final DELETE FROM users will
	// fail with FK violation.
	if _, err := tx.Exec(ctx, `DELETE FROM segments WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_segments", err.Error())
		return fmt.Errorf("GDPR: delete segments: %w", err)
	}

	// Delete route_photos user_files entries BEFORE deleting planned_routes
	// (which cascades to route_photos). Runs inside the TX for atomicity.
	db.deleteRoutePhotoFiles(ctx, tx, userID)

	// route_photos: user_id REFERENCES users(id) — NO ACTION.
	if _, err := tx.Exec(ctx, `DELETE FROM route_photos WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete route_photos failed", "error", err)
	}

	// planned_routes: user_id REFERENCES users(id) — NO ACTION.
	if _, err := tx.Exec(ctx, `DELETE FROM planned_routes WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete planned_routes failed", "error", err)
	}

	// heatmap_trail_matches: user_id REFERENCES users(id) — NO ACTION.
	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_trail_matches WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete heatmap_trail_matches failed", "error", err)
	}

	// terra_incognita_cache: user_id TEXT, no FK constraint.
	if _, err := tx.Exec(ctx, `DELETE FROM terra_incognita_cache WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete terra_incognita_cache failed", "error", err)
	}

	// background_jobs: user_id has no FK, so nothing cascades. Delete every
	// job of this user except gdpr_purge history: queued and running jobs can
	// never run once the account is gone, and finished ones are user data.
	// Earlier gdpr_purge rows are kept only when finished (retention removes
	// them later); a non-terminal one is a crashed attempt. This purge's own
	// row is KEPT and marked 'completed' below (still inside this TX) so the
	// admin UI can show its final state. A failure here aborts the TX, so it
	// is recorded as its own phase instead of surfacing at the next statement.
	if _, err := tx.Exec(ctx, `
		DELETE FROM background_jobs
		WHERE user_id = $1
		  AND id <> $2::uuid
		  AND (job_type <> 'gdpr_purge' OR NOT (status = ANY($3::text[])))`,
		userID, purgeJobID, backgroundJobTerminalStatuses); err != nil {
		recordPurgeFailure("phase2_background_jobs", err.Error())
		return fmt.Errorf("GDPR: delete background_jobs: %w", err)
	}

	// Mark the gdpr_purge tracking row as 'completed' INSIDE the TX so it
	// commits atomically with DELETE FROM users. HARD-FAIL on UPDATE error:
	// without a valid completed-status row, admin UI / monitoring cannot
	// distinguish a real success from a crashed-mid-purge.
	durationMs := time.Since(startedAt).Milliseconds()
	if _, err := tx.Exec(ctx,
		`UPDATE background_jobs SET status = 'completed', finished_at = NOW(),
			metadata = jsonb_build_object(
				'activities', $2::int,
				'segments', $3::int,
				'duration_ms', $4::bigint
			)
		 WHERE id = $1`, purgeJobID, len(actIDs), len(segIDs), durationMs); err != nil {
		recordPurgeFailure("phase2_mark_completed", err.Error())
		return fmt.Errorf("GDPR: mark purge completed: %w", err)
	}

	// Write the gdpr_purge_completed audit event INSIDE the TX (BEFORE the
	// DELETE FROM users) so that:
	//   1. Either the audit event commits atomically with the user deletion,
	//      OR neither commits (rollback) — no half-state.
	//   2. The user_id FK is still valid here, so the audit row is inserted
	//      with the correct top-level user_id. After commit, ON DELETE SET NULL
	//      will null it (FK-link removed), but the row stays in auth_audit_log
	//      with details.user_id preserving the link.
	if _, err := tx.Exec(ctx,
		`INSERT INTO auth_audit_log (user_id, event_type, ip_address, user_agent, details)
		 VALUES ($1::uuid, 'gdpr_purge_completed', NULL, 'system', $2::jsonb)`,
		userID, fmt.Sprintf(`{"user_id":%q,"activities":%d,"segments":%d,"duration_ms":%d}`,
			userID, len(actIDs), len(segIDs), durationMs)); err != nil {
		recordPurgeFailure("phase2_audit_completed", err.Error())
		return fmt.Errorf("GDPR: insert completed audit event: %w", err)
	}

	// agent_audit_log is preserved as a system audit trail, but write-tool args
	// and result details can contain user data. Anonymize only this user's rows
	// before deleting users so we do not rely on a broad post-FK SET NULL update.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		recordPurgeFailure("phase2_agent_audit_rls_context", err.Error())
		return fmt.Errorf("GDPR: set agent audit RLS context: %w", err)
	}
	var agentAuditRows int64
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM agent_audit_log WHERE user_id = $1`, userID).Scan(&agentAuditRows); err != nil {
		recordPurgeFailure("phase2_agent_audit_count", err.Error())
		return fmt.Errorf("GDPR: count agent audit log rows: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE agent_audit_log
		 SET user_id = NULL,
		     args = '{}'::jsonb,
		     result_detail = NULL
		 WHERE user_id = $1`, userID)
	if err != nil {
		recordPurgeFailure("phase2_agent_audit_anonymize", err.Error())
		return fmt.Errorf("GDPR: anonymize agent audit log: %w", err)
	}
	if tag.RowsAffected() != agentAuditRows {
		err := fmt.Errorf("expected to anonymize %d agent audit rows, updated %d", agentAuditRows, tag.RowsAffected())
		recordPurgeFailure("phase2_agent_audit_anonymize_count", err.Error())
		return fmt.Errorf("GDPR: anonymize agent audit log: %w", err)
	}

	// DELETE user — CASCADE handles all remaining dependent tables. The
	// auth_audit_log row inserted above is preserved via ON DELETE SET NULL.
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID); err != nil {
		recordPurgeFailure("phase2_delete_user", err.Error())
		return fmt.Errorf("GDPR: delete user: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		recordPurgeFailure("phase2_commit", err.Error())
		return fmt.Errorf("GDPR: commit: %w", err)
	}

	slog.Info("GDPR purge complete", "user_id", userID,
		"activities", len(actIDs), "segments", len(segIDs), "duration_ms", durationMs)
	return nil
}

func rebuildAllTargetCollectionSummariesTx(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id FROM target_collections WHERE archived_at IS NULL`)
	if err != nil {
		return fmt.Errorf("query target collections for summary rebuild: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("scan target collection summary rebuild id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate target collection summary rebuild ids: %w", err)
	}
	for _, id := range ids {
		if err := rebuildTargetCollectionSummaryTx(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) getUserActivityIDs(ctx context.Context, userID string) []string {
	rows, err := db.Pool.Query(ctx,
		`SELECT id FROM activities WHERE user_id = $1`, userID)
	if err != nil {
		slog.Warn("GDPR: query activity IDs failed", "user_id", userID, "error", err)
		return nil
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func (db *DB) getUserSegmentIDs(ctx context.Context, userID string) []string {
	rows, err := db.Pool.Query(ctx,
		`SELECT id FROM segments WHERE created_by = $1`, userID)
	if err != nil {
		slog.Warn("GDPR: query segment IDs failed", "user_id", userID, "error", err)
		return nil
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// deleteRoutePhotoFiles collects file IDs from route_photos for the user and
// deletes the corresponding user_files entries. This MUST be called
// BEFORE planned_routes are deleted (which would CASCADE-delete route_photos).
// M46: Runs inside the GDPR transaction for atomicity.
// L38: Queries route_photos first, then deletes user_files (correct ordering).
func (db *DB) deleteRoutePhotoFiles(ctx context.Context, tx pgx.Tx, userID string) {
	rows, err := tx.Query(ctx,
		`SELECT COALESCE(rp.file_id::text, '')
		 FROM route_photos rp
		 JOIN planned_routes pr ON rp.route_id = pr.id
		 WHERE pr.user_id = $1 AND rp.file_id IS NOT NULL`, userID)
	if err != nil {
		slog.Warn("GDPR: query route_photos file IDs failed", "user_id", userID, "error", err)
		return
	}
	defer rows.Close()

	var fileIDs []string
	for rows.Next() {
		var fileID string
		if err := rows.Scan(&fileID); err != nil {
			continue
		}
		if fileID != "" {
			fileIDs = append(fileIDs, fileID)
		}
	}
	if len(fileIDs) > 0 {
		slog.Info("GDPR: route_photos file IDs collected for deletion",
			"user_id", userID, "count", len(fileIDs))
		for _, fid := range fileIDs {
			if _, err := tx.Exec(ctx,
				`DELETE FROM user_files WHERE user_id = $1 AND id = $2`,
				userID, fid); err != nil {
				slog.Warn("GDPR: delete route_photo user_file failed",
					"user_id", userID, "file_id", fid, "error", err)
			}
		}
	}
}
