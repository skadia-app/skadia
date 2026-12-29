package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountRoutePlanningRoutes registers the routing, routing profile and
// planned route routes. It expects the authenticated /api/v1 router.
func mountRoutePlanningRoutes(r chi.Router, h *handler.Handler) {
	// Routing (BRouter proxy + auto-route suggestion)
	r.Post("/routing/route", h.RouteViabrouter)
	r.Post("/routes/suggest", h.SuggestRoutes)
	r.Get("/routing/status", h.RoutingGraphStatus)
	r.Post("/routing/route-internal", h.RouteCalculate)
	r.Route("/routing/profiles", func(r chi.Router) {
		r.Get("/", h.HandleListProfiles)
		r.Post("/", h.HandleCreateProfile)
		r.Post("/import", h.HandleImportProfiles)
		r.Get("/defaults/{name}", h.HandleGetProfileDefaults)
		r.Put("/{id}", h.HandleUpdateProfile)
		r.Delete("/{id}", h.HandleDeleteProfile)
		r.Get("/{id}/export", h.HandleExportProfile)
	})

	// Planned Routes (CRUD)
	r.Get("/routes", h.ListRoutes)
	r.Post("/routes", h.CreateRoute)
	r.With(middleware.RequireSessionJWT()).Post("/routes/gpx", h.CreateGPXRoute)
	r.Post("/routes/sport-assignments", h.AssignRouteSports)
	r.Get("/routes/{id}", h.GetRoute)
	r.Patch("/routes/{id}", h.UpdateRoute)
	r.Delete("/routes/{id}", h.DeleteRoute)
	r.Post("/routes/{id}/duplicate", h.DuplicateRoute)
	r.Post("/routes/{id}/snapshots", h.CreateRouteSnapshot)
	r.Post("/routes/{id}/publication-privacy-review", h.CreateRoutePublicationPrivacyReview)
	r.Post("/routes/{id}/publish-course", h.PublishRouteCourse)
	r.Post("/routes/{id}/fork", h.ForkRoute)
	r.Post("/routes/{id}/relationships", h.CreateRouteRelationship)
	r.Post("/route-publications/{id}/relationships", h.CreateRouteCourseRelationship)
	r.Get("/routes/{id}/gpx", h.ExportRouteGPX)
	r.Put("/routes/{id}/tags", h.SetRouteTags)
	r.Post("/routes/{id}/tags/{tagId}", h.AddRouteTag)
	r.Delete("/routes/{id}/tags/{tagId}", h.RemoveRouteTag)
	r.Post("/routes/{id}/photos", h.UploadRoutePhoto)
	r.Delete("/routes/{id}/photos/{photoId}", h.DeleteRoutePhoto)
	r.Put("/routes/{id}/photos/reorder", h.ReorderRoutePhotos)
	r.Get("/routes/{id}/photos/{photoId}/thumb", h.StreamRoutePhotoThumb)
	r.Get("/routes/{id}/photos/{photoId}/preview", h.StreamRoutePhotoPreview)
	r.Get("/routes/{id}/photos/{photoId}/full", h.StreamRoutePhotoFull)
	r.Post("/routes/from-activity/{activityId}", h.RouteFromActivity)
	r.Get("/routes/from-activity/{activityId}/draft", h.RouteDraftFromActivity)
	r.Get("/routes/from-activity/{activityId}/waypoints", h.RouteFromActivityWaypoints)
}
