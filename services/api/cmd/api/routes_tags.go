package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// mountTagRoutes registers the tag, tag zone and automation rule routes. It
// expects the authenticated /api/v1 router.
func mountTagRoutes(r chi.Router, h *handler.Handler) {
	r.Get("/tags", h.ListTags)
	r.Post("/tags", h.CreateTag)
	r.Patch("/tags/{id}", h.UpdateTag)
	r.Delete("/tags/{id}", h.DeleteTag)
	r.Get("/tags/{id}/delete-impact", h.GetTagDeleteImpact)
	r.Post("/tags/seed-defaults", h.SeedDefaultTags)
	r.Delete("/tags/orphan", h.DeleteOrphanTag)
	r.Get("/tags/{id}/activities", h.GetTagActivities)
	r.Post("/tags/{id}/assign-activities", h.AssignActivitiesToTag)
	r.Delete("/tags/{id}/activities", h.UnassignActivitiesFromTag)
	r.Get("/tags/{id}/merge-preview", h.GetTagMergePreview)
	r.Post("/tags/{id}/merge", h.MergeTag)
	r.Post("/tags/{id}/sync-location", h.SyncTagLocation)
	r.Get("/tags/{id}/cover", h.ServeTagCover)
	r.Post("/tags/{id}/cover-image", h.UploadTagCoverImage)
	r.Delete("/tags/{id}/cover-image", h.ClearTagCoverImage)

	// Tag Zones
	r.Get("/tag-zones/{tagId}", h.GetTagZone)
	r.Put("/tag-zones/{tagId}", h.UpsertTagZone)
	r.Delete("/tag-zones/{tagId}", h.DeleteTagZone)

	r.Post("/automation-rules/commute", h.CreateOrExtendCommuteRule)

	r.Get("/automation-rules", h.ListRules)
	r.Post("/automation-rules", h.CreateRule)
	r.Get("/automation-rules/{id}", h.GetRule)
	r.Put("/automation-rules/{id}", h.UpdateRule)
	r.Put("/automation-rules/{id}/gear-delivery", h.SetGearDelivery)
	r.Delete("/automation-rules/{id}", h.DeleteRule)
	r.Post("/automation-rules/apply", h.ApplyRules)
	r.Post("/automation-rules/{id}/apply", h.ApplySingleRule)
}
