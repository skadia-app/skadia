package handler

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// summitVisitResponse is the JSON representation of a visited summit.
type summitVisitResponse struct {
	OsmType    *string  `json:"osm_type"`
	OsmID      *int64   `json:"osm_id"`
	Category   string   `json:"category"`
	Subtype    *string  `json:"subtype"`
	Name       string   `json:"name"`
	ElevationM *float64 `json:"elevation_m"`
	VisitCount int      `json:"visit_count"`
	// Unnamed tells that name is only a stand-in.
	Unnamed    bool   `json:"unnamed"`
	FirstVisit string `json:"first_visit"`
	// FirstVisitDay is the local date on which the outing of the first visit began.
	FirstVisitDay string   `json:"first_visit_day"`
	LastVisit     string   `json:"last_visit"`
	Lat           *float64 `json:"lat"`
	Lng           *float64 `json:"lng"`
	CountryCodes  []string `json:"country_codes"`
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
			OsmType:       s.OsmType,
			OsmID:         s.OsmID,
			Category:      s.Category,
			Subtype:       s.Subtype,
			Name:          s.Name,
			ElevationM:    s.ElevationM,
			VisitCount:    s.VisitCount,
			Unnamed:       s.Unnamed,
			FirstVisit:    s.FirstVisit.Format("2006-01-02T15:04:05Z"),
			FirstVisitDay: s.FirstVisitDay,
			LastVisit:     s.LastVisit.Format("2006-01-02T15:04:05Z"),
			Lat:           s.Lat,
			Lng:           s.Lng,
			CountryCodes:  codes,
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
	httpcache.Set(w.Header(), httpcache.NoStore)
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

// GetSummitActivities returns the activities that visited a summit, one entry per
// outing, as GET /summits/collection counts them.
//
// GET /api/v1/summits/{osm_id}/activities
//
// Query parameters: osm_type, the summit's OSM type from the collection ("N", "W",
// "R", or "unknown" for summits whose type is unknown); without it the id alone is
// matched. category ("summit" or "pass") and year select the visits of an entry of
// the collection; without them all count. If osm_id is 0, name is searched.
func (h *Handler) GetSummitActivities(w http.ResponseWriter, r *http.Request) {
	h.writeSummitActivities(w, r, func() (database.SummitActivitiesFilter, string) {
		// The id comes from the chi router; r.PathValue would be empty.
		return parseSummitActivitiesFilter(chi.URLParam(r, "osm_id"), r.URL.Query())
	})
}

// GetSummitActivitiesByName is GetSummitActivities for all summits with the name,
// also those with an OSM id. Query parameters: name (required), category and year.
func (h *Handler) GetSummitActivitiesByName(w http.ResponseWriter, r *http.Request) {
	h.writeSummitActivities(w, r, func() (database.SummitActivitiesFilter, string) {
		q := r.URL.Query()
		if q.Get("name") == "" {
			return database.SummitActivitiesFilter{}, "name query param required"
		}
		q.Del("osm_type") // it belongs to an id
		return parseSummitActivitiesFilter("0", q)
	})
}

// writeSummitActivities answers with the activities of the summit that parse
// returns, or with 400 and the problem it names.
func (h *Handler) writeSummitActivities(w http.ResponseWriter, r *http.Request, parse func() (database.SummitActivitiesFilter, string)) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyGeoPOIEnrichment) {
		return
	}
	f, problem := parse()
	if problem != "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", problem, r.URL.Path)
		return
	}
	acts, err := h.DB.GetSummitActivities(r.Context(), userID, f)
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

// parseSummitActivitiesFilter reads the parameters of GetSummitActivities. The
// second value names the problem with them, if there is one.
func parseSummitActivitiesFilter(osmID string, q url.Values) (database.SummitActivitiesFilter, string) {
	f := database.SummitActivitiesFilter{Name: q.Get("name"), Category: q.Get("category")}
	if id, err := strconv.ParseInt(osmID, 10, 64); err == nil && id != 0 {
		f.OSMID = &id
	}
	var ok bool
	if f.OSMType, ok = parseSummitOSMType(q.Get("osm_type")); !ok {
		return f, "osm_type must be N, W, R or unknown"
	}
	if f.Category != "" && f.Category != "summit" && f.Category != "pass" {
		return f, "category must be summit or pass"
	}
	if v := q.Get("year"); v != "" {
		year, err := strconv.Atoi(v)
		if err != nil || year < 1 || year > 9998 {
			return f, "year must be a number from 1 to 9998"
		}
		f.Year = &year
	}
	return f, ""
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
