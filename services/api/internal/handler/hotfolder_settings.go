package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

type hotfolderSettings struct {
	HotfolderEnabled bool   `json:"hotfolder_enabled"`
	HotfolderPath    string `json:"hotfolder_path"`
	HotfolderActive  bool   `json:"hotfolder_active"`
	CanEdit          bool   `json:"can_edit"`
}

func (h *Handler) hotfolderSettings(ctx context.Context, userID string) (hotfolderSettings, error) {
	var result hotfolderSettings
	enabled, err := h.DB.GetUserHotfolderEnabled(ctx, userID)
	if err != nil {
		return result, err
	}
	result.HotfolderEnabled = enabled
	if h.WatcherManager != nil {
		result.HotfolderPath, err = h.WatcherManager.UserPath(userID)
		if err != nil {
			return result, err
		}
		mode, err := h.Settings.HotfolderMode(ctx)
		if err != nil {
			return result, err
		}
		result.CanEdit = mode == "self-service"
		result.HotfolderActive = mode != "disabled" && h.WatcherManager.IsWatching(userID)
	}
	return result, err
}

func (h *Handler) GetHotfolderSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	result, err := h.hotfolderSettings(r.Context(), userID)
	if httputil.HandleDBErr(w, r, err, "user not found") {
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, result)
}

func (h *Handler) UpdateHotfolderSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	req, ok := httputil.DecodeJSON[struct {
		Enabled *bool `json:"hotfolder_enabled"`
	}](w, r)
	if !ok {
		return
	}
	if req.Enabled == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "hotfolder_enabled is required", r.URL.Path)
		return
	}
	if h.saveUserFileSettings(w, r, userID, req.Enabled, "") {
		h.GetHotfolderSettings(w, r)
	}
}

var errHotfolderManaged = errors.New("hotfolder settings are managed by the administrator")

// Both endpoints use the same permission gate. A combined legacy update must
// not change the schema when the hotfolder write is denied.
func (h *Handler) saveUserFileSettings(w http.ResponseWriter, r *http.Request, userID string, enabled *bool, schema string) bool {
	err := h.writeUserFileSettings(r.Context(), userID, enabled, schema)
	if errors.Is(err, errHotfolderManaged) {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", publicerr.Text(err), r.URL.Path)
		return false
	}
	if httputil.HandleDBErr(w, r, err, "user not found") {
		return false
	}
	if enabled != nil {
		h.WatcherManager.SyncUser(h.DB, userID)
	}
	return true
}

func (h *Handler) writeUserFileSettings(ctx context.Context, userID string, enabled *bool, schema string) error {
	tx, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if enabled != nil {
		if h.WatcherManager == nil {
			return errHotfolderManaged
		}
		// An administrator may have disabled self-service on another API instance.
		// Read the stored mode under the settings lock, preserving env overrides.
		if err := settings.LockStoredShared(ctx, tx); err != nil {
			return err
		}
		var mode string
		err := dbaccount.InSystem(ctx, tx, dbaccount.Settings, func(ctx context.Context) error {
			var err error
			mode, err = settings.StoredHotfolderMode(ctx, tx)
			return err
		})
		if err != nil {
			return err
		}
		if mode != "self-service" {
			return errHotfolderManaged
		}
		var id string
		if err := tx.QueryRow(ctx, `UPDATE users SET hotfolder_enabled=$2 WHERE id=$1 AND is_active AND deleted_at IS NULL RETURNING id`, userID, *enabled).Scan(&id); err != nil {
			return err
		}
	}
	if schema != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO user_file_schemas (user_id,file_type,schema_template)
     VALUES ($1,'activity',$2)
     ON CONFLICT (user_id,file_type) DO UPDATE SET schema_template=EXCLUDED.schema_template`, userID, schema); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
