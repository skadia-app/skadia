package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

// RunGDPRArtifactMaintenance is the body of the cluster-wide scheduled job
// maintenance.gdpr_artifacts. It does database and object-store work only,
// so any API instance may run it: it removes expired export artifacts,
// releases the storage of failed transfers, fails export and import rows
// without progress whose owner is gone, and drops the local file path of
// rows whose file belongs to no live instance. Local temp files are removed
// by RunLocalTransferFileCleanup on the instance that wrote them.
func (h *Handler) RunGDPRArtifactMaintenance(ctx context.Context) error {
	if h == nil || h.DB == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var errs []error
	if h.ArtifactStore != nil {
		errs = append(errs, h.cleanupExpiredExportArtifacts(ctx))
	}
	errs = append(errs, failStaleExportJobs(ctx, h.DB.Pool))
	if h.ArtifactStore != nil {
		errs = append(errs, h.cleanupFailedExportArtifactsWithoutMetadata(ctx))
	}
	errs = append(errs, h.cleanupStaleImportJobs(ctx))
	return errors.Join(errs...)
}

func (h *Handler) cleanupExpiredExportArtifacts(ctx context.Context) error {
	rows, err := h.DB.Pool.Query(ctx, `
		SELECT id, user_id, metadata
		FROM background_jobs
		WHERE job_type = 'gdpr_export'
		  AND status IN ('completed', 'failed')
		  AND metadata ? 'artifact'`)
	if err != nil {
		return fmt.Errorf("gdpr artifact cleanup: query expired export artifacts: %w", err)
	}
	type expiredArtifactJob struct {
		id       string
		userID   string
		metadata []byte
		artifact gdprartifacts.Artifact
	}
	var expired []expiredArtifactJob
	now := time.Now()
	for rows.Next() {
		var job expiredArtifactJob
		if err := rows.Scan(&job.id, &job.userID, &job.metadata); err != nil {
			continue
		}
		meta, err := gdprartifacts.DecodeJobMetadata(job.metadata)
		if err != nil || meta.Artifact == nil || now.Before(meta.Artifact.ExpiresAt) {
			continue
		}
		job.artifact = *meta.Artifact
		expired = append(expired, job)
	}
	rows.Close()

	for _, job := range expired {
		deletedAll := true
		for _, ref := range job.artifact.Objects {
			if err := h.ArtifactStore.Delete(ctx, ref); err != nil {
				deletedAll = false
				slog.Warn("gdpr artifact cleanup: delete expired export object failed", "job_id", job.id, "object", ref.Name, "error", err)
			}
		}
		if !deletedAll {
			continue
		}
		if err := h.releaseGDPRArtifactCapacity(ctx, job.id, job.userID, totalArtifactBytes(job.artifact)); err != nil {
			slog.Warn("gdpr artifact cleanup: release expired export reservation failed", "job_id", job.id, "error", err)
			continue
		}
		updated, err := stripExpiredExportArtifactJSON(job.metadata, job.artifact)
		if err != nil {
			slog.Warn("gdpr artifact cleanup: encode expired export metadata failed", "job_id", job.id, "error", err)
			continue
		}
		if _, err := h.DB.Pool.Exec(ctx, `UPDATE background_jobs SET metadata=$2::jsonb, updated_at=updated_at WHERE id=$1`, job.id, updated); err != nil {
			slog.Warn("gdpr artifact cleanup: update expired export metadata failed", "job_id", job.id, "error", err)
		}
	}
	return nil
}

const pendingArtifactCleanupKey = "pending_artifact_cleanup"

type pendingArtifactCleanup struct {
	Kind     string    `json:"kind"`
	UserID   string    `json:"user_id"`
	JobID    string    `json:"job_id"`
	FailedAt time.Time `json:"failed_at"`
}

func hasPendingArtifactCleanup(metadata []byte) bool {
	if len(metadata) == 0 {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &obj); err != nil {
		return false
	}
	_, ok := obj[pendingArtifactCleanupKey]
	return ok
}

func decodePendingArtifactCleanup(metadata []byte) (pendingArtifactCleanup, bool) {
	if len(metadata) == 0 {
		return pendingArtifactCleanup{}, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &obj); err != nil {
		return pendingArtifactCleanup{}, false
	}
	raw, ok := obj[pendingArtifactCleanupKey]
	if !ok || len(raw) == 0 {
		return pendingArtifactCleanup{}, false
	}
	var pending pendingArtifactCleanup
	if err := json.Unmarshal(raw, &pending); err != nil {
		return pendingArtifactCleanup{}, false
	}
	return pending, true
}

func pendingArtifactCleanupPrefix(metadata []byte, userID, jobID string) gdprartifacts.ArtifactPrefix {
	fallback := gdprartifacts.ArtifactPrefix{Kind: "export", UserID: userID, JobID: jobID}
	pending, ok := decodePendingArtifactCleanup(metadata)
	if !ok {
		return fallback
	}
	if pending.Kind == "export" && pending.UserID == userID && pending.JobID == jobID {
		return gdprartifacts.ArtifactPrefix{
			Kind:   pending.Kind,
			UserID: pending.UserID,
			JobID:  pending.JobID,
		}
	}
	return fallback
}

func (h *Handler) markExportArtifactCleanupPending(ctx context.Context, jobID, userID string, prefix gdprartifacts.ArtifactPrefix) error {
	if h == nil || h.DB == nil || h.DB.Pool == nil {
		return nil
	}
	payload, err := json.Marshal(pendingArtifactCleanup{
		Kind:     prefix.Kind,
		UserID:   prefix.UserID,
		JobID:    prefix.JobID,
		FailedAt: time.Now().UTC(),
	})
	if err != nil {
		return err
	}
	_, err = h.DB.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{pending_artifact_cleanup}', $3::jsonb, true),
		    updated_at = updated_at
		WHERE id = $1::uuid
		  AND user_id = $2
		  AND job_type = 'gdpr_export'
		  AND NOT (COALESCE(metadata, '{}'::jsonb) ? 'artifact')`,
		jobID, userID, string(payload))
	return err
}

func (h *Handler) clearExportArtifactCleanupPending(ctx context.Context, jobID, userID string) error {
	if h == nil || h.DB == nil || h.DB.Pool == nil {
		return nil
	}
	_, err := h.DB.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET metadata = COALESCE(metadata, '{}'::jsonb) - 'pending_artifact_cleanup',
		    updated_at = updated_at
		WHERE id = $1::uuid
		  AND user_id = $2
		  AND job_type = 'gdpr_export'
		  AND COALESCE(metadata, '{}'::jsonb) ? 'pending_artifact_cleanup'`,
		jobID, userID)
	return err
}

func (h *Handler) cleanupFailedExportArtifactsWithoutMetadata(ctx context.Context) error {
	rows, err := h.DB.Pool.Query(ctx, `
		SELECT j.id::text, j.user_id::text, COALESCE(j.metadata, '{}'::jsonb)
		FROM background_jobs j
		WHERE j.job_type = 'gdpr_export'
		  AND j.status IN ('failed', 'cancelled')
		  AND NOT (COALESCE(j.metadata, '{}'::jsonb) ? 'artifact')
		  AND (
		    COALESCE(j.metadata, '{}'::jsonb) ? 'pending_artifact_cleanup'
		    OR EXISTS (
		      SELECT 1
		      FROM gdpr_artifact_reservations r
		      WHERE r.job_id = j.id::uuid
		        AND r.user_id = j.user_id::uuid
		        AND r.released_at IS NULL
		    )
		  )`)
	if err != nil {
		return fmt.Errorf("gdpr artifact cleanup: query failed exports without metadata: %w", err)
	}
	type staleExport struct {
		id       string
		userID   string
		metadata []byte
	}
	var jobs []staleExport
	for rows.Next() {
		var job staleExport
		if err := rows.Scan(&job.id, &job.userID, &job.metadata); err == nil {
			jobs = append(jobs, job)
		}
	}
	rows.Close()
	for _, job := range jobs {
		prefix := pendingArtifactCleanupPrefix(job.metadata, job.userID, job.id)
		h.abortIncompleteArtifactUploads(ctx, prefix.Kind, prefix.UserID, prefix.JobID)
		if err := h.ArtifactStore.DeletePrefix(ctx, prefix); err != nil {
			slog.Warn("gdpr artifact cleanup: delete failed export prefix without metadata failed", "job_id", job.id, "error", err)
			continue
		}
		if hasPendingArtifactCleanup(job.metadata) {
			if err := h.clearExportArtifactCleanupPending(ctx, job.id, job.userID); err != nil {
				slog.Warn("gdpr artifact cleanup: clear pending export cleanup metadata failed", "job_id", job.id, "error", err)
				continue
			}
		}
		if err := h.releaseGDPRArtifactCapacity(ctx, job.id, job.userID, 0); err != nil {
			slog.Warn("gdpr artifact cleanup: release failed export reservation without metadata failed", "job_id", job.id, "error", err)
		}
	}
	return nil
}

// cleanupUnpublishedExportArtifacts removes the output of one attempt. The
// reservation belongs to the job across retries. failExportJobAfterError
// finalizes it once the job has stopped trying to publish.
func (h *Handler) cleanupUnpublishedExportArtifacts(ctx context.Context, userID, jobID string) error {
	if h == nil || h.ArtifactStore == nil {
		return nil
	}
	prefix := gdprartifacts.ArtifactPrefix{Kind: "export", UserID: userID, JobID: jobID}
	h.abortIncompleteArtifactUploads(ctx, prefix.Kind, prefix.UserID, prefix.JobID)
	if err := h.ArtifactStore.DeletePrefix(ctx, prefix); err != nil {
		slog.Warn("gdpr artifact cleanup: delete unpublished export prefix failed", "job_id", jobID, "error", err)
		if markErr := h.markExportArtifactCleanupPending(ctx, jobID, userID, prefix); markErr != nil {
			slog.Warn("gdpr artifact cleanup: persist pending export cleanup metadata failed", "job_id", jobID, "error", markErr)
		}
		return err
	}
	if err := h.clearExportArtifactCleanupPending(ctx, jobID, userID); err != nil {
		slog.Warn("gdpr artifact cleanup: clear pending export cleanup metadata failed", "job_id", jobID, "error", err)
	}
	return nil
}

func stripExpiredExportArtifactJSON(metadata []byte, artifact gdprartifacts.Artifact) ([]byte, error) {
	obj := make(map[string]json.RawMessage)
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &obj); err != nil {
			return nil, err
		}
	}
	delete(obj, "artifact")
	delete(obj, "download_sessions")
	if len(artifact.Objects) > 0 {
		summary := artifact.Objects[0]
		if raw, err := json.Marshal(summary.SHA256); err == nil {
			obj["sha256"] = raw
		}
		if raw, err := json.Marshal(summary.SizeBytes); err == nil {
			obj["size_bytes"] = raw
		}
	}
	if raw, err := json.Marshal(artifact.Format); err == nil {
		obj["artifact_format"] = raw
	}
	if raw, err := json.Marshal(time.Now().UTC().Format(time.RFC3339)); err == nil {
		obj["artifact_expired_at"] = raw
	}
	return json.Marshal(obj)
}

func (h *Handler) reconcileExportArtifactForStatus(ctx context.Context, jobID, userID string, metadata []byte) ([]byte, string) {
	if h == nil || h.DB == nil || h.ArtifactStore == nil || len(metadata) == 0 {
		return metadata, ""
	}
	if err := ctx.Err(); err != nil {
		slog.Warn("gdpr artifact status reconciliation cancelled", "job_id", jobID, "user_id", userID, "error", err)
		return metadata, "artifact_backend_unavailable"
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &raw); err != nil || len(raw["artifact_missing_at"]) > 0 {
		return metadata, ""
	}
	meta, err := gdprartifacts.DecodeJobMetadata(metadata)
	if err != nil || meta.Artifact == nil {
		return metadata, ""
	}
	missing := make([]string, 0)
	for _, ref := range meta.Artifact.Objects {
		stat, err := h.ArtifactStore.Stat(ctx, ref)
		if err != nil || stat.State == gdprartifacts.ObjectUnknown {
			slog.Warn("gdpr artifact status reconciliation backend unavailable", "job_id", jobID, "user_id", userID, "object", ref.Name, "error", err)
			return metadata, "artifact_backend_unavailable"
		}
		if stat.State == gdprartifacts.ObjectMissing {
			missing = append(missing, ref.Name)
		}
	}
	if len(missing) == 0 {
		return metadata, ""
	}
	missingRaw, err := json.Marshal(missing)
	if err != nil {
		return metadata, "artifact_missing"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var updated []byte
	err = h.DB.Pool.QueryRow(ctx, `
		UPDATE background_jobs
		SET metadata = (jsonb_set(
				jsonb_set(COALESCE(metadata, '{}'::jsonb), '{artifact_missing_at}', to_jsonb($3::text), true),
				'{artifact_missing_objects}', $4::jsonb, true
			) - 'download_sessions'),
		    updated_at = updated_at
		WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'
		RETURNING metadata`,
		jobID, userID, now, string(missingRaw)).Scan(&updated)
	if err != nil {
		slog.Warn("gdpr artifact status reconciliation metadata update failed", "job_id", jobID, "user_id", userID, "error", err)
		return metadata, "artifact_missing"
	}
	return updated, "artifact_missing"
}

func (h *Handler) abortIncompleteArtifactUploads(ctx context.Context, kind, userID, jobID string) {
	aborter, ok := h.ArtifactStore.(gdprartifacts.IncompleteMultipartAborter)
	if !ok {
		return
	}
	if err := aborter.AbortIncompleteUploads(ctx, gdprartifacts.ArtifactPrefix{Kind: kind, UserID: userID, JobID: jobID}); err != nil {
		slog.Warn("gdpr artifact cleanup: incomplete multipart abort skipped", "kind", kind, "job_id", jobID, "error", err)
	}
}
