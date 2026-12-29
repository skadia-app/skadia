package auth

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

func lockGDPRTransferAdmission(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, database.LockGDPRTransferAdmission)
	return err
}

// Count instance-wide work while holding the admission lock. The caller
// stays in its account for the per-user checks and the reservation.
func transferCount(ctx context.Context, tx pgx.Tx, kind string, uploads bool) (int, error) {
	var n int
	err := dbaccount.InSystem(ctx, tx, dbaccount.Jobs, func(part context.Context) error {
		return tx.QueryRow(part, `SELECT COUNT(*) FROM background_jobs
			WHERE job_type=$1 AND (status IN ('queued','running') OR ($2 AND status='uploading'))`, kind, uploads).Scan(&n)
	})
	return n, err
}

func (h *Handler) readTransferOwner(ctx context.Context, id string) (string, string, error) {
	var owner, kind string
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		read, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := h.DB.Pool.QueryRow(dbaccount.System(read, dbaccount.Jobs),
			"SELECT user_id, job_type FROM background_jobs WHERE id=$1", id).Scan(&owner, &kind)
		cancel()
		if err == nil || errors.Is(err, pgx.ErrNoRows) || attempt == 3 {
			return owner, kind, err
		}
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (h *Handler) transferWork(ctx context.Context, id, kind, user, status string) (context.Context, error) {
	owner := user
	if sw := h.DB.Accounts; sw.Enabled() {
		var stored string
		var err error
		owner, stored, err = h.readTransferOwner(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			owner = ""
		} else if err != nil {
			account, bindErr := sw.WorkAccount(context.WithoutCancel(ctx), user)
			if bindErr == nil {
				cleanup, cancel := context.WithTimeout(account, 15*time.Second)
				defer cancel()
				h.failTransferStart(cleanup, id, kind, user, status, err)
			}
			return ctx, errors.Join(err, bindErr)
		} else if stored != kind {
			return ctx, sw.WorkConflict()
		}
	}
	return database.JobOrigin(kind).Bind(ctx, h.DB.Accounts, owner, user)
}

// A multipart commit already stamped the running job. Only its starting
// worker may close it. A queued transfer may have been claimed meanwhile.
// Release storage only after the row confirmed the transfer and its owner.
func (h *Handler) failTransferStart(ctx context.Context, id, kind, user, status string, cause error) {
	tag, err := h.DB.Pool.Exec(ctx, `UPDATE background_jobs
        SET status='failed', error=$5,finished_at=COALESCE(finished_at,NOW()),updated_at=NOW()
        WHERE id=$1::uuid AND user_id=$2 AND job_type=$3 AND status=$4 AND task_key IS NULL
          AND (status='queued' OR (status='running' AND run_params IS NULL
            AND worker_id IS NOT DISTINCT FROM NULLIF(current_setting('skadia.worker_id',true),'')))`,
		id, user, kind, status, publicerr.Text(cause))
	if err != nil {
		slog.Error("transfer: failed to close job", "job_id", id, "error", err)
		return
	}
	if tag.RowsAffected() != 1 {
		return
	}
	switch kind {
	case "gdpr_export":
		err = h.finalizeExportReservationAfterError(ctx, id, user, false)
	case "data_import":
		err = h.releaseImportFiles(ctx, id, user)
	}
	if err != nil {
		slog.Warn("transfer: cleanup pending", "job_id", id, "error", err)
	}
}

// Older references may omit the owner and job. Check every assertion
// that is present before opening an object.
func (h *Handler) checkTransferObjects(user, id, kind string, refs []gdprartifacts.ObjectRef) error {
	if sw := h.DB.Accounts; sw.Enabled() {
		for _, ref := range refs {
			if ref.UserID != "" && ref.UserID != user || ref.JobID != "" && ref.JobID != id || ref.Kind != "" && ref.Kind != kind {
				return sw.WorkConflict()
			}
		}
	}
	return nil
}
