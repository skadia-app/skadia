package handler

import (
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// ImportLiftsFromOSM creates lift segments from osm_lifts.
// POST /api/v1/segments/import-lifts
func (h *Handler) ImportLiftsFromOSM(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeySegmentOSMLiftImport) {
		return
	}
	count, err := h.DB.ImportLiftSegments(r.Context(), userID)
	if err != nil {
		slog.Error("import lifts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Import Failed", publicerr.Text(err), r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"imported": count})
}
