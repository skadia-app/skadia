package database

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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

	return nil
}

// skipUserPurge records a non-destructive refusal outside the purge transaction.
func (db *DB) skipUserPurge(ctx context.Context, conn *pgxpool.Conn, userID, purgeJobID string) {
	// Skipped is NOT a failure — the user is no longer eligible. The
	// user still exists at this point, so we can keep the FK on user_id
	// intact for the audit event.
	if _, err := conn.Exec(ctx,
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
