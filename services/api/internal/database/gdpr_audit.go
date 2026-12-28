package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// startUserPurge writes the mandatory audit event and tracking row while the
// caller holds the per-user advisory lock, before any user data is deleted.
func (db *DB) startUserPurge(ctx context.Context, conn *pgxpool.Conn, userID string) (string, error) {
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
		return "", fmt.Errorf("GDPR: audit gdpr_purge_started: %w", err)
	}

	// ---- Insert tracking row (advisory-lock-protected, no race possible) ----
	//
	// The lock guarantees no concurrent INSERT, so we can safely DELETE any
	// leftover 'running' row from a crashed previous attempt and insert our
	// own. We choose the id here so all subsequent UPDATEs target THIS purge
	// attempt and never accidentally hit a stale row.
	if _, err := conn.Exec(ctx, `DELETE FROM background_jobs
		WHERE job_type = 'gdpr_purge' AND user_id = $1 AND status = 'running'`, userID); err != nil {
		// A real database failure also fails the INSERT below, which records
		// gdpr_purge_failed; a leftover row alone does not block the purge.
		slog.Warn("GDPR: clear stale purge rows failed", "user_id", userID, "error", err)
	}
	purgeJobID := uuid.NewString()
	if _, err := conn.Exec(ctx, `INSERT INTO background_jobs (id, job_type, user_id, status)
		VALUES ($1, 'gdpr_purge', $2, 'running')`, purgeJobID, userID); err != nil {
		// Tracking row failed — purge cannot proceed safely. A canceled insert
		// may have stored the row all the same.
		recordCtx, cancel := purgeRecordContext(ctx)
		defer cancel()
		db.recordUserPurgeFailure(recordCtx, userID, purgeJobID, "init", err.Error())
		return "", fmt.Errorf("GDPR: insert tracking job: %w", err)
	}

	return purgeJobID, nil
}

// anonymizeUserAgentAuditTx keeps the audit update in the user deletion
// transaction and verifies its affected-row count before the user is removed.
func anonymizeUserAgentAuditTx(ctx context.Context, tx pgx.Tx, userID string, recordPurgeFailure func(phase, errMsg string)) error {
	// agent_audit_log is preserved as a system audit trail, but write-tool args
	// and result details can contain user data. Anonymize only this user's rows
	// before deleting users so we do not rely on a broad post-FK SET NULL update.
	if !dbaccount.Bound(tx) {
		if err := dbaccount.SetAccount(ctx, tx, userID); err != nil {
			recordPurgeFailure("phase2_agent_audit_rls_context", err.Error())
			return fmt.Errorf("GDPR: set agent audit RLS context: %w", err)
		}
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

	return nil
}

// purgeRecordTimeout bounds the writes that give a purge attempt its final
// state. They wait for the server to end the transaction of a canceled purge.
const purgeRecordTimeout = 15 * time.Second

// purgeRecordContext is the context for these writes. It outlives a canceled
// ctx: without it a stopped purge would stay 'running' and leave no trace in
// the audit log.
func purgeRecordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), purgeRecordTimeout)
}

// recordUserPurgeFailure marks the background_jobs row of the attempt as failed
// and writes a persistent gdpr_purge_failed event with phase and error to
// auth_audit_log. A failed purge must be visible to admins although its
// transaction was rolled back, so both writes run outside of it. They go
// through the pool, because canceling a statement closes the connection that
// holds the purge lock; ctx comes from purgeRecordContext, and the caller has
// ended the transaction of the purge.
//
// Only a running row changes. If the answer to the final COMMIT was lost, the
// purge may have completed; its row says so, and no failure is recorded.
//
// The event has no user_id and names the account under details.user_id: the
// user row may be gone, which would violate the foreign key. If the event cannot
// be written, the GDPR_AUDIT_LOST tag lets a log alert fire; the caller is in a
// failure state already and cannot recover.
func (db *DB) recordUserPurgeFailure(ctx context.Context, userID, purgeJobID, phase, errMsg string) {
	var completed bool
	tag, err := db.Pool.Exec(ctx, `UPDATE background_jobs SET status = 'failed', error = $2, finished_at = NOW()
		WHERE id = $1 AND status = 'running'`, purgeJobID, publicerr.Text(errors.New(errMsg)))
	if err == nil && tag.RowsAffected() == 0 {
		// A statement of its own: the update may have waited for that COMMIT, and
		// the snapshot it started with does not show the result.
		err = db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM background_jobs WHERE id = $1 AND status = 'completed')`,
			purgeJobID).Scan(&completed)
	}
	if err != nil {
		slog.Error("GDPR: record failed purge job", "user_id", userID, "phase", phase, "error", err)
	}
	if completed {
		slog.Warn("GDPR: purge completed although its last statement failed", "user_id", userID, "phase", phase, "error", errMsg)
		return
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

// skipUserPurge records a non-destructive refusal outside the purge transaction.
func (db *DB) skipUserPurge(ctx context.Context, userID, purgeJobID string) {
	ctx, cancel := purgeRecordContext(ctx)
	defer cancel()
	// Skipped is NOT a failure — the user is no longer eligible. The
	// user still exists at this point, so we can keep the FK on user_id
	// intact for the audit event.
	if _, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'completed', error = 'skipped: user not eligible for purge', finished_at = NOW()
		 WHERE id = $1`, purgeJobID); err != nil {
		slog.Warn("GDPR: mark skipped purge failed", "user_id", userID, "error", err)
	}
	if err := db.LogAuthEventStrict(ctx, userID, "gdpr_purge_skipped", "", "system", map[string]string{
		"user_id": userID,
		"reason":  "user no longer eligible for purge",
	}); err != nil {
		slog.Error("GDPR_AUDIT_LOST: gdpr_purge_skipped event could not be written",
			"user_id", userID, "error", err)
	}
}
