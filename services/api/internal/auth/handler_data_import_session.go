package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

func (h *Handler) DataImportMultipartCreate(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()
	if h.ArtifactStore == nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var manifest dataimport.Manifest
	if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_manifest"})
		return
	}
	parts, expectedBytes, err := validateMultipartImportManifest(&manifest, h.Config)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": publicerr.Text(err)})
		return
	}
	if limit := h.gdprImportStagingQuotaBytes(); limit > 0 && expectedBytes > limit {
		httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
		return
	}

	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	jobID := uuid.NewString()
	upload := importUploadMetadata{
		State:         "uploading",
		ExpiresAt:     expiresAt,
		ExpectedBytes: expectedBytes,
		Parts:         parts,
	}
	metadata, err := json.Marshal(map[string]any{"import_upload": upload})
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	manifestReserveBytes := expectedBytes + int64(len(metadata)) + (1 << 20)
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		slog.Error("multipart import: begin create tx failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer tx.Rollback(ctx)
	if err := lockGDPRTransferAdmission(ctx, tx); err != nil {
		slog.Error("multipart import: admission lock failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, metadata)
		SELECT $1, 'data_import', $2, 'uploading', NOW(), NOW(), $3::jsonb
		WHERE NOT EXISTS (
			SELECT 1 FROM background_jobs
			WHERE user_id = $2
			  AND job_type IN ('gdpr_export', 'data_import')
			  AND status IN ('uploading', 'queued', 'running')
		)
		AND (SELECT COUNT(*) FROM background_jobs
		     WHERE job_type = 'data_import'
		     AND status IN ('uploading', 'queued', 'running')) < 2
		RETURNING true`, jobID, userID, metadata).Scan(new(bool))
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "import_already_running"})
		return
	}
	if err != nil {
		slog.Error("multipart import: create session failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if err := h.reserveGDPRArtifactCapacityTx(ctx, tx, gdprArtifactCapacityRequest{
		JobID:         jobID,
		UserID:        userID,
		Backend:       h.gdprArtifactBackendName(),
		Kind:          "import",
		ReservedBytes: manifestReserveBytes,
		ExpiresAt:     expiresAt,
	}); err != nil {
		if isArtifactCapacityError(err) {
			httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
			return
		}
		slog.Error("multipart import: reserve artifact capacity failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.Error("multipart import: commit create tx failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	manifest.Parts = make([]dataimport.ManifestPart, 0, len(parts))
	for _, part := range parts {
		manifest.Parts = append(manifest.Parts, dataimport.ManifestPart{
			Name:      part.Name,
			Role:      part.Role,
			SHA256:    part.SHA256,
			SizeBytes: part.SizeBytes,
		})
	}
	manifestRaw, err := json.Marshal(manifest)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	manifestRef, err := h.writeImportArtifactObject(ctx, userID, jobID, gdprartifacts.RoleManifest, "manifest.json", "application/json", expiresAt, bytes.NewReader(manifestRaw))
	if err != nil {
		slog.Error("multipart import: write manifest artifact failed", "error", err)
		_ = h.markImportJobFailed(ctx, jobID, "manifest_write_failed")
		_ = h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	upload.Manifest = &manifestRef
	if err := h.storeImportUploadMetadata(ctx, jobID, metadata, upload, nil); err != nil {
		slog.Error("multipart import: store manifest metadata failed", "error", err)
		_ = h.ArtifactStore.DeletePrefix(context.Background(), gdprartifacts.ArtifactPrefix{Kind: "import", UserID: userID, JobID: jobID})
		_ = h.markImportJobFailed(ctx, jobID, "metadata_update_failed")
		_ = h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	_ = h.DB.LogAuthEventStrict(ctx, userID, "data_import_multipart_session_created", middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID})
	httputil.WriteJSONNoCache(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "uploading", "expires_at": expiresAt})
}

func (h *Handler) DataImportMultipartStart(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()
	jobID := chi.URLParam(r, "jobID")
	metadata, upload, err := h.loadImportUpload(ctx, jobID, userID)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	for _, part := range upload.Parts {
		if !part.Received || part.Artifact == nil {
			httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "parts_missing"})
			return
		}
	}
	artifact := artifactFromImportUpload(upload)
	if src, err := dataimport.NewArtifactMultiPartSource(ctx, h.ArtifactStore, artifact); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "invalid_artifact"})
		return
	} else {
		_ = src.Close()
	}
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer tx.Rollback(ctx)
	if err := lockGDPRTransferAdmission(ctx, tx); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	var conflicts int
	if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM background_jobs
			WHERE user_id = $1 AND id <> $2
			  AND job_type IN ('gdpr_export', 'data_import')
			  AND status IN ('uploading', 'queued', 'running')`,
		userID, jobID).Scan(&conflicts); err != nil || conflicts > 0 {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "import_already_running"})
		return
	}
	var runningImports int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM background_jobs
		WHERE job_type = 'data_import'
		  AND status IN ('queued', 'running')`).Scan(&runningImports); err != nil || runningImports >= 2 {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "import_already_running"})
		return
	}
	updatedMetadata, err := mergeImportUploadMetadata(metadata, upload, &artifact)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	tag, err := tx.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'running', metadata = $3::jsonb, updated_at = NOW()
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'
		  AND (metadata #>> '{import_upload,expires_at}')::timestamptz > clock_timestamp()`,
		jobID, userID, updatedMetadata)
	if err != nil || tag.RowsAffected() != 1 {
		httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "start_conflict"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	_ = h.DB.LogAuthEventStrict(ctx, userID, "data_import_multipart_started", middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID})
	go h.runImportJob(jobID, userID, "")
	httputil.WriteJSONNoCache(w, http.StatusAccepted, map[string]any{"job_id": jobID, "status": "running"})
}

func (h *Handler) DataImportMultipartCancel(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()
	jobID := chi.URLParam(r, "jobID")
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer tx.Rollback(ctx)
	var lockedJobID string
	if err := tx.QueryRow(ctx, `
		SELECT id
		FROM background_jobs
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'
		FOR UPDATE`, jobID, userID).Scan(&lockedJobID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if h.ArtifactStore != nil {
		h.abortIncompleteArtifactUploads(context.Background(), "import", userID, jobID)
		if err := h.ArtifactStore.DeletePrefix(context.Background(), gdprartifacts.ArtifactPrefix{Kind: "import", UserID: userID, JobID: jobID}); err != nil {
			slog.Warn("multipart import cancel: delete artifacts failed", "job_id", jobID, "error", err)
			httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "artifact_cleanup_failed"})
			return
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE gdpr_artifact_reservations
		SET committed_bytes = 0,
		    released_at = COALESCE(released_at, NOW()),
		    updated_at = NOW()
		WHERE job_id = $1::uuid AND user_id = $2::uuid`, jobID, userID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	tag, err := tx.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'failed', error = 'user_cancelled', finished_at = NOW(), updated_at = NOW(),
		    metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{import_upload,state}', to_jsonb('cancelled'::text), true)
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'`,
		jobID, userID)
	if err != nil || tag.RowsAffected() != 1 {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	_ = h.DB.LogAuthEventStrict(ctx, userID, "data_import_multipart_cancelled", middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID})
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{"status": "cancelled"})
}
