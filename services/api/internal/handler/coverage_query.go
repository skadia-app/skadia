package handler

import (
	"context"
	"crypto/subtle"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

func (h *Handler) QueryCoverage(w http.ResponseWriter, r *http.Request) {
	if secret := coverageQuerySecret(h); secret != "" {
		got := r.Header.Get("X-ML-Callback-Secret")
		if subtle.ConstantTimeCompare([]byte(got), []byte(secret)) != 1 {
			httputil.WriteError(w, http.StatusUnauthorized, "Unauthorized", "internal service authentication failed", r.URL.Path)
			return
		}
	}

	latStr := r.URL.Query().Get("lat")
	lonStr := r.URL.Query().Get("lon")
	layersStr := r.URL.Query().Get("layers")

	if latStr == "" || lonStr == "" || layersStr == "" {
		httputil.WriteError(w, http.StatusBadRequest,
			"Missing parameters",
			"lat, lon, and layers are required",
			r.URL.Path)
		return
	}

	lat, err := strconv.ParseFloat(latStr, 64)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Invalid lat", "lat must be a valid float", r.URL.Path)
		return
	}
	lon, err := strconv.ParseFloat(lonStr, 64)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Invalid lon", "lon must be a valid float", r.URL.Path)
		return
	}
	if !validCoverageCoordinate(lat, lon) {
		httputil.WriteError(w, http.StatusBadRequest, "Invalid coordinates", "lat/lon out of range", r.URL.Path)
		return
	}

	layers, err := coverage.ParseQueryLayers(layersStr)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Invalid layers", err.Error(), r.URL.Path)
		return
	}

	if !h.requireFeature(w, r, capabilities.KeyCoverage) {
		return
	}

	result, loaded := h.CoverageAtPoint(r.Context(), layers, lat, lon)
	if !loaded {
		writeFeatureUnavailable(w, r, capabilities.KeyCoverage, capabilities.ReasonMissingArtifacts)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

// CoverageAtPoint reads the raw layer codes at a point
// (coverage.QueryPoint); the bool is false when no coverage grids are loaded.
func (h *Handler) CoverageAtPoint(ctx context.Context, layers []string, lat, lon float64) (map[string]int, bool) {
	if !h.coverageLoaded() {
		return nil, false
	}
	return coverage.QueryPoint(ctx, h.CoverageReader, layers, lat, lon), true
}

func coverageQuerySecret(h *Handler) string {
	if h == nil || h.Config == nil {
		return ""
	}
	return strings.TrimSpace(h.Config.MLCallbackSecret)
}

func validCoverageCoordinate(lat, lon float64) bool {
	return !math.IsNaN(lat) && !math.IsInf(lat, 0) &&
		!math.IsNaN(lon) && !math.IsInf(lon, 0) &&
		lat >= -90 && lat <= 90 &&
		lon >= -180 && lon <= 180
}

// CoverageBuildInfo returns the coverage build timestamp for cache-busting.
func (h *Handler) CoverageBuildInfo(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeature(w, r, capabilities.KeyCoverageTiles) {
		return
	}
	if !h.coverageLoaded() {
		writeFeatureUnavailable(w, r, capabilities.KeyCoverageTiles, capabilities.ReasonMissingArtifacts)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{
		"buildTimestamp": h.CoverageReader.BuildTimestamp(),
	})
}

// coverageLoaded reports whether the coverage grids are loaded in this
// process (the handle exists and found its directory at the last load).
func (h *Handler) coverageLoaded() bool {
	return h.CoverageReader != nil && h.CoverageReader.Loaded()
}
