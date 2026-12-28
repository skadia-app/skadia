package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// partialExportError marks a failed export whose terminal failed status and
// partial debug artifact metadata have already been persisted on background_jobs.
type partialExportError struct {
	msg string
}

func (e *partialExportError) Error() string {
	return e.msg
}

// unpublishedExportCleanupError keeps the capacity reservation when deleting
// the prefix failed or publication is still uncertain. Maintenance only removes
// orphaned prefixes after the job has reached a terminal state.
type unpublishedExportCleanupError struct {
	err        error
	cleanupErr error
}

func (e *unpublishedExportCleanupError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	if e.cleanupErr != nil {
		return e.cleanupErr.Error()
	}
	return "unpublished export artifact cleanup failed"
}

func (e *unpublishedExportCleanupError) Unwrap() error {
	return e.err
}

func wrapUnpublishedExportCleanupError(err, cleanupErr error) error {
	if cleanupErr == nil {
		return err
	}
	return &unpublishedExportCleanupError{err: err, cleanupErr: cleanupErr}
}

// runExportJob exclusively claims a queued export job, executes the export,
// and marks it failed on error.
func (h *Handler) runExportJob(ctx context.Context, jobID, userID string) {
	claimed, err := h.DB.ClaimOwnedBackgroundJobForRun(ctx, jobID, userID, "gdpr_export")
	if err != nil {
		slog.Error("gdpr export job: claim queued job failed", "job_id", jobID, "user_id", userID, "error", err)
		h.failQueuedExportJobAfterClaimError(ctx, jobID, userID, err)
		return
	}
	if !claimed {
		slog.Warn("gdpr export job: job not queued or already claimed, skipping run", "job_id", jobID, "user_id", userID)
		return
	}

	if err := h.executeExportJob(ctx, jobID, userID); err != nil {
		slog.Error("gdpr export job failed", "job_id", jobID, "user_id", userID, "error", err)
		if _, isPartial := errors.AsType[*partialExportError](err); !isPartial {
			h.failExportJobAfterError(ctx, jobID, userID, err)
			return
		}
		if capacityErr := h.finalizeExportReservationAfterError(ctx, jobID, userID, false); capacityErr != nil {
			slog.Warn("gdpr export job: finalize artifact reservation after partial error failed", "job_id", jobID, "user_id", userID, "error", capacityErr)
		}
	}
}

func (h *Handler) failQueuedExportJobAfterClaimError(ctx context.Context, jobID, userID string, claimErr error) {
	tag, failErr := h.DB.Pool.Exec(ctx,
		`UPDATE background_jobs
		 SET status = 'failed',
		     error = $3,
		     finished_at = COALESCE(finished_at, NOW()),
		     updated_at = NOW()
		 WHERE id = $1::uuid
		   AND user_id = $2
		   AND job_type = 'gdpr_export'
		   AND status = 'queued'
		   AND task_key IS NULL`,
		jobID, userID, publicerr.Text(claimErr))
	if failErr != nil {
		slog.Error("gdpr export job: mark queued job failed after claim error failed", "job_id", jobID, "user_id", userID, "error", failErr)
		return
	}
	if tag.RowsAffected() == 0 {
		return
	}
	if capacityErr := h.finalizeExportReservationAfterError(ctx, jobID, userID, false); capacityErr != nil {
		slog.Warn("gdpr export job: finalize artifact reservation after claim error failed", "job_id", jobID, "user_id", userID, "error", capacityErr)
	}
}

func (h *Handler) failExportJobAfterError(ctx context.Context, jobID, userID string, jobErr error) {
	_, cleanupPending := errors.AsType[*unpublishedExportCleanupError](jobErr)
	if cleanupPending {
		prefix := gdprartifacts.ArtifactPrefix{Kind: "export", UserID: userID, JobID: jobID}
		if markErr := h.markExportArtifactCleanupPending(context.Background(), jobID, userID, prefix); markErr != nil {
			slog.Warn("gdpr export job: persist pending export cleanup metadata failed", "job_id", jobID, "user_id", userID, "error", markErr)
		}
	}
	tag, failErr := h.DB.Pool.Exec(ctx,
		`UPDATE background_jobs
		 SET status = 'failed',
		     error = $3,
		     finished_at = COALESCE(finished_at, NOW()),
		     updated_at = NOW()
		 WHERE id = $1::uuid
		   AND user_id = $2
		   AND job_type = 'gdpr_export'
		   AND status IN ('queued', 'running', 'pending')
		   AND task_key IS NULL`,
		jobID, userID, publicerr.Text(jobErr))
	if failErr != nil {
		slog.Error("gdpr export job: mark failed update failed", "job_id", jobID, "user_id", userID, "error", failErr)
	} else if tag.RowsAffected() == 0 {
		slog.Warn("gdpr export job: mark failed affected 0 rows", "job_id", jobID, "user_id", userID)
	}
	if capacityErr := h.finalizeExportReservationAfterError(ctx, jobID, userID, cleanupPending); capacityErr != nil {
		slog.Warn("gdpr export job: finalize artifact reservation after error failed", "job_id", jobID, "user_id", userID, "error", capacityErr)
	}
}

// executeExportJob wraps executeExportJobOnce with serialization-failure retry.
func (h *Handler) executeExportJob(ctx context.Context, jobID, userID string) error {
	const maxRetries = 3
	for attempt := range maxRetries {
		err := h.executeExportJobOnce(ctx, jobID, userID)
		if err == nil {
			return nil
		}
		if _, cleanupPending := errors.AsType[*unpublishedExportCleanupError](err); cleanupPending {
			return err
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40001" {
			slog.Warn("gdpr export: serialization failure, retrying", "attempt", attempt+1, "job_id", jobID)
			time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
			continue
		}
		return err
	}
	return fmt.Errorf("gdpr export: max retries exceeded")
}

// skadiaExportVersion is the human-readable version tag embedded in
// every GDPR export manifest. Increment this string when the export format
// or export pipeline changes in a way that an importer should know about.
// Format: YYYY.MM (calendar versioning). Currently bumped manually; a future
// build-time -ldflags injection can replace this constant.
const skadiaExportVersion = "2026.04"
