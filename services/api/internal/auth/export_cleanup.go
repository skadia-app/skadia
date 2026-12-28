package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

func transferDBError(action, jobID string, err error) error {
	reason := importdiag.LogReason(err)
	slog.Warn(action, "job_id", jobID, "reason", reason)
	return storagecleanup.Failure(action + ": " + reason)
}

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

func deferPreviousTransfer(err error, kind, job string) bool {
	if !errors.Is(err, gdprartifacts.ErrPreviousStore) {
		return false
	}
	slog.Warn("transfer cleanup deferred, restore the original storage configuration to retry", "kind", kind, "job_id", job)
	return true
}

func (h *Handler) previousTransferBackend(backend string) bool {
	return backend != "" && backend != h.gdprArtifactBackendName()
}

type expiredArtifactJob struct {
	backend  string
	id       string
	userID   string
	metadata []byte
	artifact gdprartifacts.Artifact
}

func (h *Handler) expiredExportJobs(ctx context.Context) ([]expiredArtifactJob, error) {
	rows, err := h.DB.Pool.Query(ctx, `
		SELECT j.id, j.user_id, j.metadata, COALESCE(r.backend,'')
		FROM background_jobs j
		LEFT JOIN gdpr_artifact_reservations r ON r.job_id=j.id AND r.user_id::text=j.user_id
		WHERE j.job_type = 'gdpr_export'
		  AND j.status IN ('completed', 'failed')
		  AND j.metadata ? 'artifact'`)
	if err != nil {
		return nil, transferDBError("query expired export artifacts failed", "", err)
	}
	var expired []expiredArtifactJob
	now := time.Now()
	for rows.Next() {
		var job expiredArtifactJob
		if err := rows.Scan(&job.id, &job.userID, &job.metadata, &job.backend); err != nil {
			rows.Close()
			return nil, transferDBError("read expired exports failed", "", err)
		}
		meta, err := gdprartifacts.DecodeJobMetadata(job.metadata)
		if err != nil {
			slog.Warn("invalid export metadata", "job_id", job.id)
			continue
		}
		if meta.Artifact == nil || now.Before(meta.Artifact.ExpiresAt) {
			continue
		}
		job.artifact = *meta.Artifact
		expired = append(expired, job)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, transferDBError("read expired exports failed", "", err)
	}
	return expired, nil
}

func (h *Handler) cleanupExpiredExportArtifacts(ctx context.Context) error {
	expired, err := h.expiredExportJobs(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, job := range expired {
		if h.previousTransferBackend(job.backend) {
			deferPreviousTransfer(gdprartifacts.ErrPreviousStore, "export", job.id)
			continue
		}
		prefix := gdprartifacts.ArtifactPrefix{Kind: "export", UserID: job.userID, JobID: job.id}
		if err := gdprartifacts.CleanupJob(ctx, h.ArtifactStore, prefix, job.artifact.Objects...); err != nil {
			if deferPreviousTransfer(err, "export", job.id) {
				continue
			}
			slog.Warn("export cleanup pending", "job_id", job.id, "reason", err)
			errs = append(errs, err)
			continue
		}
		if err := h.releaseGDPRArtifactCapacity(ctx, job.id, job.userID, totalArtifactBytes(job.artifact)); err != nil {
			errs = append(errs, transferDBError("release expired export reservation failed", job.id, err))
			continue
		}
		updated, err := stripExpiredExportArtifactJSON(job.metadata, job.artifact)
		if err != nil {
			errs = append(errs, errors.New("encode expired export metadata failed"))
			continue
		}
		if _, err := h.DB.Pool.Exec(ctx, `UPDATE background_jobs SET metadata=$2::jsonb, updated_at=updated_at WHERE id=$1`, job.id, updated); err != nil {
			errs = append(errs, transferDBError("update expired export metadata failed", job.id, err))
		}
	}
	return errors.Join(errs...)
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
		SELECT j.id::text, j.user_id::text, COALESCE(j.metadata, '{}'::jsonb), COALESCE(r.backend,'')
		FROM background_jobs j
		LEFT JOIN gdpr_artifact_reservations r ON r.job_id=j.id AND r.user_id::text=j.user_id
		WHERE j.job_type = 'gdpr_export'
		  AND j.status IN ('failed', 'cancelled')
		  AND NOT (COALESCE(j.metadata, '{}'::jsonb) ? 'artifact')
		  AND (
		    COALESCE(j.metadata, '{}'::jsonb) ? 'pending_artifact_cleanup'
		    OR (r.job_id IS NOT NULL AND r.released_at IS NULL)
		  )`)
	if err != nil {
		return transferDBError("query failed exports without metadata failed", "", err)
	}
	type staleExport struct {
		backend  string
		id       string
		userID   string
		metadata []byte
	}
	var errs []error
	var jobs []staleExport
	for rows.Next() {
		var job staleExport
		if err := rows.Scan(&job.id, &job.userID, &job.metadata, &job.backend); err != nil {
			rows.Close()
			return transferDBError("read failed exports failed", "", err)
		}
		jobs = append(jobs, job)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return transferDBError("read failed exports failed", "", err)
	}
	for _, job := range jobs {
		if h.previousTransferBackend(job.backend) {
			deferPreviousTransfer(gdprartifacts.ErrPreviousStore, "export", job.id)
			continue
		}
		prefix := pendingArtifactCleanupPrefix(job.metadata, job.userID, job.id)
		if err := gdprartifacts.CleanupJob(ctx, h.ArtifactStore, prefix); err != nil {
			slog.Warn("export cleanup pending", "job_id", job.id, "reason", err)
			errs = append(errs, err)
			continue
		}
		if hasPendingArtifactCleanup(job.metadata) {
			if err := h.clearExportArtifactCleanupPending(ctx, job.id, job.userID); err != nil {
				errs = append(errs, transferDBError("clear pending export cleanup metadata failed", job.id, err))
				continue
			}
		}
		if err := h.releaseGDPRArtifactCapacity(ctx, job.id, job.userID, 0); err != nil {
			errs = append(errs, transferDBError("release failed export reservation without metadata failed", job.id, err))
		}
	}
	return errors.Join(errs...)
}

// cleanupUnpublishedExportArtifacts removes the output of one attempt. The
// reservation belongs to the job across retries. failExportJobAfterError
// finalizes it once the job has stopped trying to publish.
func (h *Handler) cleanupUnpublishedExportArtifacts(ctx context.Context, userID, jobID string) error {
	if h == nil || h.ArtifactStore == nil {
		return nil
	}
	prefix := gdprartifacts.ArtifactPrefix{Kind: "export", UserID: userID, JobID: jobID}
	if err := gdprartifacts.CleanupJob(ctx, h.ArtifactStore, prefix); err != nil {
		if markErr := h.markExportArtifactCleanupPending(ctx, jobID, userID, prefix); markErr != nil {
			return errors.Join(err, transferDBError("record pending export cleanup failed", jobID, markErr))
		}
		return err
	}
	if err := h.clearExportArtifactCleanupPending(ctx, jobID, userID); err != nil {
		return transferDBError("clear pending export cleanup failed", jobID, err)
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
