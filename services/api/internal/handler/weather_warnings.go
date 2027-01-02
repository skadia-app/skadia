package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GetWeatherStatus returns a clock and the deadlines of the latest loads.
func (h *Handler) GetWeatherStatus(w http.ResponseWriter, r *http.Request) {
	status, err := h.WeatherWarnings.WeatherStatus(r.Context())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, status)
}

// GetWeatherTile keeps the default no-store policy. Even unchanged
// content becomes unusable when the service stops updating.
func (h *Handler) GetWeatherTile(w http.ResponseWriter, r *http.Request) {
	z, x, y, ok := noticeTileCoordinates(r)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	data, err := h.WeatherWarnings.WeatherTile(r.Context(), r.URL.Query().Get("state"), z, x, y)
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	sendNoticeTile(w, data)
}

// WeatherAt takes the point in the body so that logs never name the place.
func (h *Handler) WeatherAt(w http.ResponseWriter, r *http.Request) {
	var body struct {
		State string   `json:"state"`
		Lon   *float64 `json:"lon"`
		Lat   *float64 `json:"lat"`
	}
	if !decodeJSONObjectBody(w, r, &body, 1024, false) {
		return
	}
	if body.Lon == nil || body.Lat == nil || *body.Lon < -180 || *body.Lon > 180 || *body.Lat < -90 || *body.Lat > 90 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid point", r.URL.Path)
		return
	}
	hits, err := h.WeatherWarnings.WeatherAt(r.Context(), body.State, orb.Point{*body.Lon, *body.Lat})
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, hits)
}

// SetWeatherSource changes access for the entire installation.
func (h *Handler) SetWeatherSource(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSONObjectBody(w, r, &body, 1024, false) {
		return
	}
	if body.Enabled == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "enabled is required", r.URL.Path)
		return
	}
	if err := h.WeatherWarnings.SetWeatherEnabled(r.Context(), chi.URLParam(r, "key"), *body.Enabled); err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
