package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// mountGeoRoutes registers the place search, geocoding, elevation, summit,
// explored area and isochrone routes. It expects the authenticated /api/v1
// router.
func mountGeoRoutes(r chi.Router, h *handler.Handler) {
	// Geo
	r.Get("/geo/visited-pois", h.GetVisitedPOIs)
	r.Get("/geo/search", h.SearchAddress)
	r.Get("/geo/area-map", h.GetAreaMap)

	// DEM Elevation
	r.Post("/elevation/query", h.QueryElevation)
	r.Post("/elevation/profile", h.ElevationProfile)
	r.Get("/elevation/relief", h.GetElevationRelief)

	// Explored area
	r.Get("/terra-incognita/coverage", h.GetTerraIncognitaCoverage)

	// Summits Collection
	r.Get("/summits/collection", h.GetSummitCollection)
	r.Get("/summits/tile-version", h.GetSummitTileVersion)
	r.Get("/summits/by-name/activities", h.GetSummitActivitiesByName)
	r.Get("/summits/{osm_id}/activities", h.GetSummitActivities)

	// Isochrone
	r.Post("/isochrone", h.Isochrone)

	// User-triggered enrichment backfills (non-admin, user-scoped).
	r.Get("/enrichment/geocoding-gap", h.GeocodingGap)
	r.Post("/enrichment/geocoding-backfill", h.GeocodingBackfill)

	// POI search
	r.Get("/search/pois", h.SearchPOIs)
}
