package main

import (
	"context"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountMapRoutes registers the map tile, coverage, map layer and custom map
// routes. It expects the authenticated /api/v1 router.
func mountMapRoutes(r chi.Router, authRL *middleware.RateLimiter, h *handler.Handler, shutdownCtx context.Context) {
	// Tile proxy — authenticates and enforces per-user heatmap isolation
	r.Get("/tiles/*", h.ProxyMartinTile)

	// Coverage overlays of the map
	r.Get("/coverage/info", h.CoverageBuildInfo)
	r.Get("/coverage/tiles/*", h.CoverageTile)

	// Map layers — read access for every signed-in user
	r.Get("/map-layers", h.GetMapLayers)

	// Tiles of map layers the browser cannot load itself (session only: not
	// in the API-key scope policy). The limit is counted per process.
	tileRL := middleware.RateLimitPerUserProblem(middleware.NewRateLimiter(shutdownCtx), "map-tile:", 60, 600)
	r.With(tileRL).Get("/map-layers/{id}/tiles/{z}/{x}/{y}", h.GetMapLayerTile)

	// Notices about places that apply for a limited time (session only, too)
	noticeTileRL := middleware.RateLimitPerUserProblem(middleware.NewRateLimiter(shutdownCtx), "notice-tile:", 60, 600)
	r.Get("/geo-notices/status", h.GetGeoNoticeStatus)
	r.With(noticeTileRL).Get("/geo-notices/tiles/{z}/{x}/{y}", h.GetGeoNoticeTile)
	r.Get("/geo-notices/{id}", h.GetGeoNotice)
	r.With(middleware.RateLimitPerUserProblem(middleware.NewRateLimiter(shutdownCtx), "notice-route:", 1, 20)).
		Post("/geo-notices/route-closures", h.FindRouteClosures)
	r.Get("/geo-notices/avalanche/status", h.GetAvalancheStatus)
	r.With(noticeTileRL).Get("/geo-notices/avalanche/tiles/{z}/{x}/{y}", h.GetAvalancheTile)
	r.Get("/geo-notices/avalanche/report", h.GetAvalancheReport)

	r.Get("/geo-notices/weather/status", h.GetWeatherStatus)
	r.With(noticeTileRL).Get("/geo-notices/weather/tiles/{z}/{x}/{y}", h.GetWeatherTile)
	r.With(middleware.RateLimitPerUserProblem(middleware.NewRateLimiter(shutdownCtx), "weather-point:", 10, 60)).Post("/geo-notices/weather/at", h.WeatherAt)

	// The own map as others see it (session only). Nothing is kept: a change
	// of a zone or of what is shared counts with the next request.
	r.Get("/shared-map/summary", h.GetSharedMapSummary)
	r.With(middleware.RateLimitPerUserProblem(middleware.NewRateLimiter(shutdownCtx), "shared-map-tile:", 60, 600)).
		Get("/shared-map/tiles/{z}/{x}/{y}", h.GetSharedMapTile)

	// User-managed custom tile-URL layers
	r.Route("/map-layers/user", func(r chi.Router) {
		r.Get("/", h.GetUserMapLayers)
		r.With(tileRL).Get("/{id}/tiles/{z}/{x}/{y}", h.GetUserMapLayerTile)
		rateLimitMapLayerTenMin := func() int {
			v, err := h.Settings.GetInt("library.user_map_layer_rate_limit_per_10min")
			if err != nil {
				return 60
			}
			return v
		}
		r.With(middleware.RateLimitMapLayerWrite(authRL, rateLimitMapLayerTenMin)).Group(func(r chi.Router) {
			r.Post("/", h.CreateUserMapLayer)
			r.Patch("/{id}", h.PatchUserMapLayer)
			r.Delete("/{id}", h.DeleteUserMapLayer)
			r.Post("/sort", h.BulkSortUserMapLayers)
		})
	})

	// Custom Maps
	r.Get("/custom-maps", h.ListCustomMaps)
	r.Post("/custom-maps", h.CreateCustomMap)
	r.Put("/custom-maps/{mapID}", h.UpdateCustomMap)
	r.Delete("/custom-maps/{mapID}", h.DeleteCustomMap)
	r.Get("/custom-maps/{mapID}/markers", h.ListCustomMapMarkers)
	r.Post("/custom-maps/{mapID}/markers", h.CreateCustomMapMarker)
	r.Put("/custom-maps/{mapID}/markers/{markerID}", h.UpdateCustomMapMarker)
	r.Delete("/custom-maps/{mapID}/markers/{markerID}", h.DeleteCustomMapMarker)
	r.Get("/custom-maps/{mapID}/markers/{markerID}/image", h.ServeCustomMapMarkerImage)
	r.Post("/custom-maps/{mapID}/markers/{markerID}/image", h.UploadCustomMapMarkerImage)
	r.Delete("/custom-maps/{mapID}/markers/{markerID}/image", h.ClearCustomMapMarkerImage)
}
