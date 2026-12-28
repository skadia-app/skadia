package handler

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

func (h *Handler) GetSportColors(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	colors, err := h.DB.GetUserSportColors(r.Context(), userID)
	writeSportColors(w, r, colors, err)
}

func (h *Handler) PatchSportColors(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	// Distinguish omitted fields from explicit nulls, especially on reset.
	patch := struct {
		Colors map[string]any `json:"colors"`
		Reset  *bool          `json:"reset"`
	}{Colors: map[string]any{}, Reset: new(false)}
	if !decodeJSONObjectBody(w, r, &patch, 16<<10, false) {
		return
	}
	if patch.Reset == nil || len(patch.Colors) == 0 && !*patch.Reset {
		writeSportColors(w, r, nil, model.ErrInvalidSportColors)
		return
	}
	colors, err := h.DB.PatchUserSportColors(r.Context(), userID, patch.Colors, *patch.Reset)
	writeSportColors(w, r, colors, err)
}

func writeSportColors(w http.ResponseWriter, r *http.Request, colors map[string]string, err error) {
	switch {
	case errors.Is(err, model.ErrInvalidSportColors):
		httputil.WriteError(w, http.StatusBadRequest, "Invalid sport colors", publicerr.Text(err), r.URL.Path)
	case errors.Is(err, pgx.ErrNoRows):
		httputil.WriteError(w, http.StatusUnauthorized, "Unauthorized", "account unavailable", r.URL.Path)
	case err != nil:
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
	default:
		httputil.WriteJSONNoCache(w, http.StatusOK, colors)
	}
}
