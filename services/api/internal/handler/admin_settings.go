package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

var testEmailCooldown = 60 * time.Second

const activityStreamsCompressionSQL = `ALTER TABLE activity_streams SET (
	timescaledb.compress,
	timescaledb.compress_segmentby = 'activity_id',
	timescaledb.compress_orderby = 'time DESC'
)`

const activityStreamsDecompressionSQL = `SELECT decompress_chunk($1::regclass, if_compressed => true)`

func consumeTestEmailCooldown(ctx context.Context, h *Handler, adminID string) (int, bool) {
	if h == nil || h.DB == nil {
		return 0, true
	}
	key := "admin_test_email:" + adminID
	var userID any
	if parsed, err := uuid.Parse(adminID); err == nil {
		userID = parsed
	}
	seconds := int(testEmailCooldown.Seconds())
	var sentAt time.Time
	err := h.DB.Pool.QueryRow(ctx,
		`INSERT INTO email_rate_limits (key, user_id, sent_at)
		 VALUES ($1, $3, now())
		 ON CONFLICT (key) DO UPDATE
		   SET sent_at = EXCLUDED.sent_at,
		       user_id = COALESCE(EXCLUDED.user_id, email_rate_limits.user_id)
		 WHERE email_rate_limits.sent_at <= now() - make_interval(secs => $2)
		 RETURNING sent_at`,
		key, seconds, userID,
	).Scan(&sentAt)
	if err == nil {
		return 0, true
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("admin test email cooldown failed open", "admin_id", adminID, "error", err)
		return 0, true
	}
	if err := h.DB.Pool.QueryRow(ctx, `SELECT sent_at FROM email_rate_limits WHERE key = $1`, key).Scan(&sentAt); err != nil {
		slog.Warn("admin test email cooldown read failed open", "admin_id", adminID, "error", err)
		return 0, true
	}
	remaining := testEmailCooldown - time.Since(sentAt)
	if remaining < 0 {
		return 0, true
	}
	return int(remaining.Seconds()), false
}

// AdminGetSettings handles GET /api/v1/admin/settings.
// Returns all settings grouped by category; encrypted values are masked as "***".
// Also includes a "_meta" envelope with read-only server-side context that is
// env-only (not settable via PUT /settings).
func (h *Handler) AdminGetSettings(w http.ResponseWriter, r *http.Request) {
	all := h.Settings.GetAll()

	// Mask encrypted values: replace plaintext with "***" for the API response,
	// but preserve empty secrets so unauthenticated SMTP relays don't look as if
	// they had a password configured.
	for group, keys := range all {
		for key, cs := range keys {
			if cs.Encrypted {
				cs.HasValue = cs.Value != ""
				if cs.HasValue {
					cs.Value = "***"
				}
				all[group][key] = cs
			}
		}
	}

	// Attach read-only server metadata so the frontend can make decisions
	// (e.g. disable Library Sync toggles when storage backend is S3).
	storageBackend := "local"
	if h.Config != nil && h.Config.StorageBackend != "" {
		storageBackend = h.Config.StorageBackend
	}

	resp := map[string]any{}
	for k, v := range all {
		resp[k] = v
	}
	resp["_meta"] = map[string]string{
		"storage_backend":             storageBackend,
		"oauth_encryption_configured": strconv.FormatBool(h.Config != nil && h.Config.OAuthEncryptionKey != ""),
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}

// AdminPutSettings handles PUT /api/v1/admin/settings.
// Accepts a map[string]*string where nil = delete (revert to default) and "***" = no change.
func (h *Handler) AdminPutSettings(w http.ResponseWriter, r *http.Request) {
	var updates map[string]*string
	if err := json.NewDecoder(r.Body).Decode(&updates); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	adminID := middleware.GetUserID(r.Context())

	// Bug 2 fix: capture before-values for audit trail before any mutation.
	beforeValues := make(map[string]string, len(updates))
	for key := range updates {
		beforeValues[key] = h.Settings.Get(key).Value
	}

	// Bug 3 fix: extract timescale.compression before Put() — it must not be
	// persisted by Put() itself; the background job writes it after success.
	var compressionChange *string
	if v, ok := updates["timescale.compression"]; ok {
		compressionChange = v
		delete(updates, "timescale.compression")
	}

	// F25: Skip compression job when the value is not actually changing.
	if compressionChange != nil {
		currentCompression := h.Settings.Get("timescale.compression").Value
		newVal := ""
		if compressionChange != nil {
			newVal = *compressionChange
		}
		if newVal == currentCompression {
			compressionChange = nil // no change — skip background job
		}
	}

	changed, err := h.Settings.Put(r.Context(), updates, adminID)
	if err != nil {
		// Validation/policy errors (unknown key, locked field, cross-field constraint,
		// value format) are wrapped with settings.ErrValidation and map to HTTP 400.
		// DB/crypto errors are internal — return 500 with a generic message.
		if errors.Is(err, settings.ErrValidation) {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		slog.Error("admin put settings failed", "error", err, "admin_id", adminID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// React to runtime-significant setting changes.

	// Hotfolder mode change.
	if newMode, ok := changed["hotfolder.mode"]; ok {
		switch newMode {
		case "disabled":
			if h.WatcherManager != nil {
				h.WatcherManager.StopAll()
			}
		case "self-service", "admin-only":
			// Re-enable watchers for all users that have hotfolder_enabled=true.
			if h.WatcherManager != nil {
				go h.restartHotfolderWatchers()
			}
		}
	}

	// Library sync toggle.
	if newVal, ok := changed["library.sync_enabled"]; ok {
		if newVal == "true" {
			slog.Info("library sync enabled via admin settings")
			// TODO: start library watcher if available
		} else {
			slog.Info("library sync disabled via admin settings")
			// TODO: stop library watcher if available
		}
	}

	// TimescaleDB compression toggle — run as background job.
	// The key is NOT written by Put(); the job writes it after successful completion.
	if compressionChange != nil {
		newVal := *compressionChange
		jobID, err := h.DB.InsertBackgroundJob(r.Context(), adminID, "compression_toggle", nil, nil, 0)
		if err == nil {
			shutdown.Go(jobID, func(_ context.Context) {
				if newVal == "true" {
					h.enableCompression(jobID)
				} else {
					h.disableCompression(jobID)
				}
			})
		}
		// Include the key in changedKeys for the audit log.
		changed["timescale.compression"] = newVal
	}

	// Build the changed keys list for the audit log.
	// For encrypted fields, log only the key name (never the value).
	changedKeys := make([]string, 0, len(changed))
	for key := range changed {
		changedKeys = append(changedKeys, key)
	}

	// Audit log: record changed keys with before/after values for non-encrypted keys.
	meta := map[string]string{
		"changed_keys": strings.Join(changedKeys, ","),
	}
	for _, key := range changedKeys {
		def, ok := settings.KeysByKey[key]
		if ok && !def.Encrypted {
			meta["before_"+key] = beforeValues[key]
			meta["after_"+key] = changed[key]
		}
	}
	go h.DB.LogAuthEvent(r.Context(), adminID, "admin_settings_update",
		middleware.ClientIP(r), r.UserAgent(), meta)

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{
		"status":  "settings_updated",
		"changed": changedKeys,
	})
}

// AdminReloadSettings handles POST /api/v1/admin/settings/reload.
// Forces a cache reload from the database (useful when DB was modified externally).
func (h *Handler) AdminReloadSettings(w http.ResponseWriter, r *http.Request) {
	if err := h.Settings.Reload(r.Context()); err != nil {
		slog.Error("admin reload settings failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "cache_reloaded"})
}

// AdminTestEmail handles POST /api/v1/admin/settings/test-email.
// Sends a test email to the requesting admin to verify SMTP configuration.
// Rate-limited to 1 request per minute per admin to prevent SMTP flooding.
func (h *Handler) AdminTestEmail(w http.ResponseWriter, r *http.Request) {
	if !h.Mailer.IsConfigured() {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "smtp_not_configured"})
		return
	}

	adminID := middleware.GetUserID(r.Context())

	// Per-admin cooldown.
	if remaining, ok := consumeTestEmailCooldown(r.Context(), h, adminID); !ok {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]any{
			"error":       "rate_limited",
			"retry_after": remaining,
		})
		return
	}

	admin, err := h.DB.GetUserByID(r.Context(), adminID)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if admin.Email == nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "admin_has_no_email"})
		return
	}

	if err := h.Mailer.SendTestEmail(*admin.Email, auth.ResolveEmailLocale(admin.Locale), admin.Username); err != nil {
		slog.Error("admin test email failed", "error", err, "admin_id", adminID)
		httputil.WriteJSONNoCache(w, http.StatusBadGateway, map[string]string{"error": "smtp_send_failed"})
		return
	}

	go h.DB.LogAuthEvent(r.Context(), adminID, "admin_test_email",
		middleware.ClientIP(r), r.UserAgent(), nil)
	slog.Info("admin test email sent", "admin_id", adminID, "to", *admin.Email)
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "test_email_sent"})
}

// restartHotfolderWatchers re-enables per-user hotfolder watchers for all users
// that have hotfolder_enabled=true in the database. Called when the hotfolder mode
// changes from "disabled" to "self-service" or "admin-only".
func (h *Handler) restartHotfolderWatchers() {
	rows, err := h.DB.Pool.Query(context.Background(),
		`SELECT id FROM users WHERE hotfolder_enabled = true AND is_active = true AND deleted_at IS NULL`)
	if err != nil {
		slog.Error("restartHotfolderWatchers: query failed", "error", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err == nil {
			if err := h.WatcherManager.EnableUser(userID, true); err != nil {
				slog.Warn("restartHotfolderWatchers: enable failed", "user_id", userID, "error", err)
			}
		}
	}
}

// enableCompression runs as a background job to enable TimescaleDB compression on
// activity_streams with a 7-day compression policy.
func (h *Handler) enableCompression(jobID string) {
	ctx := context.Background()
	_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, "enabling compression")

	_, err := h.DB.Pool.Exec(ctx, activityStreamsCompressionSQL)
	if err != nil {
		slog.Error("enableCompression: ALTER TABLE failed", "error", err)
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		return
	}

	_, err = h.DB.Pool.Exec(ctx, `SELECT add_compression_policy('activity_streams', INTERVAL '7 days', if_not_exists => true)`)
	if err != nil {
		slog.Error("enableCompression: add_compression_policy failed", "error", err)
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		return
	}

	// F28: actor="system" — adminID is intentionally empty so updated_by is NULL (system-initiated).
	if _, err := h.Settings.Put(ctx, map[string]*string{"timescale.compression": strPtr("true")}, ""); err != nil {
		slog.Error("enableCompression: settings update failed", "error", err)
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		return
	}

	slog.Info("compression enabled successfully", "actor", "system", "job_id", jobID)
	_ = h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
}

// disableCompression runs as a background job to remove the TimescaleDB compression
// policy and decompress all existing chunks on activity_streams.
func (h *Handler) disableCompression(jobID string) {
	ctx := context.Background()
	_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, "removing compression policy")

	if _, err := h.DB.Pool.Exec(ctx, `SELECT remove_compression_policy('activity_streams', if_exists => true)`); err != nil {
		slog.Error("disableCompression: remove_compression_policy failed", "error", err)
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		return
	}

	_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, "decompressing chunks")

	rows, err := h.DB.Pool.Query(ctx, `SELECT show_chunks('activity_streams', older_than => INTERVAL '0 seconds')`)
	if err != nil {
		slog.Error("disableCompression: show_chunks failed", "error", err)
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		return
	}
	defer rows.Close()

	for rows.Next() {
		var chunkName string
		if err := rows.Scan(&chunkName); err != nil {
			slog.Error("disableCompression: scan chunk failed", "error", err)
			_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
			return
		}
		if _, err := h.DB.Pool.Exec(ctx, activityStreamsDecompressionSQL, chunkName); err != nil {
			slog.Error("disableCompression: decompress_chunk failed", "chunk", chunkName, "error", err)
			_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
			return
		}
	}
	if err := rows.Err(); err != nil {
		slog.Error("disableCompression: chunk rows failed", "error", err)
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		return
	}

	// F28: actor="system" — adminID is intentionally empty so updated_by is NULL (system-initiated).
	if _, err := h.Settings.Put(ctx, map[string]*string{"timescale.compression": strPtr("false")}, ""); err != nil {
		slog.Error("disableCompression: settings update failed", "error", err)
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, err.Error())
		return
	}

	slog.Info("compression disabled successfully", "actor", "system", "job_id", jobID)
	_ = h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
}

// strPtr returns a pointer to a copy of s. Used for settings Put calls.
func strPtr(s string) *string { return &s }

// AdminToggleUserHotfolder handles POST /api/v1/admin/users/{id}/hotfolder.
// Enables or disables the per-user hotfolder watcher.
// Request body: {"enabled": true|false}
func (h *Handler) AdminToggleUserHotfolder(w http.ResponseWriter, r *http.Request) {
	targetID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(targetID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_user_id"})
		return
	}

	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	// Verify the global hotfolder mode allows per-user hotfolders.
	if h.Settings.Get("hotfolder.mode").Value == "disabled" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "hotfolder_disabled"})
		return
	}

	// F11: Verify hotfolder path is configured — otherwise EnableUser would fail silently.
	if os.Getenv("HOTFOLDER_PATH") == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "hotfolder_path_not_configured"})
		return
	}

	// F7: WatcherManager must be available before we commit a DB change the
	// watcher daemon cannot honour. Fail loudly instead of a silent no-op.
	if h.WatcherManager == nil {
		slog.Error("admin toggle hotfolder: WatcherManager not configured")
		httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "hotfolder_unavailable"})
		return
	}

	ctx := r.Context()

	// Verify the user exists and is not soft-deleted.
	var exists bool
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 AND deleted_at IS NULL)`,
		targetID).Scan(&exists); err != nil {
		slog.Error("admin toggle hotfolder: existence check failed", "user_id", targetID, "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !exists {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "user_not_found"})
		return
	}

	currentEnabled, err := h.DB.GetUserHotfolderEnabled(ctx, targetID)
	if err != nil {
		slog.Error("admin toggle hotfolder: get current state failed", "user_id", targetID, "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	if err := h.DB.UpdateUserHotfolderEnabled(ctx, targetID, req.Enabled); err != nil {
		slog.Error("admin toggle hotfolder: update failed", "user_id", targetID, "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	if h.WatcherManager != nil && req.Enabled != currentEnabled {
		// F6: Re-check mode after DB update to avoid race with AdminPutSettings("hotfolder.mode"="disabled").
		currentMode := h.Settings.Get("hotfolder.mode").Value
		if currentMode == "disabled" {
			slog.Warn("admin toggle hotfolder: mode disabled concurrently, skipping watcher start", "user_id", targetID)
		} else if req.Enabled {
			if err := h.WatcherManager.EnableUser(targetID, true); err != nil {
				slog.Warn("admin toggle hotfolder: enable watcher failed", "user_id", targetID, "error", err)
			}
		} else {
			h.WatcherManager.DisableUser(targetID)
		}
	}

	adminID := middleware.GetUserID(ctx)
	go h.DB.LogAuthEvent(ctx, adminID, "admin_toggle_hotfolder",
		middleware.ClientIP(r), r.UserAgent(),
		map[string]string{"target_user_id": targetID, "enabled": strconv.FormatBool(req.Enabled)})

	slog.Info("admin toggled user hotfolder", "user_id", targetID, "enabled", req.Enabled, "admin_id", adminID)
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"enabled": req.Enabled,
	})
}
