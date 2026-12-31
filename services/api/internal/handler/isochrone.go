package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/wkb"
	"github.com/paulmach/orb/geojson"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// ---------------------------------------------------------------------------
// Request / response types
// ---------------------------------------------------------------------------

// IsochroneRequest describes the POST body for /api/v1/isochrone.
type IsochroneRequest struct {
	// Start is a [longitude, latitude] coordinate pair.
	Start [2]float64 `json:"start"`
	// Minutes lists the travel-time thresholds (in minutes) for each isochrone
	// band, e.g. [60, 120, 180].  At least one value is required.
	Minutes []int `json:"minutes"`
	// Profile selects the routing cost function, e.g. "hiking", "mtb", "road".
	Profile string `json:"profile"`
	// POITypes is an optional list of OSM categories to discover within the
	// reachable area, e.g. ["summit", "gastronomy", "accommodation"].
	POITypes []string `json:"poi_types"`
}

// IsochronePolygon is one isochrone band in the response.
type IsochronePolygon struct {
	Minutes  int             `json:"minutes"`
	Geometry json.RawMessage `json:"geometry"` // GeoJSON Polygon
}

// IsochronePOI is a point of interest found within the outermost isochrone.
type IsochronePOI struct {
	Name    string  `json:"name"`
	Type    string  `json:"type"`
	Lat     float64 `json:"lat"`
	Lng     float64 `json:"lng"`
	OsmID   int64   `json:"osm_id,omitempty"`
	Minutes float64 `json:"minutes"`
}

// IsochroneResponse is the JSON body returned by POST /api/v1/isochrone.
type IsochroneResponse struct {
	Polygons  []IsochronePolygon `json:"polygons"`
	POIs      []IsochronePOI     `json:"pois"`
	Truncated bool               `json:"truncated"`
}

// ---------------------------------------------------------------------------
// Handler
// ---------------------------------------------------------------------------

// Isochrone computes reachable areas from a start point using
// routing.GraphManager.Isochrone (one search with a cost budget).
// One concave (alpha-shape) polygon is returned for each requested time band.
// POIs within the outermost band are optionally returned when poi_types is set.
//
// POST /api/v1/isochrone
func (h *Handler) Isochrone(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeature(w, r, capabilities.KeyIsochrone) {
		return
	}

	req, ok := httputil.DecodeJSON[IsochroneRequest](w, r)
	if !ok {
		return
	}

	if len(req.Minutes) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "minutes must contain at least one value", r.URL.Path)
		return
	}

	// Validate coordinate range.
	if !validLatLng(req.Start[1], req.Start[0]) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "start coordinates out of range", r.URL.Path)
		return
	}

	// Default profile.
	if req.Profile == "" {
		req.Profile = "hiking"
	}

	iso, err := h.GraphManager.Isochrone(r.Context(), routing.IsochroneRequest{
		Lat: req.Start[1], Lon: req.Start[0], Profile: req.Profile, Minutes: req.Minutes,
	})
	switch {
	case errors.Is(err, routing.ErrNoRouter):
		writeFeatureUnavailable(w, r, capabilities.KeyIsochrone, capabilities.ReasonMissingArtifacts)
		return
	case errors.Is(err, routing.ErrUnknownProfile):
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
			fmt.Sprintf("unknown profile %q", req.Profile), r.URL.Path)
		return
	case err != nil:
		slog.Warn("isochrone: search failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusServiceUnavailable, "No Trail Network",
			"no routing graph nodes near the start point", r.URL.Path)
		return
	}
	polygons, hullRing := isochronePolygons(iso.Bands)

	// ----- POI search -----
	pois := make([]IsochronePOI, 0)

	if len(req.POITypes) > 0 && hullRing != nil {
		found, poiErr := h.queryPOIsInHull(r, hullRing, req.POITypes)
		if poiErr != nil {
			slog.Warn("isochrone: POI lookup failed",
				"error", poiErr, "user_id", userID)
		} else {
			// Build spatial grid once; then estimate minutes per POI via
			// 3×3 cell neighbourhood lookup instead of O(N) linear scan.
			grid := buildReachableGrid(iso.Reachable)
			for i := range found {
				found[i].Minutes = estimatePOIMinutes(
					found[i].Lat, found[i].Lng,
					iso.Reachable, grid, iso.Budget, float64(iso.MaxMinutes),
				)
			}
			pois = found
		}
	}

	httputil.WriteJSON(w, http.StatusOK, IsochroneResponse{
		Polygons:  polygons,
		POIs:      pois,
		Truncated: iso.Truncated,
	})
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// isochronePolygons returns the bands from the shortest to the longest time
// limit, with a null geometry for a band without an outline. The ring is the
// displayed outline of the longest band, for the POI query.
func isochronePolygons(bands []routing.IsochroneBand) ([]IsochronePolygon, orb.Ring) {
	polygons := make([]IsochronePolygon, 0, len(bands))
	var outer orb.Ring
	for i, band := range slices.Backward(bands) {
		polygon := IsochronePolygon{Minutes: band.Minutes, Geometry: json.RawMessage(`null`)}
		if band.Ring != nil {
			geometry, err := geojson.NewGeometry(orb.Polygon{band.Ring}).MarshalJSON()
			if err != nil {
				slog.Warn("isochrone: GeoJSON marshal failed", "error", err, "minutes", band.Minutes)
			} else {
				polygon.Geometry = geometry
				if i == 0 {
					outer = band.Ring
				}
			}
		}
		polygons = append(polygons, polygon)
	}
	return polygons, outer
}

// queryPOIsInHull finds places of the requested categories whose markers
// fall within the outermost displayed time band.
func (h *Handler) queryPOIsInHull(r *http.Request, hull orb.Ring, poiTypes []string) ([]IsochronePOI, error) {
	poly := orb.Polygon{hull}
	wkbBytes, err := wkb.Marshal(poly)
	if err != nil {
		return nil, fmt.Errorf("WKB marshal: %w", err)
	}

	query := `
		SELECT osm_id, COALESCE(name, ''), category, ` + pois.CoordinatesSQL + `
		FROM osm_pois p
		WHERE ` + pois.VisibleParkingSQL + `
		  AND category = ANY($2)
		  AND ` + pois.InAreaSQL("ST_GeomFromWKB($1, 4326)") + `
		ORDER BY name
		LIMIT 200`
	rows, err := h.DB.Pool.Query(r.Context(), query, wkbBytes, poiTypes)
	if err != nil {
		return nil, fmt.Errorf("POI query: %w", err)
	}
	defer rows.Close()

	var pois []IsochronePOI
	for rows.Next() {
		var p IsochronePOI
		if err := rows.Scan(&p.OsmID, &p.Name, &p.Type, &p.Lat, &p.Lng); err != nil {
			return nil, fmt.Errorf("POI scan: %w", err)
		}
		pois = append(pois, p)
	}
	return pois, rows.Err()
}

// ---------------------------------------------------------------------------
// Spatial grid index for O(1) nearest-node lookup
// ---------------------------------------------------------------------------

// cellSize is ~500 m in lat/lon degrees.
const cellSize = 0.005

// cellKey is an integer grid coordinate.
type cellKey struct{ latIdx, lonIdx int }

// buildReachableGrid constructs a spatial grid that maps each cell to the
// indices of reachable nodes whose coordinates fall inside it.  The grid is
// built once and reused for every POI lookup, reducing the overall complexity
// from O(N*M) to O(N + M*9k) where k is the average nodes per cell.
func buildReachableGrid(reachable []routing.ReachableNode) map[cellKey][]int {
	grid := make(map[cellKey][]int, len(reachable)/4+1)
	for i, rn := range reachable {
		key := cellKey{
			latIdx: int(math.Floor(rn.Lat / cellSize)),
			lonIdx: int(math.Floor(rn.Lon / cellSize)),
		}
		grid[key] = append(grid[key], i)
	}
	return grid
}

// nearestReachableNode searches the 3×3 cell neighbourhood around (lat, lon)
// and returns the cost of the closest reachable node.  If no node is found in
// adjacent cells the function falls back to a full linear scan so correctness
// is preserved even in sparse areas.
func nearestReachableNode(lat, lon float64, reachable []routing.ReachableNode, grid map[cellKey][]int) (float32, bool) {
	centerKey := cellKey{
		latIdx: int(math.Floor(lat / cellSize)),
		lonIdx: int(math.Floor(lon / cellSize)),
	}

	bestDist := math.MaxFloat64
	var bestCost float32
	found := false

	for dlat := -1; dlat <= 1; dlat++ {
		for dlon := -1; dlon <= 1; dlon++ {
			key := cellKey{centerKey.latIdx + dlat, centerKey.lonIdx + dlon}
			for _, idx := range grid[key] {
				rn := reachable[idx]
				dx := rn.Lon - lon
				dy := rn.Lat - lat
				d := dx*dx + dy*dy
				if d < bestDist {
					bestDist = d
					bestCost = rn.States[0].Cost
					found = true
				}
			}
		}
	}

	if found {
		return bestCost, true
	}

	// Fallback: full linear scan for sparse regions where the 3×3 window is
	// empty (e.g. POI very close to the edge of the reachable area).
	for _, rn := range reachable {
		dx := rn.Lon - lon
		dy := rn.Lat - lat
		d := dx*dx + dy*dy
		if d < bestDist {
			bestDist = d
			bestCost = rn.States[0].Cost
			found = true
		}
	}
	return bestCost, found
}

// estimatePOIMinutes converts a POI's nearest-node cost to estimated minutes.
// The caller must build the grid with buildReachableGrid before calling this.
func estimatePOIMinutes(poiLat, poiLon float64, reachable []routing.ReachableNode, grid map[cellKey][]int, budget float32, maxMinutes float64) float64 {
	bestCost, ok := nearestReachableNode(poiLat, poiLon, reachable, grid)
	if !ok || budget <= 0 {
		return maxMinutes
	}
	minutes := (float64(bestCost) / float64(budget)) * maxMinutes
	return math.Round(minutes*10) / 10 // round to 1 decimal
}
