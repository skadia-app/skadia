package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ResetActivityElevation makes the imported file elevation effective again
// (the user's elevation decision file) through the value decision API's
// request path (requestValueDecision). While the stored altitude is
// elevation model altitude the recorded altitude must come back first: the
// request is recorded as the elevation transition to file and the user's
// value_transition job restores the altitude from the original file and
// stores the decision (202). That needs an original with stream points
// (fit, gpx, tcx); without one the request is refused with 422
// no_original_file and nothing changes. Otherwise the stored altitude is
// already the recorded one and the decision is stored at once (200 with the
// activity's value_check).
//
// POST /api/v1/activities/{id}/reset-elevation
//
// Response: 202 Accepted  { "job_id": "<uuid>", "status": "started" }
// or 200 OK with the value check; 409 split_in_progress while a split in one
// step of the activity is pending or running.
func (h *Handler) ResetActivityElevation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	h.requestValueDecision(w, r, userID, activityID,
		database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile}, database.ValueRequestOptions{})
}

// QueryElevation returns DEM elevations for a list of [lng, lat] coordinate pairs.
//
// POST /api/v1/elevation/query
//
//	{
//	  "points": [[lng, lat], ...]
//	}
//
// Response:
//
//	{
//	  "elevations": [float64, ...],
//	  "source":     "srtm30" | "copernicus30" | "none" | ...
//	}
func (h *Handler) QueryElevation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		Points [][2]float64 `json:"points"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if len(req.Points) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "points must not be empty", r.URL.Path)
		return
	}
	if len(req.Points) > 10000 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "too many points (max 10000)", r.URL.Path)
		return
	}

	if !h.requireFeatureAvailable(w, r, capabilities.KeyDEMCorrection) {
		return
	}
	elevations, source, err := h.DB.GetElevation(r.Context(), req.Points)
	if err != nil {
		slog.Error("elevation query failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "elevation query failed", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"elevations": elevations,
		"source":     source,
	})
}

// ElevationProfile returns a sampled elevation profile along a GeoJSON geometry.
//
// POST /api/v1/elevation/profile
//
//	{
//	  "geometry":   <GeoJSON geometry object>,
//	  "num_points": 100
//	}
//
// Response:
//
//	{
//	  "profile": [
//	    {"fraction": 0.0, "elevation": 1234.5, "lat": 47.1, "lng": 11.2},
//	    ...
//	  ]
//	}
//
// atVerticesMaxCoords is the maximum number of vertices accepted in
// at_vertices mode. Requests exceeding this limit return 400 polyline_too_long.
const atVerticesMaxCoords = 50_000

func (h *Handler) ElevationProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		Geometry   json.RawMessage `json:"geometry"`
		NumPoints  int             `json:"num_points"`
		AtVertices bool            `json:"at_vertices"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if len(req.Geometry) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "geometry is required", r.URL.Path)
		return
	}

	// at_vertices mode: sample elevation at each vertex of the geometry.
	if req.AtVertices {
		if req.NumPoints != 0 {
			slog.Debug("elevation profile: num_points ignored in at_vertices mode",
				"user_id", userID,
				"num_points", req.NumPoints,
			)
		}
		h.elevationProfileAtVertices(w, r, userID, req.Geometry)
		return
	}

	// Legacy resample mode: delegate to PostGIS dem.get_elevation_profile().
	if !h.requireFeatureAvailable(w, r, capabilities.KeyDEMCorrection) {
		return
	}
	profile, err := h.DB.GetElevationProfile(r.Context(), string(req.Geometry), req.NumPoints)
	if err != nil {
		slog.Error("elevation profile failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "elevation profile failed", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"profile": profile,
	})
}

// elevationProfileAtVertices handles the at_vertices=true path: each GeoJSON
// vertex is looked up in the DEM service and returned as a profile point.
func (h *Handler) elevationProfileAtVertices(w http.ResponseWriter, r *http.Request, userID string, geometryJSON json.RawMessage) {
	coords, err := extractLineStringCoords(geometryJSON)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	if len(coords) > atVerticesMaxCoords {
		httputil.WriteError(w, http.StatusBadRequest, "polyline_too_long",
			fmt.Sprintf("at_vertices mode supports at most %d vertices", atVerticesMaxCoords),
			r.URL.Path)
		return
	}

	if !h.requireDEMSvcAvailable(w, r) {
		return
	}
	if h.DEMSvc == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "elevation service not configured", r.URL.Path)
		return
	}

	// Build int32×1e7 encoded lat/lon slices for batch lookup.
	lats := make([]int32, len(coords))
	lons := make([]int32, len(coords))
	for i, c := range coords {
		// GeoJSON coordinates are [lng, lat].
		lons[i] = int32(math.Round(c[0] * 1e7))
		lats[i] = int32(math.Round(c[1] * 1e7))
	}

	eles, err := h.DEMSvc.ElevationBatch(lats, lons)
	if err != nil {
		slog.Error("elevation profile at_vertices: batch lookup failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "elevation lookup failed", r.URL.Path)
		return
	}

	profile := buildPerVertexProfile(coords, eles)
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"profile": profile,
	})
}

func (h *Handler) requireDEMSvcAvailable(w http.ResponseWriter, r *http.Request) bool {
	reason := h.featureNotAvailableReasonWithContext(r.Context(), capabilities.KeyDEMCorrection)
	if reason == "" {
		return true
	}
	if reason == capabilities.ReasonMissingArtifacts && h.DEMSvc != nil {
		return true
	}
	writeFeatureUnavailable(w, r, capabilities.KeyDEMCorrection, reason)
	return false
}

// buildPerVertexProfile constructs a []database.ElevationPoint from the raw
// coordinate and decimeter-scale elevation slices. Fraction is cumulative
// distance / total distance (0.0 at first vertex, 1.0 at last).
// Elevation is in meters; nil when eles[i] == dem.NoData.
func buildPerVertexProfile(coords [][]float64, eles []int32) []database.ElevationPoint {
	if len(coords) == 0 {
		return nil
	}

	// Compute cumulative distances in meters.
	cumDist := make([]float64, len(coords))
	for i := 1; i < len(coords); i++ {
		// GeoJSON coords are [lng, lat]; DistanceHaversine(lat1, lng1, lat2, lng2).
		cumDist[i] = cumDist[i-1] + geo.DistanceHaversine(coords[i-1][1], coords[i-1][0], coords[i][1], coords[i][0])
	}
	totalDist := cumDist[len(cumDist)-1]

	profile := make([]database.ElevationPoint, len(coords))
	for i, c := range coords {
		var fraction float64
		if totalDist > 0 {
			fraction = cumDist[i] / totalDist
		}

		var elevM *float64
		if eles[i] != dem.NoData {
			// DEM returns decimeters; convert to meters.
			v := float64(eles[i]) / 10.0
			elevM = &v
		}

		profile[i] = database.ElevationPoint{
			Fraction:  fraction,
			Elevation: elevM,
			// GeoJSON coords are [lng, lat].
			Lat: c[1],
			Lng: c[0],
		}
	}
	return profile
}

// extractLineStringCoords parses a GeoJSON geometry and returns its
// coordinates as a [][]float64 slice. Only LineString is supported.
func extractLineStringCoords(geometryJSON json.RawMessage) ([][]float64, error) {
	var geom struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal(geometryJSON, &geom); err != nil {
		return nil, fmt.Errorf("invalid geometry JSON: %w", err)
	}
	if geom.Type != "LineString" {
		return nil, fmt.Errorf("at_vertices mode requires a LineString geometry, got %q", geom.Type)
	}
	var coords [][]float64
	if err := json.Unmarshal(geom.Coordinates, &coords); err != nil {
		return nil, fmt.Errorf("invalid LineString coordinates: %w", err)
	}
	return coords, nil
}

// CorrectActivityElevation makes the elevation model the effective
// elevation source of an activity through the value decision API's request
// path (requestValueDecision, elevation dem): the request is a value
// transition carried out by the user's value_transition job, which rewrites
// the altitude of every GPS row from the elevation model and stores the
// user's elevation decision dem with the elevation from the rewritten
// altitude, or records why it could not (failed transition state of the
// value check, e.g. incomplete coverage).
//
// POST /api/v1/activities/{id}/correct-elevation
//
// Response: 202 Accepted { "job_id": "<uuid>", "status": "started" }; 200
// with the activity's value_check when the stored altitude already is
// elevation model altitude (a pending or failed elevation transition is
// cancelled); 422 dem_unavailable with the reason of
// value_check.elevation.dem_availability, or for a multisport parent; 409
// split_in_progress while a split in one step of the activity is pending or
// running.
func (h *Handler) CorrectActivityElevation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyDEMCorrection) {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	h.requestValueDecision(w, r, userID, activityID,
		database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}, database.ValueRequestOptions{})
}
