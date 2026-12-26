package handler

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// POIResult is a point-of-interest search result returned to the client.
type POIResult struct {
	Name   string     `json:"name"`
	Type   string     `json:"type"`
	Ele    *float64   `json:"ele,omitempty"`
	LatLng [2]float64 `json:"latlng"`
	OsmID  int64      `json:"osm_id"`
}

// SearchPOIs handles GET /api/v1/search/pois?q=...&types=...&limit=...
// Searches peaks and amenities using pg_trgm similarity matching.
func (h *Handler) SearchPOIs(w http.ResponseWriter, r *http.Request) {
	_, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyLocalPOISearch) {
		return
	}

	q := r.URL.Query().Get("q")
	if len(q) < 2 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "query too short (min 2 chars)", r.URL.Path)
		return
	}

	typesStr := r.URL.Query().Get("types")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 50 {
		limit = 10
	}

	var results []POIResult
	var summitErr, amenityErr error

	summitSearch, amenitySearch, filters := poiSearchTypes(typesStr)
	if summitSearch {
		summits, err := h.DB.SearchSummits(r.Context(), q, limit)
		if err != nil {
			slog.Error("SearchPOIs: SearchSummits failed", "error", err, "query", q)
			summitErr = err
		} else {
			results = append(results, poiRowsToResults(summits)...)
		}
	}

	if amenitySearch {
		amenities, err := h.DB.SearchAmenities(r.Context(), q, filters, limit)
		if err != nil {
			slog.Error("SearchPOIs: SearchAmenities failed", "error", err, "query", q)
			amenityErr = err
		} else {
			results = append(results, poiRowsToResults(amenities)...)
		}
	}

	if summitErr != nil && amenityErr != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "POI search failed", r.URL.Path)
		return
	}

	if len(results) > limit {
		results = results[:limit]
	}
	if results == nil {
		results = []POIResult{}
	}

	httputil.WriteJSON(w, http.StatusOK, results)
}

// poiRowsToResults converts database POIRows to handler POIResults.
func poiRowsToResults(rows []database.POIRow) []POIResult {
	out := make([]POIResult, len(rows))
	for i, r := range rows {
		out[i] = POIResult{
			Name:   r.Name,
			Type:   r.Type,
			Ele:    r.Ele,
			LatLng: [2]float64{r.Lat, r.Lng},
			OsmID:  r.OsmID,
		}
	}
	return out
}

// Summit selectors request the entire summit and pass group. Only the
// amenity search matches individual types, subtypes and categories.
func poiSearchTypes(types string) (summits, amenities bool, filters string) {
	if types == "" {
		return true, true, ""
	}
	allAmenities := false
	for typ := range strings.SplitSeq(types, ",") {
		switch typ {
		case "summit", "summits", "volcano", "saddle":
			summits = true
		case "amenities":
			amenities, allAmenities = true, true
		default:
			amenities = true
		}
	}
	if allAmenities {
		types = ""
	}
	return summits, amenities, types
}
