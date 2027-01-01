package tools

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// What a tool answers differently to a program outside of Skadia. Such a
// program gets no references and cannot be asked a question during a call, so
// its answers are complete in themselves and name no step it cannot take.

// calledFromOutside reports whether the running call came through an external
// access.
func calledFromOutside(ctx context.Context) bool { return agent.AccessFrom(ctx).IsExternal() }

// noReferences is the store of an external access. It is no failed store:
// nothing is ever written, and every reference is unknown.
type noReferences struct{}

func (noReferences) issue(database.RouteReferenceKind, int, [][]byte) ([]database.RouteReference, error) {
	return nil, errReferencesUnavailable
}

func (noReferences) load(database.RouteReferenceKind, int, string) (database.RouteReference, error) {
	return database.RouteReference{}, errNoReference
}

// handsOutReferences reports whether the access of the call works with
// references at all.
func (deps *Deps) handsOutReferences() bool {
	_, none := deps.references().(noReferences)
	return !none
}

const (
	errRoutePointCoordinates = routePointError("needs both lat and lng")
	errRoutePointNoRefs      = routePointError("has a ref, which is unknown through this access; pass lat and lng instead")
	errPreviewNoRefs         = agent.ToolInputError("preview_token is unknown through this access; pass the geometry of the planned route as route_geometry")

	routePointUsable      = "lat_lng"
	routePointNeedsAccess = "needs_access_point"
	routePointsNote       = "route_point lat_lng: pass lat and lng of the match directly as a route point. " +
		"route_point needs_access_point: the coordinates only show where a line or an area lies, or its shape is unknown; " +
		"do not plan to them, ask the user for an access point."

	routeNotSaved = "This route is not stored and cannot be saved through this access. geometry holds its line."

	consentNotPossible     = "not_possible_through_this_access"
	consentNotPossibleNext = "report_that_consent_cannot_be_given_through_this_access"
	consentNotPossibleText = "This lookup would send data to an external service and needs the user's consent, which cannot be asked for through this access. Nothing was sent. The user can look it up in Skadia instead."
)

// obstacleAccess stands for every route of an access that can save none. The
// chat never shows it, so it is not among the reasons the app translates.
const obstacleAccess routeObstacle = "saving_not_possible_through_this_access"

// consentMissing is the answer of a tool that asks an external service only
// with the user's consent, when nobody can be asked for it.
func consentMissing(access agent.AccessRef) map[string]any {
	data := map[string]any{
		"status":          "requires_user_confirmation",
		"external_status": "requires_user_confirmation",
		"blocking_reason": "requires_user_confirmation",
	}
	if access.IsExternal() {
		data["next_action"], data["user_message"] = consentNotPossibleNext, consentNotPossibleText
	}
	return data
}

// describePlaces says for each match whether its coordinates can be used for
// a route. It takes the place of the references.
func describePlaces(result map[string]any, candidates []placeCandidate) {
	usable := false
	for _, c := range candidates {
		c.row["route_point"] = routePointNeedsAccess
		if c.place.isPrecise() {
			c.row["route_point"], usable = routePointUsable, true
		}
	}
	result["route_points_note"] = routePointsNote
	result["next_action"] = "ask_for_an_access_point"
	if usable {
		result["next_action"] = "pass_lat_and_lng_then_check_routing_coverage"
	}
}
