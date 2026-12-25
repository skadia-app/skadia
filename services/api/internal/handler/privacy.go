package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (h *Handler) ListPrivacyZones(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	zones, err := h.DB.ListPrivacyZones(r.Context(), userID)
	if err != nil {
		slog.Error("list privacy zones failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list privacy zones", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, zones)
}

// privacyZoneChange is the answer to a saved zone: the zone and what became
// private because of it.
type privacyZoneChange struct {
	*model.PrivacyZone
	HiddenSegments []model.SegmentRef      `json:"hidden_segments"`
	HiddenPlaces   []model.TargetObjectRef `json:"hidden_places"`
	HiddenRegions  []model.TargetObjectRef `json:"hidden_regions"`
}

func newPrivacyZoneChange(zone *model.PrivacyZone, hidden model.ZoneHidden) privacyZoneChange {
	// Lists, also if they are empty.
	return privacyZoneChange{
		PrivacyZone:    zone,
		HiddenSegments: append([]model.SegmentRef{}, hidden.Segments...),
		HiddenPlaces:   append([]model.TargetObjectRef{}, hidden.Places...),
		HiddenRegions:  append([]model.TargetObjectRef{}, hidden.Regions...),
	}
}

// writeZoneConfirmationRequired answers a request that would show more people
// something in a privacy zone of its owner without a confirmation. It reports
// whether it did.
func writeZoneConfirmationRequired(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, database.ErrPrivacyZoneConfirmationRequired) {
		return false
	}
	httputil.WriteProblem(w, http.StatusConflict, "Privacy Confirmation Required",
		"it lies in one of your active privacy zones; confirm to show it to others",
		"segment_publish_privacy_confirmation_required", r.URL.Path)
	return true
}

func (h *Handler) CreatePrivacyZone(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		Name     string  `json:"name"`
		Lat      float64 `json:"lat"`
		Lng      float64 `json:"lng"`
		RadiusM  int     `json:"radius_m"`
		Color    string  `json:"color"`
		ZoneType string  `json:"zone_type"` // 'circle' (default) or 'polygon'
		Polygon  *string `json:"polygon"`   // GeoJSON Polygon string, required when zone_type='polygon'
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	if req.ZoneType == "" {
		req.ZoneType = "circle"
	}
	if req.ZoneType == "circle" && req.RadiusM <= 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "radius_m must be positive for circle zones", r.URL.Path)
		return
	}
	if req.ZoneType == "polygon" && req.Polygon == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "polygon is required for polygon zones", r.URL.Path)
		return
	}
	var colorOK bool
	if req.Color, colorOK = requestColor(w, r, "color", req.Color, model.DefaultPrivacyZoneColor); !colorOK {
		return
	}
	// Für Polygone einen sinnvollen radius_m-Defaultwert setzen (wird nicht für Masking genutzt, aber NOT NULL)
	if req.RadiusM <= 0 {
		req.RadiusM = 200
	}

	zone, hidden, err := h.DB.CreatePrivacyZone(r.Context(), userID, req.Name, req.Lat, req.Lng, req.RadiusM, req.Color, req.ZoneType, req.Polygon)
	if err != nil {
		slog.Error("create privacy zone failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create privacy zone", r.URL.Path)
		return
	}

	// Recompute all tracks async (detached context, request may be done)
	go func() {
		if err := h.DB.RecomputeAllTrackPublic(context.Background(), userID); err != nil {
			slog.Error("recompute tracks after zone create failed", "error", err)
		}
	}()

	httputil.WriteJSON(w, http.StatusCreated, newPrivacyZoneChange(zone, hidden))
}

func (h *Handler) UpdatePrivacyZone(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	zoneID := chi.URLParam(r, "id")

	update, ok := httputil.DecodeJSON[model.PrivacyZoneUpdate](w, r)
	if !ok {
		return
	}
	if update.Color, ok = requestColorPtr(w, r, "color", update.Color); !ok {
		return
	}

	zone, hidden, err := h.DB.UpdatePrivacyZone(r.Context(), zoneID, userID, &update)
	if err != nil {
		slog.Error("update privacy zone failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update privacy zone", r.URL.Path)
		return
	}
	if zone == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "privacy zone not found", r.URL.Path)
		return
	}

	// Recompute all tracks async
	go func() {
		if err := h.DB.RecomputeAllTrackPublic(context.Background(), userID); err != nil {
			slog.Error("recompute tracks after zone update failed", "error", err)
		}
	}()

	httputil.WriteJSON(w, http.StatusOK, newPrivacyZoneChange(zone, hidden))
}

func (h *Handler) DeletePrivacyZone(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	zoneID := chi.URLParam(r, "id")

	if err := h.DB.DeletePrivacyZone(r.Context(), zoneID, userID); err != nil {
		if err.Error() == "privacy zone not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "privacy zone not found", r.URL.Path)
			return
		}
		slog.Error("delete privacy zone failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete privacy zone", r.URL.Path)
		return
	}

	// Recompute all tracks async
	go func() {
		if err := h.DB.RecomputeAllTrackPublic(context.Background(), userID); err != nil {
			slog.Error("recompute tracks after zone delete failed", "error", err)
		}
	}()

	w.WriteHeader(http.StatusNoContent)
}
