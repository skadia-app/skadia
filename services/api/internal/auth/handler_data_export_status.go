package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func dataExportExpiresAt(updatedAt time.Time) time.Time {
	return updatedAt.Add(dataExportDownloadTTL)
}

func dataExportDownloadExpired(now, updatedAt time.Time) bool {
	return !now.Before(dataExportExpiresAt(updatedAt))
}

// DataExportLatest handles GET /auth/data-export/latest — returns the latest export job for the current user.
func (h *Handler) DataExportLatest(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	var jobID, status, startedAt string
	var updatedAt time.Time
	var errText *string
	var metadata []byte

	err := h.DB.Pool.QueryRow(r.Context(),
		`SELECT id::text, status, started_at::text, COALESCE(updated_at, started_at), error, COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE user_id = $1 AND job_type = 'gdpr_export'
		   AND (
		     status IN ('queued', 'running')
		     OR COALESCE(updated_at, started_at) > NOW() - INTERVAL '25 hours'
		   )
		 ORDER BY started_at DESC
		 LIMIT 1`,
		userID).Scan(&jobID, &status, &startedAt, &updatedAt, &errText, &metadata)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err != nil {
		slog.Error("gdpr export latest: query failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	metadata, unavailableReason := h.reconcileExportArtifactForStatus(r.Context(), jobID, userID, metadata)
	resp := buildDataExportStatusResponse(jobID, status, updatedAt, errText, metadata, time.Now())
	if unavailableReason == "artifact_backend_unavailable" {
		stripDataExportDownloadSessionFields(resp)
		resp["unavailable_reason"] = unavailableReason
	}
	resp["started_at"] = startedAt
	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}

// DataExportStatus handles GET /auth/data-export/{jobID} — returns export job status.
func (h *Handler) DataExportStatus(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	jobID := chi.URLParam(r, "jobID")

	var status, startedAt string
	var updatedAt time.Time
	var errText *string
	var metadata []byte

	err := h.DB.Pool.QueryRow(r.Context(),
		`SELECT status, started_at::text, COALESCE(updated_at, started_at), error, COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'`,
		jobID, userID).Scan(&status, &startedAt, &updatedAt, &errText, &metadata)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	metadata, unavailableReason := h.reconcileExportArtifactForStatus(r.Context(), jobID, userID, metadata)
	resp := buildDataExportStatusResponse(jobID, status, updatedAt, errText, metadata, time.Now())
	if unavailableReason == "artifact_backend_unavailable" {
		stripDataExportDownloadSessionFields(resp)
		resp["unavailable_reason"] = unavailableReason
	}
	resp["started_at"] = startedAt
	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}

func buildDataExportStatusResponse(
	jobID, status string,
	updatedAt time.Time,
	errText *string,
	metadata []byte,
	now time.Time,
) map[string]any {
	resp := map[string]any{
		"job_id":     jobID,
		"status":     status,
		"updated_at": updatedAt.Format(time.RFC3339),
	}

	// Surface metadata for both completed AND failed (partial-export) jobs.
	// A failed job may still have a downloadable ZIP for debugging — the
	// `partial: true` flag tells the frontend to warn the user.
	if (status == "completed" || status == "failed") && len(metadata) > 0 {
		if jobMeta, err := gdprartifacts.DecodeJobMetadata(metadata); err == nil && jobMeta.Artifact != nil {
			var rawMeta map[string]json.RawMessage
			_ = json.Unmarshal(metadata, &rawMeta)
			artifactMissing := len(rawMeta["artifact_missing_at"]) > 0

			artifact := jobMeta.Artifact
			resp["artifact_format"] = string(artifact.Format)
			resp["expires_at"] = artifact.ExpiresAt.Format(time.RFC3339)
			if len(artifact.Objects) > 0 {
				resp["sha256"] = artifact.Objects[0].SHA256
				resp["size_bytes"] = artifact.Objects[0].SizeBytes
			}
			if now.Before(artifact.ExpiresAt) && !artifactMissing {
				switch artifact.Format {
				case gdprartifacts.ArtifactFormatSingleZIP:
					resp["download_session_url"] = fmt.Sprintf("/api/v1/auth/data-export/%s/download-session", jobID)
				case gdprartifacts.ArtifactFormatMultipart:
					resp["manifest_download_session_url"] = fmt.Sprintf("/api/v1/auth/data-export/%s/download-session", jobID)
					parts := make([]map[string]any, 0, len(artifact.Objects))
					for _, ref := range artifact.Objects {
						parts = append(parts, map[string]any{
							"name":                 ref.Name,
							"role":                 ref.Role,
							"download_session_url": fmt.Sprintf("/api/v1/auth/data-export/%s/download-session", jobID),
							"sha256":               ref.SHA256,
							"size_bytes":           ref.SizeBytes,
							"web_import_supported": ref.Role != gdprartifacts.RoleFilesZIP || ref.SizeBytes <= 4<<30,
						})
					}
					resp["parts"] = parts
				}
				if status == "failed" {
					resp["partial"] = true
				}
			} else if artifactMissing {
				resp["unavailable_reason"] = "artifact_missing"
			}
			if raw := rawMeta["incomplete_tables"]; len(raw) > 0 {
				var incompleteTables []string
				if json.Unmarshal(raw, &incompleteTables) == nil {
					resp["incomplete_tables"] = incompleteTables
				}
			}
			return resp
		}

		var meta map[string]any
		if json.Unmarshal(metadata, &meta) == nil {
			if v, ok := meta["sha256"]; ok {
				resp["sha256"] = v
			}
			if v, ok := meta["size_bytes"]; ok {
				resp["size_bytes"] = v
			}
			if filePath, ok := meta["file_path"].(string); ok && filePath != "" {
				expiresAt := dataExportExpiresAt(updatedAt)
				resp["expires_at"] = expiresAt.Format(time.RFC3339)
				if !dataExportDownloadExpired(now, updatedAt) {
					resp["download_url"] = fmt.Sprintf("/api/v1/auth/data-export/%s/download", jobID)
					if status == "failed" {
						resp["partial"] = true
					}
				}
			}
			if v, ok := meta["incomplete_tables"]; ok {
				resp["incomplete_tables"] = v
			}
		}
	}

	if status == "failed" && errText != nil {
		// Don't leak internal SQL/error details, but distinguish between
		// stale-pod failures and real export failures so the frontend can
		// pick the right user-facing message.
		resp["error"] = "export_failed"
	}

	return resp
}

func stripDataExportDownloadSessionFields(resp map[string]any) {
	delete(resp, "download_session_url")
	delete(resp, "manifest_download_session_url")
	if parts, ok := resp["parts"].([]map[string]any); ok {
		for _, part := range parts {
			delete(part, "download_session_url")
		}
	}
}
