package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// mountTargetRoutes registers the signed-in target object, access scope and
// governance routes. It expects the authenticated /api/v1 router. The target
// reads that also work without a sign-in are registered in mountPublicRoutes.
func mountTargetRoutes(r chi.Router, h *handler.Handler) {
	// Object access scopes
	r.Post("/access-scopes", h.CreateObjectAccessScope)
	r.Get("/access-scopes", h.ListObjectAccessScopes)
	r.Patch("/access-scopes/{id}", h.UpdateObjectAccessScope)

	// Target objects
	r.Post("/target-places", h.CreateTargetPlace)
	r.Patch("/target-places/{id}", h.UpdateTargetPlace)
	r.Delete("/target-places/{id}", h.DeleteTargetPlace)

	r.Post("/target-regions", h.CreateTargetRegion)
	r.Patch("/target-regions/{id}", h.UpdateTargetRegion)
	r.Delete("/target-regions/{id}", h.DeleteTargetRegion)

	r.Post("/target-collections", h.CreateTargetCollection)
	r.Patch("/target-collections/{id}", h.UpdateTargetCollection)
	r.Delete("/target-collections/{id}", h.DeleteTargetCollection)
	r.Post("/target-collections/{id}/members", h.AddTargetCollectionMember)
	r.Patch("/target-collections/{id}/members/{member_id}", h.UpdateTargetCollectionMember)
	r.Delete("/target-collections/{id}/members/{member_id}", h.DeleteTargetCollectionMember)

	r.Post("/target-overlays/reports", h.CreateTargetReport)
	r.Post("/target-overlays/reports/{id}/status", h.AddTargetReportStatus)
	r.Post("/target-overlays/content", h.CreateTargetUserContent)
	r.Delete("/target-overlays/content/{id}", h.DeleteTargetUserContent)

	r.Get("/governance-scopes", h.ListGovernanceScopes)
	r.Post("/governance-scopes", h.CreateGovernanceScope)
	r.Get("/governance-scopes/{id}", h.GetGovernanceScope)
	r.Patch("/governance-scopes/{id}", h.UpdateGovernanceScope)
	r.Post("/governance-scopes/{id}/roles", h.AddGovernanceRole)
	r.Patch("/governance-scopes/{id}/roles/{role_id}", h.UpdateGovernanceRole)
	r.Post("/governance-scopes/{id}/bindings", h.AddGovernanceBinding)
	r.Patch("/governance-scopes/{id}/bindings/{binding_id}", h.UpdateGovernanceBinding)
	r.Get("/governance/effective-targets", h.ListGovernanceEffectiveTargets)
}
