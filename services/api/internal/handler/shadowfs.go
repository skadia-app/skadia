package handler

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// ShadowFSSettingsResponse is the GET response for shadow FS settings.
type ShadowFSSettingsResponse struct {
	Schema           string `json:"schema"`
	HotfolderPath    string `json:"hotfolder_path"`
	HotfolderEnabled bool   `json:"hotfolder_enabled"`
}

// ShadowFSSettingsRequest is the PUT request body for updating shadow FS settings.
type ShadowFSSettingsRequest struct {
	Schema           string `json:"schema"`
	HotfolderEnabled *bool  `json:"hotfolder_enabled,omitempty"`
}

// GetShadowFSSettingsCompat is a backward-compatibility shim for GET /settings/shadow-fs.
// It reads the activity schema from user_file_schemas (written by migration 000232) and
// returns it in the legacy ShadowFSSettingsResponse shape so existing clients continue to work.
// The route is deprecated; clients use GET /settings/file-schemas and
// GET /settings/hotfolder.
func (h *Handler) GetShadowFSSettingsCompat(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Fetch activity schema via ResolveUserSchema so that lockdown settings are honoured.
	renderer := shadowfs.NewSchemaRenderer()
	schema, err := shadowfs.ResolveUserSchema(r.Context(), h.DB.Pool, h.Settings, renderer, userID, "activity")
	if err != nil {
		slog.Warn("shadow-fs compat: resolve user schema failed, using built-in default", "error", err)
		schema = renderer.DefaultSchema("activity")
	}

	hotfolder, err := h.hotfolderSettings(r.Context(), userID)
	if httputil.HandleDBErr(w, r, err, "user not found") {
		return
	}
	resp := ShadowFSSettingsResponse{Schema: schema, HotfolderEnabled: hotfolder.HotfolderEnabled, HotfolderPath: hotfolder.HotfolderPath}
	if h.WatcherManager == nil && h.ShadowFSConfig != nil {
		resp.HotfolderPath = h.ShadowFSConfig.HotfolderPath
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// UpdateShadowFSSettingsCompat is a backward-compatibility shim for PUT /settings/shadow-fs.
// Schema changes are written directly to user_file_schemas for the "activity" file type.
// HotfolderEnabled is still managed via the users table (no ShadowFS equivalent).
// The route is deprecated; clients use PUT /settings/file-schemas/activity and
// PUT /settings/hotfolder.
func (h *Handler) UpdateShadowFSSettingsCompat(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	req, ok := httputil.DecodeJSON[ShadowFSSettingsRequest](w, r)
	if !ok {
		return
	}

	// Lockdown gate — consistent with UpdateFileSchema (spec 2026-04-24 §4/§7).
	// Only enforced if a schema write is actually requested; hotfolder-only toggles
	// remain permitted when admin has locked schema edits.
	if req.Schema != "" {
		if h.Settings == nil || h.Settings.Get("library.user_can_edit_schemas").Value != "true" {
			httputil.WriteError(w, http.StatusForbidden, "Forbidden",
				"file schemas are managed by administrator", r.URL.Path)
			return
		}
		// PII gate — reject schemas embedding personal data into file paths.
		if piiKey := shadowfs.ContainsPIIVariable(req.Schema); piiKey != "" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
				fmt.Sprintf("schema must not contain PII variable {%s}", piiKey), r.URL.Path)
			return
		}
	}

	// Validate schema before persisting.
	if req.Schema != "" {
		renderer := shadowfs.NewSchemaRenderer()
		if _, err := renderer.ValidateSchema("activity", req.Schema); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
	}

	if h.saveUserFileSettings(w, r, userID, req.HotfolderEnabled, req.Schema) {
		h.GetShadowFSSettingsCompat(w, r)
	}
}

// GetShadowFSSettings is a deleted legacy handler.
// Callers should use GetShadowFSSettingsCompat instead (reads from user_file_schemas).
// This stub remains so existing route wiring does not break at compile time.
func (h *Handler) GetShadowFSSettings(w http.ResponseWriter, r *http.Request) {
	h.GetShadowFSSettingsCompat(w, r)
}

// UpdateShadowFSSettings is a deleted legacy handler.
// Callers should use UpdateShadowFSSettingsCompat instead (writes to user_file_schemas).
// This stub remains so existing route wiring does not break at compile time.
func (h *Handler) UpdateShadowFSSettings(w http.ResponseWriter, r *http.Request) {
	h.UpdateShadowFSSettingsCompat(w, r)
}

// PreviewRename is a deleted legacy handler.
// File renaming is now managed entirely through the FileStore/ShadowFS layer.
func (h *Handler) PreviewRename(w http.ResponseWriter, r *http.Request) {
	slog.Warn("deprecated endpoint called",
		"endpoint", "POST /settings/shadow-fs/preview-rename",
		"replacement", "POST /settings/file-schemas/preview-rename")
	_, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, []struct{}{})
}

// ExecuteRename is a deleted legacy handler.
// File renaming is now managed entirely through the FileStore/ShadowFS layer.
func (h *Handler) ExecuteRename(w http.ResponseWriter, r *http.Request) {
	slog.Warn("deprecated endpoint called",
		"endpoint", "POST /settings/shadow-fs/execute-rename",
		"replacement", "POST /settings/file-schemas/execute-rename")
	_, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"succeeded": 0, "failed": 0})
}
