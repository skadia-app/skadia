package tools

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

// memoryReferences keeps the references of one account for tests without a
// database.
type memoryReferences struct {
	mu       sync.Mutex
	payloads map[string][]byte
}

func (m *memoryReferences) issue(kind database.RouteReferenceKind, _ int, payloads [][]byte) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.payloads == nil {
		m.payloads = map[string][]byte{}
	}
	ids := make([]string, len(payloads))
	for i, payload := range payloads {
		ids[i] = uuid.NewString()
		m.payloads[string(kind)+ids[i]] = payload
	}
	return ids, nil
}

func (m *memoryReferences) load(kind database.RouteReferenceKind, _ int, id string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if payload, ok := m.payloads[string(kind)+id]; ok {
		return payload, nil
	}
	return nil, errNoReference
}

// withReferences binds deps to an account with references in memory and hands
// out the places.
func withReferences(deps *Deps, userID string, places ...routeResolverRef) (*Deps, []string) {
	unbound, bound := *deps, *deps
	unbound.services = nil
	bound.services = bindReadServices(context.Background(), &unbound, userID)
	bound.services.references = &memoryReferences{}
	return &bound, placeRefs(&bound, places...)
}

func placeRefs(deps *Deps, places ...routeResolverRef) []string {
	refs := make([]string, len(places))
	for i, place := range places {
		result := map[string]any{}
		handOutPlaces(deps, result, []placeCandidate{{map[string]any{}, place}})
		refs[i], _ = result["candidates"].([]map[string]any)[0]["ref"].(string)
	}
	return refs
}

func TestPlaceReferenceRoundTrip(t *testing.T) {
	place := routeResolverRef{Kind: "settlement", Source: "osm_pois", SourceID: "7", SourceOSMID: "8", ObjectKind: "node", GeometryKind: geosearch.GeometryPoint, Name: "Synthetic Start", Lat: 48, Lng: 11}
	deps, refs := withReferences(&Deps{}, "user", place, routeResolverRef{Name: "Out of range", Lat: 91})
	if got, err := loadPlace(deps, refs[0]); err != nil || got != place {
		t.Fatalf("place = %+v, %v", got, err)
	}
	preview := syntheticRoutePreviewResult(3, 1, false, false)
	attachRoutePreview(deps, "user", preview, "p", "p", "1")
	for _, raw := range []string{"", "not-a-route-ref", routeRefPrefix, routeRefPrefix + uuid.NewString(), refs[1], refs[0][len(routeRefPrefix):], routeRefPrefix + preview["route_preview_token"].(string)} {
		if _, err := loadPlace(deps, raw); err != errRoutePointRef {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

// Matches without a store remain an answer, and none of them looks usable for
// a route. A reference that cannot be checked is no wrong reference.
func TestPlacesWithoutStore(t *testing.T) {
	deps := &Deps{}
	result := map[string]any{"next_action": "use_candidate_ref"}
	handOutPlaces(deps, result, []placeCandidate{{map[string]any{"name": "Synthetic Pass"}, routeResolverRef{Name: "Synthetic Pass"}}})
	raw, _ := json.Marshal(result)
	if string(raw) != `{"candidates":[{"name":"Synthetic Pass"}],"count":1,"next_action":"report_that_places_cannot_be_used_for_routes_now","refs_unavailable":true}` {
		t.Fatalf("result = %s", raw)
	}
	empty := map[string]any{}
	handOutPlaces(deps, empty, nil)
	if raw, _ := json.Marshal(empty); string(raw) != `{"candidates":[],"count":0}` {
		t.Fatalf("no match = %s", raw)
	}
	ref := routeRefPrefix + uuid.NewString()
	_, err := resolveNamedRoutePoints(t.Context(), deps, namedRouteRefs("place_refs", []string{ref}))
	if _, told := errors.AsType[agent.ToolInputError](err); err == nil || told {
		t.Fatalf("failure of the store is told as a wrong reference: %v", err)
	}
	if !savedPlaces(deps)(ref) {
		t.Fatal("an unchecked reference counts as public")
	}
}
