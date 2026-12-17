package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

// publishExportArtifact returns whether the caller must preserve the prefix.
// A partial export also publishes its archive, even though its status is failed.
func (h *Handler) publishExportArtifact(ctx context.Context, jobID, userID string, metadata []byte, failure string) (keepArtifacts bool, err error) {
	failed := failure != ""
	err = h.DB.CompleteOwnedBackgroundJobWithMetadata(ctx, jobID, userID, "gdpr_export", failed, failure, metadata,
		database.CompleteJobOptions{SuppressFailureNotification: true})
	if err != nil {
		// A serialization failure rolls back the update. Allow the normal retry.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "40001" {
			return false, fmt.Errorf("complete export job: %w", err)
		}
		keepArtifacts, err = h.resolveExportPublicationError(ctx, jobID, userID, metadata, failed, err)
		if err != nil {
			return keepArtifacts, fmt.Errorf("complete export job: %w", err)
		}
	}
	if failed {
		return true, &partialExportError{msg: failure}
	}
	return true, nil
}

// An UPDATE can commit before the connection loses the response. Check the
// immutable artifact separately from download sessions added after publication.
func (h *Handler) resolveExportPublicationError(ctx context.Context, jobID, userID string, metadata []byte, failed bool, publishErr error) (bool, error) {
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var status string
	var hasArtifact, matches bool
	checkErr := h.DB.Pool.QueryRow(checkCtx, `
		SELECT status, COALESCE(metadata ? 'artifact', false),
		       COALESCE((metadata->'artifact') = ($3::jsonb->'artifact'), false)
		FROM background_jobs
		WHERE id = $1::uuid AND user_id = $2 AND job_type = 'gdpr_export' AND task_key IS NULL
		FOR UPDATE`, jobID, userID, string(metadata)).Scan(&status, &hasArtifact, &matches)
	if checkErr == nil {
		if matches && ((!failed && status == "completed") || (failed && status == "failed")) {
			return true, nil
		}
		if !hasArtifact && (status == "cancelled" || status == "failed" || status == "completed") {
			return false, publishErr
		}
		// A running job may still commit. A different artifact may share this
		// prefix. Leave both storage and capacity for maintenance in either case.
		checkErr = errors.New("export publication could not be confirmed")
	}
	slog.Warn("gdpr export: deferring artifact cleanup", "job_id", jobID, "error", checkErr)
	return true, wrapUnpublishedExportCleanupError(publishErr, checkErr)
}

func (h *Handler) finalizeExportReservationAfterError(ctx context.Context, jobID, userID string, keepReservation bool) error {
	if keepReservation {
		return nil
	}
	var metadata []byte
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COALESCE(metadata, '{}'::jsonb) FROM background_jobs WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'`,
		jobID, userID).Scan(&metadata); err != nil {
		return err
	}
	if hasPendingArtifactCleanup(metadata) {
		return nil
	}
	meta, err := gdprartifacts.DecodeJobMetadata(metadata)
	if err != nil || meta.Artifact == nil {
		return h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0)
	}
	return h.commitGDPRArtifactCapacity(ctx, jobID, userID, totalArtifactBytes(*meta.Artifact))
}

func buildSingleExportArtifactMetadata(ref gdprartifacts.ObjectRef, expiresAt time.Time, exportErrors, incompleteTables json.RawMessage) ([]byte, error) {
	artifact := gdprartifacts.Artifact{
		Version:   1,
		Format:    gdprartifacts.ArtifactFormatSingleZIP,
		ExpiresAt: expiresAt,
		Objects:   []gdprartifacts.ObjectRef{ref},
	}
	raw, err := gdprartifacts.MergeArtifactJSON([]byte(`{}`), artifact)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	sha, _ := json.Marshal(ref.SHA256)
	size, _ := json.Marshal(ref.SizeBytes)
	obj["sha256"] = sha
	obj["size_bytes"] = size
	if len(exportErrors) > 0 {
		obj["export_errors"] = exportErrors
	}
	if len(incompleteTables) > 0 {
		obj["incomplete_tables"] = incompleteTables
	}
	return json.Marshal(obj)
}
