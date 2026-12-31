package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

var multipartFilesPartNameRE = regexp.MustCompile(`^files-[0-9]{4}\.zip$`)

// DataImport handles POST /auth/data-import — uploads a GDPR export ZIP and starts an import job.
func (h *Handler) DataImport(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()

	httputil.AcceptUpload(w, r)
	// Limit request body to 4 GB.
	r.Body = http.MaxBytesReader(w, r.Body, 4<<30)

	if h.ArtifactStore == nil {
		slog.Error("data import: artifact store not configured")
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if limit := h.gdprImportStagingQuotaBytes(); limit > 0 && r.ContentLength > limit {
		httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
		return
	}

	jobID := uuid.New().String()
	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	reservedBytes := r.ContentLength
	if reservedBytes <= 0 {
		reservedBytes = 4 << 30
	}
	if err := h.insertImportUploadJob(ctx, jobID, userID, []byte("{}"), reservedBytes, expiresAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "import_already_running"})
			return
		}
		if isArtifactCapacityError(err) {
			httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
			return
		}
		slog.Error("data import: insert upload job failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	multipartReader, err := r.MultipartReader()
	if err != nil {
		_ = h.markImportJobFailed(ctx, jobID, "file_required")
		_ = h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0)
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "file_required"})
		return
	}
	var file io.Reader
	for {
		part, err := multipartReader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = h.markImportJobFailed(ctx, jobID, "file_required")
			_ = h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0)
			if writeImportUploadEnded(w, err) {
				return
			}
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "file_required"})
			return
		}
		// Not closed: that would read the rest of an upload that has already ended.
		if part.FormName() == "file" {
			file = part
			break
		}
	}
	if file == nil {
		_ = h.markImportJobFailed(ctx, jobID, "file_required")
		_ = h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0)
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "file_required"})
		return
	}

	writer, err := h.ArtifactStore.CreateWriter(ctx, gdprartifacts.ObjectSpec{
		Kind:        "import",
		UserID:      userID,
		JobID:       jobID,
		Role:        gdprartifacts.RoleSingleZIP,
		Name:        "import.zip",
		ContentType: "application/zip",
		ExpiresAt:   expiresAt,
	})
	if err != nil {
		slog.Error("data import: create artifact writer failed", "error", err)
		_ = h.markImportJobFailed(ctx, jobID, "artifact_writer_failed")
		_ = h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	committed := false
	defer func() {
		if !committed {
			if err := writer.Abort(context.WithoutCancel(ctx)); err != nil {
				slog.Warn("data import: abort artifact writer failed", "job_id", jobID, "error", err)
			}
		}
	}()
	if _, err := io.Copy(writer, h.renewImportUpload(ctx, file, jobID, userID)); err != nil {
		slog.Error("data import: write artifact failed", "error", err)
		_ = h.markImportJobFailed(ctx, jobID, "artifact_write_failed")
		h.finishImportCleanup(ctx, jobID, userID)
		if writeImportUploadEnded(w, err) {
			return
		}
		if isArtifactCapacityError(err) {
			httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
			return
		}
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	ref, err := writer.Commit(ctx)
	if err != nil {
		slog.Error("data import: commit artifact failed", "error", err)
		_ = h.markImportJobFailed(ctx, jobID, "artifact_commit_failed")
		h.finishImportCleanup(ctx, jobID, userID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	committed = true

	artifact := gdprartifacts.Artifact{
		Version:   1,
		Format:    gdprartifacts.ArtifactFormatSingleZIP,
		ExpiresAt: expiresAt,
		Objects:   []gdprartifacts.ObjectRef{ref},
	}
	if err := h.commitGDPRArtifactCapacity(ctx, jobID, userID, ref.SizeBytes); err != nil {
		slog.Error("data import: commit artifact capacity failed", "error", err)
		_ = h.markImportJobFailed(ctx, jobID, "artifact_quota_exceeded")
		h.finishImportCleanup(ctx, jobID, userID)
		if isArtifactCapacityError(err) {
			httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
			return
		}
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	metadataJSON, err := buildImportUploadMetadata(artifact, ref)
	if err != nil {
		slog.Error("data import: encode artifact metadata failed", "error", err)
		_ = h.markImportJobFailed(ctx, jobID, "metadata_encode_failed")
		h.finishImportCleanup(ctx, jobID, userID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	if _, err := h.DB.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'queued', metadata = $2::jsonb, updated_at = NOW()
		WHERE id = $1 AND user_id = $3 AND job_type = 'data_import' AND status = 'uploading'`,
		jobID, metadataJSON, userID); err != nil {
		slog.Error("data import: store queued artifact metadata failed", "error", err)
		_ = h.markImportJobFailed(ctx, jobID, "metadata_update_failed")
		h.finishImportCleanup(ctx, jobID, userID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	h.later(func() { h.runImportJob(ctx, jobID, userID, "") })

	httputil.WriteJSONNoCache(w, http.StatusAccepted, map[string]any{
		"job_id": jobID,
		"status": "queued",
	})
}

func validateMultipartImportManifest(manifest *dataimport.Manifest, cfg *config.Config) ([]importUploadPartMetadata, int64, error) {
	if manifest.FormatVersion != 1 {
		return nil, 0, fmt.Errorf("unsupported_format_version")
	}
	if !manifest.Multipart {
		return nil, 0, fmt.Errorf("multipart_required")
	}
	maxParts := 256
	if cfg != nil && cfg.GDPRMultipartMaxParts > 0 {
		maxParts = cfg.GDPRMultipartMaxParts
	}
	seen := make(map[string]bool)
	parts := make([]importUploadPartMetadata, 0, len(manifest.Parts)+1)
	hasMetadata := false
	var total int64
	for _, part := range manifest.Parts {
		name := strings.TrimSpace(part.Name)
		if seen[name] {
			return nil, 0, fmt.Errorf("duplicate_part")
		}
		role, err := normalizeImportPartRole(name, part.Role)
		if err != nil {
			return nil, 0, err
		}
		if part.SizeBytes < 0 {
			return nil, 0, fmt.Errorf("invalid_part_size")
		}
		if part.SizeBytes > 4<<30 {
			return nil, 0, fmt.Errorf("part_too_large")
		}
		if strings.TrimSpace(part.SHA256) == "" {
			return nil, 0, fmt.Errorf("checksum_required")
		}
		seen[name] = true
		if name == "metadata.zip" {
			hasMetadata = true
		}
		total += part.SizeBytes
		parts = append(parts, importUploadPartMetadata{Name: name, Role: role, SHA256: strings.ToLower(part.SHA256), SizeBytes: part.SizeBytes})
	}
	if !hasMetadata {
		parts = append([]importUploadPartMetadata{{
			Name:                  "metadata.zip",
			Role:                  "metadata",
			LegacyChecksumMissing: true,
		}}, parts...)
	}
	if len(parts) == 0 || len(parts) > maxParts {
		return nil, 0, fmt.Errorf("too_many_parts")
	}
	return parts, total, nil
}

func normalizeImportPartRole(name, role string) (string, error) {
	switch {
	case name == "metadata.zip":
		return "metadata", nil
	case multipartFilesPartNameRE.MatchString(name):
		return "files", nil
	default:
		return "", fmt.Errorf("invalid_part_name")
	}
}

func (h *Handler) DataImportMultipartPart(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()
	jobID := chi.URLParam(r, "jobID")
	partName := chi.URLParam(r, "partName")
	_, upload, partIndex, err := h.claimImportUploadPart(ctx, jobID, userID, partName)
	if err != nil {
		if errors.Is(err, gdprartifacts.ErrPreviousStore) {
			httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "upload_storage_changed"})
			return
		}
		if _, ok := errors.AsType[storagecleanup.Failure](err); ok {
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
			return
		}
		if errors.Is(err, errImportUploadExpired) {
			httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "upload_expired"})
			return
		}
		if errors.Is(err, errImportPartAlreadyHandled) || errors.Is(err, errImportPartInProgress) {
			httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "part_already_received"})
			return
		}
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	part := upload.Parts[partIndex]
	partMarked, lostClaim := false, false
	defer func() {
		if !partMarked {
			_ = h.clearImportUploadPartReceiving(context.WithoutCancel(ctx), jobID, userID, part.Name, part.ReceivingID)
		}
	}()
	role := gdprartifacts.RoleFilesZIP
	if part.Name == "metadata.zip" {
		role = gdprartifacts.RoleMetadataZIP
	}
	writer, err := h.ArtifactStore.CreateWriter(ctx, gdprartifacts.ObjectSpec{
		Kind:        "import",
		UserID:      userID,
		JobID:       jobID,
		Role:        role,
		Name:        part.Name,
		ContentType: "application/zip",
		ExpiresAt:   upload.ExpiresAt,
	})
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	maxPartBytes := int64(4 << 30)
	if part.SizeBytes > 0 {
		maxPartBytes = part.SizeBytes + 1
	}
	httputil.AcceptUpload(w, r)
	r.Body = http.MaxBytesReader(w, r.Body, maxPartBytes)
	if _, err := io.Copy(writer, h.renewImportUploadPart(ctx, r.Body, jobID, userID, partIndex, part.ReceivingID)); err != nil {
		_ = writer.Abort(context.WithoutCancel(ctx))
		if writeImportUploadEnded(w, err) {
			return
		}
		if isArtifactCapacityError(err) {
			httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
			return
		}
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "upload_failed"})
		return
	}
	ref, err := writer.Commit(ctx)
	if err != nil {
		_ = writer.Abort(context.WithoutCancel(ctx))
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer func() {
		// Whoever took over the part stores it in the same place.
		if partMarked || lostClaim {
			return
		}
		if err := h.ArtifactStore.Delete(context.WithoutCancel(ctx), ref); err != nil {
			slog.Warn("import part cleanup failed", "job_id", jobID, "reason", importdiag.LogReason(err))
		}
	}()
	if part.SHA256 != "" && !strings.EqualFold(part.SHA256, ref.SHA256) {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "checksum_mismatch"})
		return
	}
	if part.SizeBytes > 0 && ref.SizeBytes != part.SizeBytes {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "size_mismatch"})
		return
	}
	if part.SizeBytes == 0 && ref.SizeBytes > 0 {
		if err := h.growGDPRArtifactCapacity(ctx, jobID, userID, ref.SizeBytes); err != nil {
			if isArtifactCapacityError(err) {
				httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
				return
			}
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
			return
		}
	}
	now := time.Now().UTC()
	if err := h.markImportUploadPartReceived(ctx, jobID, userID, part.Name, part.ReceivingID, ref, now); err != nil {
		if lostClaim = writeImportUploadEnded(w, err); lostClaim {
			return
		}
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	partMarked = true
	_ = h.DB.LogAuthEventStrict(ctx, userID, "data_import_multipart_part_received", middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID, "part_name": part.Name})
	httputil.WriteJSONNoCache(w, http.StatusAccepted, map[string]any{"status": "received"})
}

// DataImportStatus handles GET /auth/data-import/{jobID} — returns import job status.
func (h *Handler) DataImportStatus(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	jobID := chi.URLParam(r, "jobID")

	var status string
	var errText *string
	var metadata []byte
	var progressCurrent, progressTotal int

	err := h.DB.Pool.QueryRow(r.Context(),
		`SELECT status, error, metadata, progress_current, progress_total
		 FROM background_jobs
		 WHERE id = $1 AND user_id = $2 AND job_type = 'data_import'`,
		jobID, userID).Scan(&status, &errText, &metadata, &progressCurrent, &progressTotal)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	resp := map[string]any{
		"job_id":           jobID,
		"status":           status,
		"progress_current": progressCurrent,
		"progress_total":   progressTotal,
	}

	if len(metadata) > 0 {
		var meta map[string]any
		if json.Unmarshal(metadata, &meta) == nil {
			if progress, ok := meta["import_progress"].(map[string]any); ok {
				maps.Copy(resp, progress)
			}
			if result, ok := meta["import_result"].(map[string]any); ok {
				maps.Copy(resp, result)
			}
			var envelope struct {
				ImportUpload importUploadMetadata `json:"import_upload"`
			}
			if json.Unmarshal(metadata, &envelope) == nil && envelope.ImportUpload.State != "" {
				parts := make([]map[string]any, 0, len(envelope.ImportUpload.Parts))
				for _, part := range envelope.ImportUpload.Parts {
					parts = append(parts, map[string]any{
						"name":                    part.Name,
						"role":                    part.Role,
						"sha256":                  part.SHA256,
						"size_bytes":              part.SizeBytes,
						"received":                part.Received,
						"legacy_checksum_missing": part.LegacyChecksumMissing,
					})
				}
				resp["import_upload"] = map[string]any{
					"state":                 envelope.ImportUpload.State,
					"expires_at":            envelope.ImportUpload.ExpiresAt,
					"expected_bytes":        envelope.ImportUpload.ExpectedBytes,
					"received_bytes":        envelope.ImportUpload.ReceivedBytes,
					"last_part_received_at": envelope.ImportUpload.LastPartReceivedAt,
					"parts":                 parts,
				}
			}
			for _, key := range []string{
				"phase", "phase_name", "phases_total",
				"table", "entities_imported", "entities_skipped", "entities_failed",
				"files_total", "files_imported", "bytes_imported",
				"phases_completed", "warnings", "message",
			} {
				if v, ok := meta[key]; ok {
					resp[key] = v
				}
			}
		}
	}

	if status == "failed" && errText != nil {
		resp["error"] = "import_failed"
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}
