package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

// isValidExportPath validates that a file path from DB metadata points to
// a legitimate export temp file. Defense-in-depth against DB manipulation.
func isValidExportPath(path string) bool {
	cleaned := filepath.Clean(path)
	return strings.HasPrefix(cleaned, os.TempDir()) && strings.Contains(filepath.Base(cleaned), "skadia-export-")
}

func clearDataExportFilePath(ctx context.Context, pool *pgxpool.Pool, jobID string) {
	if _, err := pool.Exec(ctx,
		`UPDATE background_jobs SET metadata = metadata - 'file_path' WHERE id = $1`, jobID); err != nil {
		slog.Warn("gdpr export cleanup: clear file_path failed", "job_id", jobID, "error", err)
	}
}

func (h *Handler) DataExportDownloadManifest(w http.ResponseWriter, r *http.Request) {
	h.streamDataExportArtifact(w, r, "manifest.json")
}

func (h *Handler) DataExportDownloadPart(w http.ResponseWriter, r *http.Request) {
	h.streamDataExportArtifact(w, r, chi.URLParam(r, "partName"))
}

func (h *Handler) streamDataExportArtifact(w http.ResponseWriter, r *http.Request, objectName string) {
	jobID := chi.URLParam(r, "jobID")
	sessionID := r.URL.Query().Get("session_id")
	cookie, err := r.Cookie(dataExportDownloadSessionCookie)
	if err != nil || sessionID == "" || objectName == "" {
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "download_session_invalid"})
		return
	}
	ref, _, status, errorCode := h.resolveDataExportDownloadSession(r.Context(), jobID, sessionID, cookie.Value, objectName, false)
	if status != http.StatusOK {
		httputil.WriteJSONNoCache(w, status, map[string]string{"error": errorCode})
		return
	}
	rangeSpec, statusCode, err := parseRangeHeader(r.Header.Get("Range"))
	if err != nil {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", ref.SizeBytes))
		httputil.WriteJSONNoCache(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": "invalid_range"})
		return
	}
	contentRange := ""
	if rangeSpec != nil {
		start := int64(0)
		if rangeSpec.Start != nil {
			start = *rangeSpec.Start
		}
		if start >= ref.SizeBytes {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", ref.SizeBytes))
			httputil.WriteJSONNoCache(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": "invalid_range"})
			return
		}
		end := ref.SizeBytes - 1
		if rangeSpec.End != nil && *rangeSpec.End < end {
			end = *rangeSpec.End
		}
		rangeSpec.End = &end
		contentRange = fmt.Sprintf("bytes %d-%d/%d", start, end, ref.SizeBytes)
	}
	reader, err := h.ArtifactStore.Open(r.Context(), ref, rangeSpec)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "artifact_unavailable"})
		return
	}
	defer reader.Close()
	confirmedRef, clearCookie, status, errorCode := h.consumeDataExportDownloadSession(r.Context(), jobID, sessionID, cookie.Value, objectName)
	if status != http.StatusOK {
		httputil.WriteJSONNoCache(w, status, map[string]string{"error": errorCode})
		return
	}
	ref = confirmedRef

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", defaultDownloadContentType(ref.ContentType))
	w.Header().Set("Content-Disposition", storedfile.ContentDisposition("attachment", sanitizeDownloadFilename(ref.Name)))
	w.Header().Set("X-Checksum-SHA256", ref.SHA256)
	if contentRange != "" {
		w.Header().Set("Content-Range", contentRange)
	}
	if clearCookie {
		http.SetCookie(w, &http.Cookie{
			Name:     dataExportDownloadSessionCookie,
			Value:    "",
			Path:     "/api/v1/downloads/gdpr/data-export/",
			Expires:  time.Unix(0, 0),
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   h.isHTTPS || isRequestHTTPS(r),
		})
	}
	if reader.Size() >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(reader.Size(), 10))
	}
	if statusCode != 0 {
		w.WriteHeader(statusCode)
	}
	if _, err := io.Copy(w, reader); err != nil {
		slog.Warn("gdpr export download stream failed", "job_id", jobID, "object", objectName, "error", err)
		return
	}
	go h.DB.LogAuthEvent(h.shutdownCtx, ref.UserID, "data_export_download_started",
		middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID, "part_name": objectName})
}

func parseRangeHeader(header string) (*gdprartifacts.RangeSpec, int, error) {
	if header == "" {
		return nil, 0, nil
	}
	if !strings.HasPrefix(header, "bytes=") {
		return nil, 0, fmt.Errorf("unsupported range")
	}
	bounds := strings.TrimPrefix(header, "bytes=")
	startText, endText, ok := strings.Cut(bounds, "-")
	if !ok || startText == "" {
		return nil, 0, fmt.Errorf("invalid range")
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil || start < 0 {
		return nil, 0, fmt.Errorf("invalid range start")
	}
	spec := &gdprartifacts.RangeSpec{Start: &start}
	if endText != "" {
		end, err := strconv.ParseInt(endText, 10, 64)
		if err != nil || end < start {
			return nil, 0, fmt.Errorf("invalid range end")
		}
		spec.End = &end
	}
	return spec, http.StatusPartialContent, nil
}

func defaultDownloadContentType(contentType string) string {
	if contentType == "" {
		return "application/octet-stream"
	}
	return contentType
}

func sanitizeDownloadFilename(name string) string {
	name = strings.ReplaceAll(name, `"`, "")
	name = filepath.Base(name)
	if name == "." || name == "/" || name == "" {
		return "download.bin"
	}
	return name
}

// DataExportDownload handles GET /auth/data-export/{jobID}/download — streams the export ZIP.
func (h *Handler) DataExportDownload(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	jobID := chi.URLParam(r, "jobID")
	ctx := r.Context()

	// Rate-limit: max 5 downloads per hour.
	var dlCount int
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM auth_audit_log
		 WHERE user_id = $1::uuid AND event_type = 'data_export_download' AND created_at > NOW() - INTERVAL '1 hour'`,
		userID).Scan(&dlCount); err != nil {
		slog.Error("gdpr export download: rate limit query failed", "error", err)
	}
	if dlCount >= 5 {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "download_rate_limit"})
		return
	}

	var status string
	var updatedAt time.Time
	var metadata []byte
	err := h.DB.Pool.QueryRow(ctx,
		`SELECT status, COALESCE(updated_at, started_at), COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'`,
		jobID, userID).Scan(&status, &updatedAt, &metadata)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	// Allow downloading partial-export ZIPs from failed jobs, too — they are
	// useful for debugging "why is my export incomplete?". The DataExportStatus
	// response sets `partial: true` for these so the UI can warn the user.
	if status != "completed" && status != "failed" {
		httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "not_completed"})
		return
	}

	var meta map[string]any
	if err := json.Unmarshal(metadata, &meta); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "invalid_metadata"})
		return
	}

	filePath, _ := meta["file_path"].(string)
	if filePath == "" || !isValidExportPath(filePath) {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	if dataExportDownloadExpired(time.Now(), updatedAt) {
		os.Remove(filePath)
		clearDataExportFilePath(ctx, h.DB.Pool, jobID)
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "file_expired"})
		return
	}

	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "file_expired"})
		return
	}

	checksum, _ := meta["sha256"].(string)

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		storedfile.ContentDisposition("attachment", "skadia-export-"+time.Now().Format("2006-01-02")+".zip"))
	if checksum != "" {
		w.Header().Set("X-Checksum-SHA256", checksum)
	}

	http.ServeFile(w, r, filePath)

	go h.DB.LogAuthEvent(h.shutdownCtx, userID, "data_export_download",
		middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID})
}
