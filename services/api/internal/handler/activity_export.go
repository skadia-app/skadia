package handler

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ExportActivity exports an activity in the requested format.
func (h *Handler) ExportActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "original"
	}

	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("export activity: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	switch format {
	case "zip":
		if activity.SportType != "multisport" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "zip export only available for multisport activities", r.URL.Path)
			return
		}
		exportMultisportZip(h, w, r, activity)
		return
	case "original":
		exportOriginal(h, w, r, activity)
	case "gpx":
		streams, _, err := h.DB.GetEffectiveStreamPoints(r.Context(), id)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
			return
		}
		exportGPX(w, activity, streams)
	case "tcx":
		streams, _, err := h.DB.GetEffectiveStreamPoints(r.Context(), id)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
			return
		}
		exportTCX(w, activity, streams)
	case "fit":
		if activity.SportType == "multisport" {
			children, err := h.DB.GetChildActivities(r.Context(), id)
			if err != nil {
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load multisport activities", r.URL.Path)
				return
			}
			if len(children) > 0 {
				exportMultiSessionFIT(r.Context(), w, activity, children, h.DB)
				return
			}
		}
		streams, _, err := h.DB.GetEffectiveStreamPoints(r.Context(), id)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
			return
		}
		exportFIT(w, activity, streams)
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unsupported format: "+format, r.URL.Path)
	}
}

func exportOriginal(h *Handler, w http.ResponseWriter, r *http.Request, activity *model.Activity) {
	ext := "fit"
	// Use stored file format from DB if available (fix for .gz/.zip extraction from compressed filenames)
	if activity.OriginalFileFormat != nil && *activity.OriginalFileFormat != "" {
		ext = *activity.OriginalFileFormat
	} else if activity.OriginalFilename != nil {
		// Fallback: extract from filename for backward compatibility
		parts := strings.Split(*activity.OriginalFilename, ".")
		if len(parts) > 1 {
			ext = strings.ToLower(parts[len(parts)-1])
		}
	}
	filename := fmt.Sprintf("activity-%s.%s", activity.StartedAt.Format("2006-01-02"), ext)

	if activity.FileHash == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original file not available", r.URL.Path)
		return
	}

	// Check if this is a fallback hash (file reading failed during import)
	if strings.HasSuffix(*activity.FileHash, "-missing") {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original file could not be read during import", r.URL.Path)
		return
	}

	// ShadowFS path (preferred): resolve via file_id when available.
	var data []byte
	if h.ShadowFS != nil && activity.FileID != nil && *activity.FileID != "" {
		rc, getErr := h.ShadowFS.Get(r.Context(), activity.UserID, *activity.FileID)
		if getErr == nil {
			var readErr error
			data, readErr = io.ReadAll(rc)
			rc.Close()
			if readErr != nil {
				slog.Warn("export original: ShadowFS read failed, falling back to S3",
					"activity_id", activity.ID, "file_id", *activity.FileID, "error", readErr)
				data = nil
			}
		} else {
			slog.Warn("export original: ShadowFS.Get failed, falling back to S3",
				"activity_id", activity.ID, "file_id", *activity.FileID, "error", getErr)
		}
	}

	if data == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original file not available", r.URL.Path)
		return
	}

	w.Header().Set("Content-Disposition", attachmentDisposition(filename))
	w.Header().Set("Content-Type", "application/octet-stream")
	writeResponseBody(w, data)
}
