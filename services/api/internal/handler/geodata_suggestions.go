package handler

import (
	"errors"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// GeodataSuggestion is a catalogue country (or territory) in which
// activities start outside every area with OSM data. It carries only
// aggregates: other users appear as a count (0 below
// geodata.SuggestionMinOtherUsers), and the one box is the extent of the
// requesting admin's own start points.
type GeodataSuggestion struct {
	RegionID string `json:"region_id"`
	// Label is the catalogue label; clients localize it like catalogue
	// entries (by region id and ISO code).
	Label string   `json:"label"`
	ISO   []string `json:"iso"`
	// OwnActivities counts the admin's own activities there.
	OwnActivities int `json:"own_activities"`
	// OtherUsers counts distinct other users; 0 below the threshold.
	OtherUsers int `json:"other_users"`
	// OwnBBox is the extent of the admin's own start points; null without
	// own activities.
	OwnBBox *geodata.BBox `json:"own_bbox"`
	// AreaID names an existing area of the region without OSM data, which
	// can be changed instead of added; null when there is none. A region
	// whose area is being deleted is not listed.
	AreaID *string `json:"area_id"`
}

// geodataSuggestionCache serves the suggestions per admin and state of the
// areas (process-wide: the handler struct is shared by every route).
var geodataSuggestionCache = geodata.NewSuggestionCache(geodata.SuggestionCacheTTL)

// geodataErrSuggestionsTimeout: the computation exceeded its time limit.
const geodataErrSuggestionsTimeout = "suggestions_timeout"

// Suggestions returns the countries where activities start outside the
// areas with OSM data, for the admin who asks. Results are cached for
// geodata.SuggestionCacheTTL per admin and state of the areas; 503
// suggestions_timeout when the computation exceeds its time limit.
// GET /api/v1/admin/geodata/suggestions
func (g *GeodataHandler) Suggestions(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	ctx := r.Context()
	// The router applies RequireAdmin; the handler checks again because the
	// counts span every user's activities.
	adminID := middleware.GetUserID(ctx)
	if isAdmin, _ := ctx.Value(middleware.IsAdminKey).(bool); !isAdmin || adminID == "" {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "admin required", r.URL.Path)
		return
	}
	areas, err := geodata.ListAreas(ctx, g.DB)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	found, err := geodataSuggestionCache.Suggestions(ctx, g.DB, adminID, areas)
	if errors.Is(err, geodata.ErrSuggestionsTimeout) {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, geodataErrSuggestionsTimeout,
			"the suggestions took too long to compute", nil)
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, suggestionViews(found))
}

// suggestionViews adds the catalogue label and ISO codes; a region the
// catalogue no longer knows is answered with its id as label.
func suggestionViews(found []geodata.Suggestion) []GeodataSuggestion {
	out := make([]GeodataSuggestion, 0, len(found))
	for _, s := range found {
		v := GeodataSuggestion{
			RegionID: s.RegionID, Label: s.RegionID, ISO: []string{},
			OwnActivities: s.OwnActivities, OtherUsers: s.OtherUsers, OwnBBox: s.OwnBBox, AreaID: s.AreaID,
		}
		if reg, ok := osm.RegionByID(s.RegionID); ok {
			v.Label = reg.Label
			if reg.ISO != nil {
				v.ISO = reg.ISO
			}
		}
		out = append(out, v)
	}
	return out
}
