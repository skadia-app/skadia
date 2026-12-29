package auth

import (
	"context"
	"errors"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

// DeleteAccountTransfers sweeps both stores independently of job retention.
// Job state matters only when a configured local base is missing.
func (h *Handler) DeleteAccountTransfers(ctx context.Context, user string) error {
	store, ok := h.ArtifactStore.(gdprartifacts.AccountCleaner)
	if !ok {
		return database.PurgeStorageError{Location: "transfers", Kind: "store unavailable", Count: 1}
	}
	var failures database.PurgeFailures
	for _, kind := range []string{"export", "import"} {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := store.DeleteAccount(ctx, kind, user)
		if err == nil {
			continue
		}
		reason := storagecleanup.Reason(err)
		if errors.Is(err, storagecleanup.ErrMissingBase) {
			expected, lookupErr := h.expectsLocalTransfer(ctx, user, kind)
			switch {
			case lookupErr != nil:
				reason = transferDBError("job lookup failure", "", lookupErr).Error()
			case expected:
				reason = "missing storage directory, restore access or create an empty directory only after confirming permanent storage loss"
			default:
				slog.Info("transfer cleanup: unused storage directory missing", "kind", kind)
				continue
			}
		}
		failures.Add(database.PurgeStorageError{Location: kind, Kind: reason, Count: 1})
	}
	if len(failures) > 0 {
		return failures
	}
	return ctx.Err()
}

// Successful import cleanup releases the reservation while its job can
// still describe the staged file. Older jobs may have no reservation.
func (h *Handler) expectsLocalTransfer(ctx context.Context, user, kind string) (bool, error) {
	jobType := "gdpr_export"
	if kind == "import" {
		jobType = "data_import"
	}
	var expected bool
	err := h.DB.Pool.QueryRow(ctx, `SELECT EXISTS(
 SELECT FROM background_jobs j
 LEFT JOIN gdpr_artifact_reservations r ON r.job_id=j.id AND r.user_id::text=j.user_id
 WHERE j.user_id=$1 AND j.job_type=$2
 AND COALESCE(r.backend,j.metadata #>> '{artifact,objects,0,backend}',
              j.metadata #>> '{import_upload,manifest,backend}','local')='local'
 AND (j.metadata ? 'pending_artifact_cleanup'
      OR (r.job_id IS NOT NULL AND r.released_at IS NULL)
      OR (r.job_id IS NULL AND (j.metadata ? 'artifact'
           OR (j.status='uploading' AND j.metadata ? 'import_upload'))))
 )`, user, jobType).Scan(&expected)
	return expected, err
}
