package handler

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// summitVisitResponse is the JSON representation of a visited summit.
type summitVisitResponse struct {
	OsmType      *string  `json:"osm_type"`
	OsmID        *int64   `json:"osm_id"`
	Category     string   `json:"category"`
	Subtype      *string  `json:"subtype"`
	Name         string   `json:"name"`
	ElevationM   *float64 `json:"elevation_m"`
	VisitCount   int      `json:"visit_count"`
	FirstVisit   string   `json:"first_visit"`
	LastVisit    string   `json:"last_visit"`
	Lat          *float64 `json:"lat"`
	Lng          *float64 `json:"lng"`
	CountryCodes []string `json:"country_codes"`
}

// GetSummitCollection returns all summits and passes (including saddles)
// visited by the authenticated user, grouped by OSM identity (osm_type,
// osm_id) with visit statistics and their category.
// Optional query parameters: country (comma-separated ISO codes), min_elevation, max_elevation, year.
func (h *Handler) GetSummitCollection(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyGeoPOIEnrichment) {
		return
	}

	q := r.URL.Query()

	var f database.SummitCollectionFilter

	if country := q.Get("country"); country != "" {
		for c := range strings.SplitSeq(country, ",") {
			if c = strings.TrimSpace(c); c != "" {
				f.Countries = append(f.Countries, c)
			}
		}
	}
	if minElev := q.Get("min_elevation"); minElev != "" {
		if v, err := strconv.ParseFloat(minElev, 64); err == nil {
			f.MinElevM = &v
		}
	}
	if maxElev := q.Get("max_elevation"); maxElev != "" {
		if v, err := strconv.ParseFloat(maxElev, 64); err == nil {
			f.MaxElevM = &v
		}
	}
	if yearStr := q.Get("year"); yearStr != "" {
		if v, err := strconv.Atoi(yearStr); err == nil {
			f.Year = &v
		}
	}

	summits, err := h.DB.GetSummitCollection(r.Context(), userID, f)
	if err != nil {
		slog.Error("summit collection query failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to query summit collection", r.URL.Path)
		return
	}

	resp := make([]summitVisitResponse, 0, len(summits))
	for _, s := range summits {
		codes := s.CountryCodes
		if codes == nil {
			codes = []string{}
		}
		resp = append(resp, summitVisitResponse{
			OsmType:      s.OsmType,
			OsmID:        s.OsmID,
			Category:     s.Category,
			Subtype:      s.Subtype,
			Name:         s.Name,
			ElevationM:   s.ElevationM,
			VisitCount:   s.VisitCount,
			FirstVisit:   s.FirstVisit.Format("2006-01-02T15:04:05Z"),
			LastVisit:    s.LastVisit.Format("2006-01-02T15:04:05Z"),
			Lat:          s.Lat,
			Lng:          s.Lng,
			CountryCodes: codes,
		})
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// GetSummitTileVersion returns a per-user token for the summit map tiles. It
// changes when the user's summit/pass visits change, so the map can request
// fresh tiles instead of reusing ones cached with an outdated visited state.
//
// GET /api/v1/summits/tile-version
func (h *Handler) GetSummitTileVersion(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyGeoPOIEnrichment) {
		return
	}

	version, err := h.DB.GetSummitTileVersion(r.Context(), userID)
	if err != nil {
		slog.Error("summit tile version query failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to query summit tile version", r.URL.Path)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"version": version})
}

type summitActivityResponse struct {
	ActivityID     string   `json:"activity_id"`
	Title          string   `json:"title"`
	StartedAt      string   `json:"started_at"`
	SportType      string   `json:"sport_type"`
	DistanceM      *float64 `json:"distance_m"`
	ElevationGainM *float64 `json:"elevation_gain_m"`
	Timezone       *string  `json:"timezone,omitempty"`
}

// GetSummitActivities returns all activities linked to a summit.
// URL param: osm_id (int) — falls back to query param "name" when osm_id is 0.
// Query param: osm_type, the summit's OSM type from the collection: "N", "W",
// "R", or "unknown" for summits whose type is unknown. Without it the id
// alone is matched.
func (h *Handler) GetSummitActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyGeoPOIEnrichment) {
		return
	}

	// WICHTIG: Chi-Router, NICHT r.PathValue()!
	osmIDStr := chi.URLParam(r, "osm_id")
	name := r.URL.Query().Get("name")

	var osmID *int64
	if osmIDStr != "" && osmIDStr != "0" {
		if v, err := strconv.ParseInt(osmIDStr, 10, 64); err == nil {
			osmID = &v
		}
	}
	osmType, ok := parseSummitOSMType(r.URL.Query().Get("osm_type"))
	if !ok {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "osm_type must be N, W, R or unknown", r.URL.Path)
		return
	}

	acts, err := h.DB.GetSummitActivities(r.Context(), userID, osmType, osmID, name)
	if err != nil {
		slog.Error("summit activities query failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to query summit activities", r.URL.Path)
		return
	}

	resp := make([]summitActivityResponse, 0, len(acts))
	for _, a := range acts {
		resp = append(resp, summitActivityResponse{
			ActivityID:     a.ActivityID,
			Title:          a.Title,
			StartedAt:      a.StartedAt.Format("2006-01-02T15:04:05Z"),
			SportType:      a.SportType,
			DistanceM:      a.DistanceM,
			ElevationGainM: a.ElevationGainM,
			Timezone:       a.Timezone,
		})
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// GetSummitActivitiesByName returns all activities linked to a summit by name.
// Query param: name (required)
func (h *Handler) GetSummitActivitiesByName(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyGeoPOIEnrichment) {
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name query param required", r.URL.Path)
		return
	}
	acts, err := h.DB.GetSummitActivities(r.Context(), userID, database.SummitOSMTypeAny, nil, name)
	if err != nil {
		slog.Error("summit activities by name query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to query summit activities", r.URL.Path)
		return
	}
	resp := make([]summitActivityResponse, 0, len(acts))
	for _, a := range acts {
		resp = append(resp, summitActivityResponse{
			ActivityID:     a.ActivityID,
			Title:          a.Title,
			StartedAt:      a.StartedAt.Format("2006-01-02T15:04:05Z"),
			SportType:      a.SportType,
			DistanceM:      a.DistanceM,
			ElevationGainM: a.ElevationGainM,
			Timezone:       a.Timezone,
		})
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// parseSummitOSMType validates the osm_type query parameter of
// GetSummitActivities. An empty value means any type.
func parseSummitOSMType(v string) (string, bool) {
	switch v {
	case database.SummitOSMTypeAny, database.SummitOSMTypeUnknown, "N", "W", "R":
		return v, true
	default:
		return "", false
	}
}
