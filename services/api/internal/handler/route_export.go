package handler

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// ExportRouteGPX handles GET /api/v1/routes/{id}/gpx
// Returns a GPX file for the requested planned route.
// Ownership is enforced via ReadRoute, which binds the read to the account.
func (h *Handler) ExportRouteGPX(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	id := chi.URLParam(r, "id")
	if id == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing route id", r.URL.Path)
		return
	}

	route, err := h.DB.ReadRoute(r.Context(), id, userID)
	if httputil.HandleDBErr(w, r, err, "route not found") {
		return
	}

	path, err := originalTrack(route)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "invalid saved route", r.URL.Path)
		return
	}

	// Sanitise filename: replace characters problematic in Content-Disposition headers.
	safeName := sanitizeFilename(route.Name)

	w.Header().Set("Content-Type", "application/gpx+xml; charset=utf-8")
	w.Header().Set("Content-Disposition", attachmentDisposition(safeName+".gpx"))
	w.WriteHeader(http.StatusOK)

	renderRouteGPX(w, route, path)
}

// geoJSONLineCoords decodes coordinates from a PostGIS ST_AsGeoJSON LineString.
// Each element is [lon, lat] or [lon, lat, ele].
type geoJSONLineCoords struct {
	Type        string      `json:"type"`
	Coordinates [][]float64 `json:"coordinates"`
}

// writeRouteGPX renders a GPX 1.1 document for route directly to w.
// All user-supplied strings are XML-escaped via html.EscapeString (Errata E16).
// When route.Segments carry Geometry data, each segment becomes a separate <trkseg>.
// Offroad segments are annotated with skadia:ele_estimated extensions per trkpt,
// and a <cmt> warning is added to the <trk> when any offroad segment exists.
// Legacy routes without per-segment geometry fall back to a single trkseg from GeometryGeoJSON.
func writeRouteGPX(w io.Writer, route *model.PlannedRoute) {
	path, err := originalTrack(route)
	if err == nil {
		renderRouteGPX(w, route, path)
	}
}

func originalTrack(route *model.PlannedRoute) (*routing.GPXPath, error) {
	if !routing.HasGPXOriginal(route.Segments) {
		return nil, nil
	}
	return routing.BuildGPXPath(route)
}

func renderRouteGPX(w io.Writer, route *model.PlannedRoute, path *routing.GPXPath) {
	escapedName := html.EscapeString(route.Name)

	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<gpx version="1.1" creator="Skadia" xmlns="http://www.topografix.com/GPX/1/1" xmlns:skadia="https://skadia.app/gpx/1/0">
  <metadata>
    <name>%s</name>
  </metadata>
`, escapedName)

	// Named POI waypoints as <wpt> elements.
	for _, wp := range route.Waypoints {
		if wp.POIName == nil {
			continue
		}
		fmt.Fprintf(w, `  <wpt lat="%.7f" lon="%.7f">
    <name>%s</name>
  </wpt>
`, wp.LatLng[0], wp.LatLng[1], html.EscapeString(*wp.POIName))
	}

	// Determine whether any segment has offroad mode and has geometry.
	hasSegmentGeometry := false
	hasOffroad := false
	for i := range route.Segments {
		if route.Segments[i].Geometry != nil {
			hasSegmentGeometry = true
		}
		if route.Segments[i].Mode == "offroad" {
			hasOffroad = true
		}
	}

	fmt.Fprintf(w, `  <trk>
    <name>%s</name>
`, escapedName)

	if hasOffroad {
		fmt.Fprint(w, `    <cmt>Enthält Offroad-Abschnitte — Route vor Begehung auf Karte prüfen</cmt>
`)
	}

	if path != nil {
		writeOriginalTrack(w, path)
	} else {
		writeStoredTrack(w, route, hasSegmentGeometry)
	}

	fmt.Fprint(w, `  </trk>
</gpx>
`)
}

func writeStoredTrack(w io.Writer, route *model.PlannedRoute, hasSegmentGeometry bool) {
	profile := parsePersistedProfile(route.ElevationProfile)
	if !hasSegmentGeometry {
		// Legacy routes only have a route-wide line and no per-point mode.
		var line geoJSONLineCoords
		if err := json.Unmarshal([]byte(route.GeometryGeoJSON), &line); err != nil || line.Type != "LineString" {
			line.Coordinates = nil
		}
		writeStoredSegment(w, line.Coordinates, profile, 0, false)
		return
	}

	// The profile covers the whole route, including approach distances.
	var startM float64
	segments := segmentsInWaypointOrder(route)
	for i := range segments {
		seg := &segments[i]
		geometryStartM, lengthM := segmentProfileRange(seg)
		var coords [][]float64
		if seg.Geometry != nil {
			coords = seg.Geometry.Coordinates
		}
		writeStoredSegment(w, coords, profile, startM+geometryStartM, seg.Mode == "offroad")
		startM += lengthM
	}
}

func writeStoredSegment(w io.Writer, coords [][]float64, profile []routing.ElevationPoint, startM float64, offroad bool) {
	// A backfilled profile takes precedence over stale coordinate heights.
	// Offroad vertices carry their own estimated elevations.
	if !offroad && profile != nil {
		coords = overrideCoord2FromProfile(coords, profile, startM)
	}
	fmt.Fprintln(w, "    <trkseg>")
	for _, coord := range coords {
		if len(coord) < 2 {
			continue
		}
		// Only legacy coordinate heights use zero as a missing value.
		var height *float64
		if len(coord) >= 3 && coord[2] != 0 {
			height = &coord[2]
		}
		if height == nil && !offroad {
			fmt.Fprintf(w, "      <trkpt lat=\"%.7f\" lon=\"%.7f\"/>\n", coord[1], coord[0])
			continue
		}
		writeGPXPoint(w, orb.Point(coord[:2]), height, offroad)
	}
	fmt.Fprintln(w, "    </trkseg>")
}

// segmentsInWaypointOrder returns the segments in travel order, which the route
// profile follows. Older routes can store them in another order.
func segmentsInWaypointOrder(route *model.PlannedRoute) []model.RouteSegment {
	return routing.OrderedSegments(route)
}

func writeOriginalTrack(w io.Writer, path *routing.GPXPath) {
	last := -1
	path.VisitPoints(func(i int, p orb.Point, h *float64, estimated bool) {
		if i != last {
			if last >= 0 {
				fmt.Fprintln(w, "    </trkseg>")
			}
			fmt.Fprintln(w, "    <trkseg>")
			last = i
		}
		writeGPXPoint(w, p, h, estimated)
	})
	fmt.Fprintln(w, "    </trkseg>")
}

func writeGPXPoint(w io.Writer, p orb.Point, h *float64, estimated bool) {
	fmt.Fprintf(w, `      <trkpt lat="%.7f" lon="%.7f">`, p[1], p[0])
	if h != nil {
		fmt.Fprintf(w, "<ele>%.1f</ele>", *h)
	}
	if estimated {
		fmt.Fprint(w, "<extensions><skadia:ele_estimated>true</skadia:ele_estimated></extensions>")
	}
	fmt.Fprintln(w, "</trkpt>")
}

// parsePersistedProfile decodes route.ElevationProfile (json.RawMessage from
// the planned_routes.elevation_profile JSONB column, Migration 000325) into
// []routing.ElevationPoint. Returns nil on null/empty/parse-error so callers
// can use a simple nil-check before applying the profile.
func parsePersistedProfile(raw json.RawMessage) []routing.ElevationPoint {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var pts []routing.ElevationPoint
	if err := json.Unmarshal(raw, &pts); err != nil || len(pts) == 0 {
		return nil
	}
	return pts
}

// segmentProfileRange returns where the geometry of a segment starts within the
// segment's part of the route profile, and how long that part is. The geometry
// starts after the first approach unless the length leaves out the approaches.
// The planner builds the route profile by the same rules (routeAxis.ts).
func segmentProfileRange(seg *model.RouteSegment) (startM, lengthM float64) {
	var geometryM float64
	// Without elevations for the last ways, profile and total end well before
	// the line. A recorded distance can be longer than the drawn line, so a
	// length that reaches the end of the line is complete too.
	lineM := seg.DistanceM
	if seg.Geometry != nil {
		geometryM = lineLengthM(seg.Geometry.Coordinates)
		lineM = min(lineM, geometryM)
	}
	minM := max(lineM/2, lineM*0.98-50)
	if own := parsePersistedProfile(seg.ElevationProfile); own != nil {
		lengthM = own[len(own)-1].DistM
	}
	if (lengthM <= 0 || lengthM < minM) && seg.TotalDistanceM != nil {
		lengthM = *seg.TotalDistanceM
	}
	if lengthM <= 0 || lengthM < minM {
		lengthM = seg.DistanceM
	}
	beforeM := lineLengthM(seg.ApproachFrom)
	if lengthM >= geometryM+(beforeM+lineLengthM(seg.ApproachTo))/2 {
		startM = beforeM
	}
	return startM, lengthM
}

// lineLengthM returns the Haversine length of a line of [lon, lat] points.
func lineLengthM(coords [][]float64) float64 {
	var length float64
	for i := 1; i < len(coords); i++ {
		length += coordDistanceM(coords[i-1], coords[i])
	}
	return length
}

// coordDistanceM returns the Haversine distance of two GeoJSON [lon, lat] points.
func coordDistanceM(a, b []float64) float64 {
	if len(a) < 2 || len(b) < 2 {
		return 0
	}
	return geo.DistanceHaversine(a[1], a[0], b[1], b[0])
}

// overrideCoord2FromProfile returns a copy of coords where each element's
// coord[2] (elevation) is replaced by a value linearly interpolated from
// profile at the cumulative Haversine distance of that point. startM is the
// position of the first point in the profile. Points keep their own elevation
// where the profile has none, such as next to approaches.
//
// Spec Rev 2.3 §6.3 Option A. Works on [][]float64 (GeoJSON coordinate
// format: [lon, lat, ele]) rather than the routing-internal LatLonEle slice,
// so it mirrors routing.applyProfileToCoords semantically but operates at the
// handler layer without touching routing internals.
//
// The original coords slice is never mutated; callers receive a fresh slice.
func overrideCoord2FromProfile(coords [][]float64, profile []routing.ElevationPoint, startM float64) [][]float64 {
	if len(coords) == 0 || len(profile) == 0 {
		return coords
	}
	out := make([][]float64, len(coords))
	distAccum := startM
	for i, c := range coords {
		// Defensive copy: ensure at least 3 elements so coord[2] is always valid.
		nc := make([]float64, 3)
		copy(nc, c)
		if i > 0 {
			distAccum += coordDistanceM(coords[i-1], c)
		}
		if ele, ok := routing.SampleProfileAt(profile, distAccum); ok {
			nc[2] = ele
		}
		out[i] = nc
	}
	return out
}
