package handler

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// ServeMedia proxies authenticated media requests to storage.
// GET /api/v1/media/{bucket}/{key...}
// Used for tag cover images, custom map marker images, and other user-uploaded media.
// Prefers ShadowFS (user_files lookup) and falls back to direct S3 for pre-migration files.
// Access is restricted to skadia-media bucket with key-prefix ownership validation.
func (h *Handler) ServeMedia(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	bucket := chi.URLParam(r, "bucket")
	// chi wildcard (*) captures the rest of the path including slashes
	key := chi.URLParam(r, "*")
	key = strings.TrimPrefix(key, "/")

	if bucket == "" || key == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing bucket or key", r.URL.Path)
		return
	}

	// Restrict to skadia-media bucket and validate key against an explicit allowlist of
	// known path prefixes that include the userID.
	// S3 key patterns: "{userID}/...", "tag-covers/{userID}/...", "gear/{userID}/...",
	// "marker-images/{userID}/...", "activity-photos/{userID}/..."
	if bucket != "skadia-media" {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "access denied", r.URL.Path)
		return
	}
	allowedPrefixes := []string{
		userID + "/",
		"tag-covers/" + userID + "/",
		"gear/" + userID + "/",
		"marker-images/" + userID + "/",
		"activity-photos/" + userID + "/",
		"media-temp/" + userID + "/",
	}
	hasAccess := false
	for _, prefix := range allowedPrefixes {
		if strings.HasPrefix(key, prefix) {
			hasAccess = true
			break
		}
	}
	if !hasAccess {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "access denied", r.URL.Path)
		return
	}

	// ShadowFS path (preferred): look up file_id by matching the S3 key as storage_path.
	// This lookup works once migration 000232 has been applied and files have been migrated
	// to user_files. Falls through to the legacy S3 path for pre-migration files.
	if h.ShadowFS != nil {
		var fileID string
		_ = h.DB.Pool.QueryRow(r.Context(),
			`SELECT id::text FROM user_files WHERE user_id = $1 AND storage_path = $2 AND status = 'active' LIMIT 1`,
			userID, key,
		).Scan(&fileID)
		if fileID != "" {
			resolved, resolveErr := h.ShadowFS.Resolve(r.Context(), userID, fileID)
			if resolveErr == nil {
				serveResolvedFile(w, r, resolved)
				return
			}
			slog.Warn("media proxy: ShadowFS.Resolve failed, falling back to S3",
				"file_id", fileID, "key", key, "error", resolveErr)
		}
	}

	// No ShadowFS record found — file not available.
	httputil.WriteError(w, http.StatusNotFound, "Not Found", "media not found", r.URL.Path)
}

// ServeFile serves a file from the ShadowFS.
// GET /api/v1/files/{fileID}
//
// Unlike serveResolvedFile (used for photos/media), this handler intentionally
// proxies sensitive application/* types (FIT, GPX, PDF) server-side so the
// presigned S3 URL is never exposed to the browser.
func (h *Handler) ServeFile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "file storage not configured", r.URL.Path)
		return
	}

	fileID := chi.URLParam(r, "fileID")
	if fileID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "fileID required", r.URL.Path)
		return
	}

	resolved, err := h.ShadowFS.Resolve(r.Context(), userID, fileID)
	if err != nil {
		slog.Error("file serve failed", "file_id", fileID, "error", err)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "file not found", r.URL.Path)
		return
	}

	// Delegate to the shared helper which handles local vs. S3 uniformly.
	// ServeFile is called for all file types; the helper shows allowlisted
	// passive types (PDF, raster images, videos) inline and sends everything
	// else as an application/octet-stream attachment.
	serveResolvedFile(w, r, resolved)
}
