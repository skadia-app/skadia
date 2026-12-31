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
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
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

// PurgeStorageError carries only counts and safe descriptions of the
// operation and location. Provider errors can contain keys or credentials.
type PurgeStorageError struct {
	Location, Kind string
	Count          int
}

func (e PurgeStorageError) Error() string {
	return fmt.Sprintf("%s: %d %s", e.Location, e.Count, e.Kind)
}

// PurgeFailures keeps the summary bounded by the number of causes, even
// when the same storage problem affects many accounts.
type PurgeFailures []PurgeStorageError

func (f *PurgeFailures) Add(e PurgeStorageError) {
	for i, prev := range *f {
		if prev.Location == e.Location && prev.Kind == e.Kind {
			(*f)[i].Count += e.Count
			return
		}
	}
	*f = append(*f, e)
}

func (f PurgeFailures) Error() string {
	parts := make([]string, len(f))
	for i, e := range f {
		parts[i] = e.Error()
	}
	return strings.Join(parts, ", ")
}

func (f *PurgeFailures) Collect(err error) bool {
	if group, ok := errors.AsType[PurgeFailures](err); ok {
		for _, e := range group {
			f.Add(e)
		}
		return true
	}
	if e, ok := errors.AsType[PurgeStorageError](err); ok {
		f.Add(e)
		return true
	}
	return false
}

func purgeStorageFailure(err error) error {
	var failures PurgeFailures
	if failures.Collect(err) {
		if len(failures) == 1 {
			return failures[0]
		}
		return failures
	}

	return PurgeStorageError{"library", "cleanup failure", 1}
}

func (db *DB) purgeCandidates(ctx context.Context) ([]string, error) {
	// Give the longest-waiting account the first turn. A retry waits from
	// its last audited start, even if short job retention has already
	// removed the tracking row. The original claim covers missing events.
	var userIDs []string
	err := scanWork(dbaccount.System(ctx, dbaccount.Removal), db.Pool,
		`SELECT id FROM users WHERE deleted_at IS NOT NULL
		  AND (purge_started_at IS NOT NULL OR deleted_at < NOW() - `+purgeGracePeriodSQL+`)
		  ORDER BY CASE WHEN purge_started_at IS NULL THEN deleted_at + `+purgeGracePeriodSQL+`
		                ELSE GREATEST(purge_started_at, (
		                    SELECT MAX(a.created_at) FROM auth_audit_log a
		                    WHERE a.user_id = users.id AND a.event_type = 'gdpr_purge_started'
		                )) END,
		           deleted_at, id`, func(row pgx.CollectableRow) error {
			id, err := pgx.RowTo[string](row)
			if err == nil {
				userIDs = append(userIDs, id)
			}
			return err
		})
	return userIDs, err
}

// PurgeDeletedUsers purges accounts after the 30-day grace period and resumes
// already-claimed purges, including explicit attempts started before expiry.
// Intended to be called by a daily cleanup job. A canceled ctx ends the run with
// its error: the account in progress keeps its claim, the others are untouched.
// storageCleanup is an optional callback that deletes all stored files for a user;
// pass nil to skip external storage cleanup.
func (db *DB) PurgeDeletedUsers(ctx context.Context, storageCleanup func(ctx context.Context, userID string) error) error {
	userIDs, err := db.purgeCandidates(ctx)
	if err != nil {
		slog.Error("query expired deleted users", "reason", importdiag.LogReason(err))
		reason := "account selection failure"
		if errors.Is(err, errUserPageRead) {
			reason = "account selection read failure"
		}
		return fmt.Errorf("%w. See the log for details", PurgeStorageError{"database", reason, 1})
	}

	var failures PurgeFailures
	var failedAccounts int
	_, err = db.RunUserWork(ctx, userIDs, func(ctx context.Context, uid string) (bool, error) {
		if err := db.deleteUserData(ctx, uid, storageCleanup, true); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				// The run was canceled, which says nothing about this account.
				// A later run rechecks any remaining claim.
				slog.Info("GDPR purge stopped", "user_id", uid, "reason", importdiag.LogReason(ctxErr))
				return false, ctxErr
			}
			if errors.Is(err, ErrPurgeSkipped) {
				slog.Info("GDPR purge skipped (user no longer eligible, or account storage is busy)", "user_id", uid)
				return false, nil
			} else {
				failedAccounts++
				if !failures.Collect(err) {
					failures.Add(PurgeStorageError{"database", "account purge failure", 1})
					slog.Error("GDPR purge failed", "user_id", uid, "reason", importdiag.LogReason(err))
				}
			}
		}
		return true, nil
	})
	if ctx.Err() != nil {
		return fmt.Errorf("purge of deleted users stopped: %w", ctx.Err())
	}
	if err != nil {
		slog.Error("bind scheduled purge", "reason", importdiag.LogReason(err))
		return fmt.Errorf("%w. See the log for details", PurgeStorageError{"database", "account selection failure", 1})
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d account purges failed: %s. See the log for details", failedAccounts, failures.Error())
	}
	return nil
}

// ErrPurgeSkipped is returned when a purge is requested but the user is no
// longer eligible for deletion (or another worker holds the per-user advisory
// lock). Callers (notably PurgeDeletedUsers) should treat this as a non-error
// and continue with the next user.
var ErrPurgeSkipped = errors.New("GDPR: purge skipped: user not marked for deletion or already in progress")

// DeleteUserData performs a multi-phase GDPR data deletion for a single user.
//
// Audit-Trail (Option H — Audit-First architecture):
//
//	A persistent audit trail is written to auth_audit_log via
//	LogAuthEventStrict; the completed event is part of the phase 2 transaction.
//	auth_audit_log.user_id is ON DELETE SET NULL by design, so the audit
//	entries survive the user-row deletion. The events are:
//	  - gdpr_purge_started   — once the purge holds its lock, before any data work
//	  - gdpr_purge_skipped   — when the user is no longer eligible
//	  - gdpr_purge_failed    — on a hard failure after the started event (with phase + error details)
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
//	Phase 1.5 (outside TX):
//	  External storage cleanup must finish before the account can be removed.
//
//	Phase 2 (TX):
//	  Transactional delete of everything else. The final DELETE FROM users
//	  cascades to ~45 dependent tables via ON DELETE CASCADE.
//
// storageCleanup is an optional callback that deletes all stored files for
// a user; pass nil to skip external storage cleanup. Once the purge is claimed,
// the account cannot be restored, even if a later phase fails; retry the purge.
func (db *DB) DeleteUserData(ctx context.Context, userID string, storageCleanup func(ctx context.Context, userID string) error) error {
	return db.deleteUserData(ctx, userID, storageCleanup, false)
}

// onlyExpired keeps scheduled purges inside the grace-period policy even if
// the candidate list became stale. Explicit single-user purges retain their
// existing behavior of accepting any account marked for deletion.
func (db *DB) deleteUserData(ctx context.Context, userID string, storageCleanup func(ctx context.Context, userID string) error, onlyExpired bool) error {
	ctx = dbaccount.As(ctx, userID)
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
	// the entire purge and released before the connection goes back. It is a
	// session-level lock rather than a transaction-level one because Phase 1
	// runs OUTSIDE any TX, so the lock has to outlive multiple statements.
	key, err := userPurgeLockKey(ctx, db.Pool, userID)
	if err != nil {
		return fmt.Errorf("GDPR: %w", err)
	}
	lock, err := dbutil.TrySessionLock(ctx, db.Pool, key, userPurgeLockName(userID))
	if err != nil {
		return fmt.Errorf("GDPR: acquire advisory lock: %w", err)
	}
	if lock == nil {
		slog.Warn("GDPR: account storage is busy, skipping", "user_id", userID)
		return ErrPurgeSkipped
	}
	defer lock.Unlock()
	conn := lock.Conn()

	purgeJobID, err := db.startUserPurge(ctx, conn, userID)
	if err != nil {
		return err
	}

	// The phase-2 transaction holds the lock on the tracking row, so it has to
	// end before the failure can be recorded.
	var phase2Tx pgx.Tx
	rollbackPhase2Tx := func(ctx context.Context) {
		if phase2Tx != nil {
			_ = phase2Tx.Rollback(ctx)
			phase2Tx = nil
		}
	}
	recordPurgeFailure := func(phase, errMsg string) {
		recordCtx, cancel := purgeRecordContext(ctx)
		defer cancel()
		rollbackPhase2Tx(recordCtx)
		if phase != "storage" && phase != "file_registry" {
			errMsg = PurgeStorageError{Location: "database", Kind: phase + " failure", Count: 1}.Error()
		}
		slog.Error("GDPR purge incomplete", "user_id", userID, "reason", errMsg)
		db.recordUserPurgeFailure(recordCtx, userID, purgeJobID, phase, errMsg)
	}

	// Claim eligibility before any non-transactional deletion or file cleanup.
	// The durable claim and database guard also prevent a later restore after
	// a partial failure; another purge attempt can safely resume instead.
	if err := claimUserPurge(ctx, conn, userID, onlyExpired); err != nil {
		if errors.Is(err, ErrPurgeSkipped) {
			db.skipUserPurge(ctx, userID, purgeJobID)
			return ErrPurgeSkipped
		}
		recordPurgeFailure("claim", err.Error())
		return fmt.Errorf("GDPR: %w", err)
	}

	actIDs, segIDs, phase1Errors := db.deleteUserDataPhase1(ctx, conn, userID)

	if len(phase1Errors) > 0 {
		joined := strings.Join(phase1Errors, "; ")
		msg := fmt.Sprintf("phase1 failed: %d table(s) errored: %s", len(phase1Errors), joined)
		recordPurgeFailure("phase1_hypertables", msg)
		return fmt.Errorf("GDPR: %s", msg)
	}

	// Run external cleanup while the file registry still exists. Keep the
	// durable claim and the remaining registrations together for a retry.
	if storageCleanup != nil {
		if err := storageCleanup(ctx, userID); err != nil {
			failure := purgeStorageFailure(err)

			recordPurgeFailure("storage", failure.Error())
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return failure
		}
	}

	// ---- Phase 2: Transaction for everything else (on the locked connection) ----

	// Activities cannot be deleted under a stricter level, which the database
	// may have as its default.
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		recordPurgeFailure("phase2_begin_tx", err.Error())
		return fmt.Errorf("GDPR begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	phase2Tx = tx

	// DELETE FROM users cascades, per chunk, to health_monitoring_samples. That
	// statement stays prepared on the connection and may move to a generic plan
	// after five purges, which would decompress nearly every compressed chunk
	// (see forceCustomPlanTx).
	if err := configureAccountPurgeTx(ctx, tx); err != nil {
		recordPurgeFailure("phase2_tx_settings", err.Error())
		return fmt.Errorf("GDPR: %w", err)
	}

	// The purge ends roles and bindings of the account and derives the rights
	// that rest on them. Like every such change it takes the lock for that
	// first: a change that grants the account a role holds the lock and needs
	// the row of the account after it.
	if err := lockGovernanceDerivationTx(ctx, tx); err != nil {
		recordPurgeFailure("phase2_governance_lock", err.Error())
		return fmt.Errorf("GDPR: %w", err)
	}

	// Whoever stores segment times or a track holds the activity first and needs
	// the user and the times after it.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM activities WHERE user_id = $1 ORDER BY id FOR UPDATE`, userID); err != nil {
		recordPurgeFailure("phase2_lock_activities", err.Error())
		return fmt.Errorf("GDPR: lock activities: %w", err)
	}

	// Safety net — verify user is still marked for deletion.
	var deletedAt *time.Time
	if err := tx.QueryRow(ctx,
		`SELECT deleted_at FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&deletedAt); err != nil {
		recordPurgeFailure("phase2_user_lookup", err.Error())
		return fmt.Errorf("GDPR: user %s not found: %w", userID, err)
	}
	if deletedAt == nil {
		rollbackPhase2Tx(ctx)
		db.skipUserPurge(ctx, userID, purgeJobID)
		return ErrPurgeSkipped
	}

	if err := deleteUserDependentsTx(ctx, tx, userID, recordPurgeFailure); err != nil {
		return err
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

	if err := purgeSharedTx(ctx, tx, recordPurgeFailure, func(ctx context.Context, record func(string, string)) error {
		return anonymizeUserAgentAuditTx(ctx, tx, userID, record)
	}); err != nil {
		return err
	}

	// DELETE user — CASCADE handles all remaining dependent tables. The
	// auth_audit_log row inserted above is preserved via ON DELETE SET NULL.
	if dbaccount.Bound(tx) {
		_, err = tx.Exec(ctx, `SELECT public.skadia_finish_account_deletion()`)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM users WHERE id=$1`, userID)
	}
	if err != nil {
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

// deleteUserDependentsTx runs with the account row locked. Check the registry
// before deleting any rows that do not cascade from the account.
func deleteUserDependentsTx(ctx context.Context, tx pgx.Tx, userID string, recordPurgeFailure func(phase, errMsg string)) error {
	// The user lock excludes new foreign key references. Read the registry
	// in a separate statement so inserts committed while waiting are visible.
	var remaining int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM user_files WHERE user_id = $1`, userID).Scan(&remaining); err != nil {
		slog.Error("check remaining files", "user_id", userID, "reason", importdiag.LogReason(err))
		failure := PurgeStorageError{"file registry", "read failure", 1}
		recordPurgeFailure("file_registry", failure.Error())
		return failure
	}
	if remaining != 0 {
		failure := PurgeStorageError{"file registry", "files remaining", remaining}
		recordPurgeFailure("file_registry", failure.Error())
		return failure
	}

	// Tables without CASCADE on users that still need explicit deletion.
	// (best_efforts, best_effort_exclusions, activity_edits removed — they
	// have transitive CASCADE chains via users/activities.)

	// user_daily_features: no FK constraint at all (TEXT user_id).
	if _, err := tx.Exec(ctx, `DELETE FROM user_daily_features WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete user_daily_features failed", "user_id", userID, "reason", importdiag.LogReason(err))
	}

	// Neither counting queue has a foreign key.
	if _, err := tx.Exec(ctx, `
		WITH removed AS (DELETE FROM counting_companion_changes WHERE user_id = $1)
		DELETE FROM counting_changes WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete counting changes failed", "user_id", userID, "reason", importdiag.LogReason(err))
	}

	// llm_user_config: no FK constraint at all.
	if _, err := tx.Exec(ctx, `DELETE FROM llm_user_config WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete llm_user_config failed", "user_id", userID, "reason", importdiag.LogReason(err))
	}

	// segment_efforts: user_id REFERENCES users(id) — NO ACTION (no CASCADE).
	// Covers efforts by this user on OTHER users' segments (own-segment efforts
	// already deleted in Phase 1, but the user_id FK still blocks user deletion).
	if _, err := tx.Exec(ctx, `DELETE FROM segment_efforts WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete segment_efforts by user_id failed", "user_id", userID, "reason", importdiag.LogReason(err))
	}

	if err := purgeSharedTx(ctx, tx, recordPurgeFailure, func(ctx context.Context, recordPurgeFailure func(string, string)) error {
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

		changedCollections, err := deleteUserTargetAccessTx(ctx, tx, userID, userPublicationWhere, recordPurgeFailure)
		if err != nil {
			return err
		}

		if err := deleteUserTargetOverlaysTx(ctx, tx, userID, recordPurgeFailure); err != nil {
			return err
		}

		if err := deleteUserTargetObjectsTx(ctx, tx, userID, changedCollections, recordPurgeFailure); err != nil {
			return err
		}

		if err := deleteUserRoutePublicationsTx(ctx, tx, userID, userPublicationWhere, userAccessScopeWhere, recordPurgeFailure); err != nil {
			return err
		}

		if err := transferSharedVersionsTx(ctx, tx, userID, recordPurgeFailure); err != nil {
			return err
		}

		return nil
	}); err != nil {
		return err
	}
	if err := deleteUserRouteDependentsTx(ctx, tx, userID, recordPurgeFailure); err != nil {
		return err
	}
	if err := deleteTrailMatchesTx(ctx, tx, userID); err != nil {
		recordPurgeFailure("phase2_heatmap_trail_matches", err.Error())
		return fmt.Errorf("GDPR: delete heatmap_trail_matches: %w", err)
	}

	// terra_incognita_cache: user_id TEXT, no FK constraint.
	if _, err := tx.Exec(ctx, `DELETE FROM terra_incognita_cache WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete terra_incognita_cache failed", "user_id", userID, "reason", importdiag.LogReason(err))
	}

	return nil
}

// deleteTrailMatchesTx deletes the account's rows of heatmap_trail_matches,
// whose user_id references users(id) without a delete rule. Nothing fills or
// reads the table, and a later version drops it. The savepoint lets this
// version go on without the table: a statement that names a missing table
// would abort the transaction otherwise. Any other failure is returned and
// ends the purge.
func deleteTrailMatchesTx(ctx context.Context, tx pgx.Tx, userID string) error {
	stepErr, txErr := RunOptionalStep(ctx, tx, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, `DELETE FROM heatmap_trail_matches WHERE user_id = $1`, userID)
		return err
	})
	if txErr != nil {
		return txErr
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](stepErr); ok && pgErr.Code == "42P01" { // undefined_table
		return nil
	}
	return stepErr
}

// purgeTargetIDs reads the IDs whose dependent rows phase 1 deletes. The purge
// must not go on without them: the final delete of the user would remove these
// rows without the work phase 1 does for them.
func (db *DB) purgeTargetIDs(ctx context.Context, what, query, userID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return ids, nil
}

// Finish the savepoint before reporting a failure. The reporter rolls
// back the enclosing transaction and writes the result on a fresh connection.
func purgeSharedTx(ctx context.Context, tx pgx.Tx, record func(string, string), fn func(context.Context, func(string, string)) error) error {
	phase, detail := "phase2_shared", ""
	err := dbaccount.InSystem(ctx, tx, dbaccount.Removal, func(ctx context.Context) error {
		return fn(ctx, func(name, msg string) { phase, detail = name, msg })
	})
	if err != nil {
		if detail == "" {
			detail = err.Error()
		}
		record(phase, detail)
	}
	return err
}
