package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ResetActivityElevation makes the imported file elevation effective again:
// it stores the user's elevation decision for the file value, then re-parses
// the original file (streams + metrics scope) to restore the recorded
// altitude. The decision is stored first, so the reprocess does not re-apply
// the elevation model of a dem decision. An activity without a readable
// original file is refused with 422 and nothing changes: its altitude
// could not be restored. Runs as a background job.
//
// POST /api/v1/activities/{id}/reset-elevation
//
// Response: 202 Accepted  { "job_id": "<uuid>", "status": "started" }
func (h *Handler) ResetActivityElevation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activity, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	if !h.requireReadableOriginalFile(w, r, activityID,
		"the original file cannot be read, so the recorded elevation cannot be restored") {
		return
	}
	h.startResetJob(w, r, userID, activityID, activity.Title, "elevation_reset", 2, h.runElevationResetJob)
}

func (h *Handler) runElevationResetJob(jobID, activityID, userID string) {
	ctx := context.Background()

	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("elevation reset job panicked", "panic", rec, "job_id", jobID)
			h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		}
	}()

	slog.Info("elevation reset: starting", "job_id", jobID, "activity_id", activityID)

	// Phase 1: the file elevation becomes the user's decision.
	if _, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{
		UserDecision: &database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile},
	}); err != nil {
		slog.Error("elevation reset: apply file elevation failed", "error", err, "activity_id", activityID)
		h.DB.CompleteBackgroundJob(ctx, jobID, true, valueDecisionJobError(err))
		return
	}
	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 1)

	// Phase 2: re-parse the original file (streams + metrics scope) to
	// restore the recorded altitude and the file values; it also rewrites
	// the .meta companion with the new decision.
	scope := map[string]bool{"streams": true, "metrics": true}
	if err := h.reprocessActivity(ctx, activityID, userID, scope, 0, false, nil); err != nil {
		slog.Error("elevation reset: reprocess failed", "error", err, "activity_id", activityID)
		h.refreshActivityMetaCompanion(ctx, userID, activityID)
		h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		return
	}
	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 2)

	slog.Info("elevation reset: complete", "job_id", jobID, "activity_id", activityID)
	h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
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

// ImportDEM startet einen Background-Job der nach einem manuellen raster2pgsql-Import
// ANALYZE + VACUUM auf der dem.raster_tiles-Tabelle ausführt und optional einen
// PostGIS-Raster-Overview erstellt.
//
// POST /api/v1/dem/import
//
// Optional request body (all fields optional):
//
//	{
//	  "source": "eea10"        // Label für Log-Ausgaben
//	}
//
// Response: 202 Accepted  { "job_id": "<uuid>" }
//
// Typischer Workflow:
//  1. scripts/dem-import.sh <source> <dir>   → lädt GeoTIFFs per raster2pgsql in DB
//  2. POST /api/v1/dem/import                → ANALYZE + Overview-Raster im Hintergrund
func (h *Handler) ImportDEM(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyDEMCorrection) {
		return
	}

	var req struct {
		Source string `json:"source"`
	}
	// Body is optional — ignore decode errors gracefully
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.Source == "" {
		req.Source = "unknown"
	}

	jobName := fmt.Sprintf("DEM-Import (%s)", req.Source)
	// 3 phases: analyze → overview → vacuum
	jobID, err := h.DB.InsertBackgroundJob(r.Context(), userID, "dem_import", nil, &jobName, 3)
	if err != nil {
		slog.Error("dem import: failed to insert background job", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not create background job", r.URL.Path)
		return
	}

	go h.runDEMImportJob(jobID, req.Source)

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

func (h *Handler) runDEMImportJob(jobID, source string) {
	ctx := context.Background()

	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("dem import job panicked", "panic", rec, "job_id", jobID)
			h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		}
	}()

	slog.Info("dem import: starting post-import maintenance", "job_id", jobID, "source", source)

	// Phase 1: ANALYZE — aktualisiert Query-Planer-Statistiken nach dem Import
	if err := h.DB.UpdateBackgroundJobPhase(ctx, jobID, "analyze"); err != nil {
		slog.Warn("dem import: failed to update phase", "error", err)
	}
	if _, err := h.DB.Pool.Exec(ctx, `ANALYZE dem.raster_tiles`); err != nil {
		slog.Error("dem import: ANALYZE failed", "error", err, "job_id", jobID)
		h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		return
	}
	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 1)

	// Phase 2: Overview-Raster (optional, für schnelle Zoom-out-Abfragen)
	// AddRasterConstraints stellt sicher, dass Metadaten korrekt sind.
	if err := h.DB.UpdateBackgroundJobPhase(ctx, jobID, "overview"); err != nil {
		slog.Warn("dem import: failed to update phase", "error", err)
	}
	_, err := h.DB.Pool.Exec(ctx, `
		SELECT AddRasterConstraints('dem', 'raster_tiles', 'rast', TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, FALSE, TRUE, TRUE, TRUE, TRUE, TRUE)
	`)
	if err != nil {
		// Nicht fatal — Constraints können bereits existieren oder Tabelle hat noch keine Daten
		slog.Warn("dem import: AddRasterConstraints skipped", "error", err, "job_id", jobID)
	}
	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 2)

	// Phase 3: VACUUM ANALYZE — gibt Bloat nach upserts frei
	if err := h.DB.UpdateBackgroundJobPhase(ctx, jobID, "vacuum"); err != nil {
		slog.Warn("dem import: failed to update phase", "error", err)
	}
	// VACUUM kann nicht innerhalb einer Transaktion laufen → exec über psql
	if err := runVacuumAnalyzeDEM(ctx); err != nil {
		// Nicht fatal — VACUUM ist eine Optimierung, kein Fehler
		slog.Warn("dem import: VACUUM ANALYZE skipped", "error", err, "job_id", jobID)
	}
	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 3)

	slog.Info("dem import: post-import maintenance complete", "job_id", jobID, "source", source)
	h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
}

// CorrectActivityElevation applies DEM-based elevation correction to an existing
// activity in the background.
//
// POST /api/v1/activities/{id}/correct-elevation
//
// Response: 202 Accepted  { "job_id": "<uuid>", "status": "started" }
//
// The job queries dem.get_elevation() from the PostGIS DEM raster for every
// GPS-bearing stream point, updates altitude_m in activity_streams where the
// DEM value deviates by less than 50 m from the recorded value, and stores
// the user's elevation decision dem, which makes the elevation from the
// corrected altitude effective (totals and elevation_source mirror).
func (h *Handler) CorrectActivityElevation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyDEMCorrection) {
		return
	}

	activityID := chi.URLParam(r, "id")

	// Ownership check.
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil || activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	h.startResetJob(w, r, userID, activityID, activity.Title, "elevation_correction", 1, h.runElevationCorrectionJob)
}

func (h *Handler) runElevationCorrectionJob(jobID, activityID, userID string) {
	ctx := context.Background()

	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("elevation correction job panicked", "panic", rec, "job_id", jobID)
			h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		}
	}()

	slog.Info("elevation correction: starting", "job_id", jobID, "activity_id", activityID)

	corrected, source, err := h.DB.CorrectActivityElevationFromDEM(ctx, activityID)
	if err != nil {
		slog.Error("elevation correction: DEM correction failed", "error", err, "activity_id", activityID)
		h.DB.CompleteBackgroundJob(ctx, jobID, true, valueDecisionJobError(err))
		return
	}

	if corrected == 0 {
		slog.Info("elevation correction: no points corrected (no DEM data or no GPS)", "activity_id", activityID)
		h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
		return
	}

	h.refreshActivityMetaCompanion(ctx, userID, activityID)

	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 1)
	slog.Info("elevation correction: complete", "job_id", jobID, "activity_id", activityID,
		"corrected", corrected, "source", source)
	h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
}

// runVacuumAnalyzeDEM führt VACUUM ANALYZE über ein psql-Subprocess aus,
// da VACUUM nicht innerhalb einer pgx-Transaktion ausgeführt werden kann.
func runVacuumAnalyzeDEM(ctx context.Context) error {
	// DATABASE_URL aus Umgebung lesen (wird beim API-Start gesetzt).
	// Fallback: leerer String → psql nutzt PGDATABASE etc.
	dbURL := os.Getenv("DATABASE_URL")

	args := []string{"-c", "VACUUM ANALYZE dem.raster_tiles;"}
	if dbURL != "" {
		args = append([]string{dbURL}, args...)
	}
	cmd := exec.CommandContext(ctx, "psql", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("psql VACUUM ANALYZE: %w (output: %s)", err, string(out))
	}
	return nil
}
