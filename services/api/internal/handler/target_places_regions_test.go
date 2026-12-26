package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestTargetPlaceHandlersEnforceVisibility(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ownerID := insertTestUser(t, pool)
	viewerID := insertTestUser(t, pool)
	otherID := insertTestUser(t, pool)
	scope := createHandlerAccessScope(t, h, ownerID, viewerID)

	privatePlace := createHandlerPlace(t, h, ownerID, "private", nil)
	publicPlace := createHandlerPlace(t, h, ownerID, "public", nil)
	sharedPlace := createHandlerPlace(t, h, ownerID, "shared", &scope.ID)

	rr := httptest.NewRecorder()
	h.ListTargetPlaces(rr, targetRequest(http.MethodGet, "/target-places", nil, viewerID))
	if rr.Code != http.StatusOK {
		t.Fatalf("viewer list status = %d body=%s", rr.Code, rr.Body.String())
	}
	var viewerResp struct {
		Places []model.TargetPlace `json:"places"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &viewerResp); err != nil {
		t.Fatalf("decode viewer response: %v", err)
	}
	assertHandlerPlaceIDs(t, viewerResp.Places, publicPlace.ID, sharedPlace.ID)
	assertHandlerPlaceIDsAbsent(t, viewerResp.Places, privatePlace.ID)

	rr = httptest.NewRecorder()
	h.ListTargetPlaces(rr, targetRequest(http.MethodGet, "/target-places", nil, otherID))
	if rr.Code != http.StatusOK {
		t.Fatalf("other list status = %d body=%s", rr.Code, rr.Body.String())
	}
	var otherResp struct {
		Places []model.TargetPlace `json:"places"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &otherResp); err != nil {
		t.Fatalf("decode other response: %v", err)
	}
	assertHandlerPlaceIDs(t, otherResp.Places, publicPlace.ID)
	assertHandlerPlaceIDsAbsent(t, otherResp.Places, privatePlace.ID, sharedPlace.ID)
}

func TestTargetPlaceHandlerConsumesLinkTokenAccess(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ownerID := insertTestUser(t, pool)
	rawToken := "target-place-link-token"
	linkHash := hashObjectAccessLinkToken(rawToken)
	scope, err := h.DB.CreateObjectAccessScope(context.Background(), model.ObjectAccessScopeInput{
		OwnerUserID: ownerID,
		ScopeKind:   "manual",
		CreatedBy:   ownerID,
		Grants: []model.ObjectAccessGrantInput{{
			PrincipalKind: "link_token",
			LinkTokenHash: &linkHash,
		}},
	})
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = h.DB.Pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope.ID)
	})

	sharedPlace := createHandlerPlace(t, h, ownerID, "shared", &scope.ID)
	rr := httptest.NewRecorder()
	h.ListTargetPlaces(rr, targetRequest(http.MethodGet, "/target-places?link_token="+rawToken, nil, ""))
	if rr.Code != http.StatusOK {
		t.Fatalf("link-token list status = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Places []model.TargetPlace `json:"places"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	assertHandlerPlaceIDs(t, resp.Places, sharedPlace.ID)
}

func TestTargetPlaceListQueryParamsAreEnforced(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	createHandlerPlace(t, h, userID, "public", nil)

	rr := httptest.NewRecorder()
	h.ListTargetPlaces(rr, targetRequest(http.MethodGet, "/target-places?include_geometry=false", nil, userID))
	if rr.Code != http.StatusOK {
		t.Fatalf("include_geometry=false status = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Places []model.TargetPlace `json:"places"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Places) == 0 {
		t.Fatal("expected at least one place")
	}
	for _, place := range resp.Places {
		if place.GeometryGeoJSON != "" {
			t.Fatalf("include_geometry=false returned geometry: %#v", place)
		}
	}

	rr = httptest.NewRecorder()
	h.ListTargetPlaces(rr, targetRequest(http.MethodGet, "/target-places?visibility_mode=bogus", nil, userID))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid visibility_mode status = %d body=%s, want 400", rr.Code, rr.Body.String())
	}
}

func TestTargetRegionHandlersValidateGeometry(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)

	body := []byte(`{"name":"bad region","region_kind":"custom","visibility":"public","origin_key":"manual"}`)
	rr := httptest.NewRecorder()
	h.CreateTargetRegion(rr, targetRequest(http.MethodPost, "/target-regions", body, userID))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", rr.Code, rr.Body.String())
	}
}

func createHandlerPlace(t *testing.T, h *Handler, userID, visibility string, scopeID *string) *model.TargetPlace {
	t.Helper()
	place, err := h.DB.CreateTargetPlace(context.Background(), userID, model.TargetPlaceCreate{
		Name:            visibility + " place",
		PlaceKind:       "custom",
		GeometryGeoJSON: `{"type":"Point","coordinates":[8,49]}`,
		Visibility:      visibility,
		AccessScopeID:   scopeID,
		OriginKey:       "manual",
	})
	if err != nil {
		t.Fatalf("CreateTargetPlace: %v", err)
	}
	t.Cleanup(func() {
		_, _ = h.DB.Pool.Exec(context.Background(), `DELETE FROM target_places WHERE id = $1`, place.ID)
	})
	return place
}

func createHandlerAccessScope(t *testing.T, h *Handler, ownerID, viewerID string) *model.ObjectAccessScope {
	t.Helper()
	scope, err := h.DB.CreateObjectAccessScope(context.Background(), model.ObjectAccessScopeInput{
		OwnerUserID: ownerID,
		ScopeKind:   "manual",
		CreatedBy:   ownerID,
		Grants: []model.ObjectAccessGrantInput{
			{PrincipalKind: "user", PrincipalUserID: &viewerID},
		},
	})
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = h.DB.Pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope.ID)
	})
	return scope
}

func targetRequest(method, path string, body []byte, userID string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if userID != "" {
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	}
	return req
}

func assertHandlerPlaceIDs(t *testing.T, places []model.TargetPlace, ids ...string) {
	t.Helper()
	for _, id := range ids {
		found := false
		for _, place := range places {
			if place.ID == id {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("places missing %s in %#v", id, places)
		}
	}
}

func assertHandlerPlaceIDsAbsent(t *testing.T, places []model.TargetPlace, ids ...string) {
	t.Helper()
	for _, id := range ids {
		for _, place := range places {
			if place.ID == id {
				t.Fatalf("places unexpectedly contain %s in %#v", id, places)
			}
		}
	}
}

func TestTargetObjectHandlersAskInPrivacyZone(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/target-places", h.CreateTargetPlace)
	r.Patch("/target-places/{id}", h.UpdateTargetPlace)
	r.Post("/target-regions", h.CreateTargetRegion)
	r.Patch("/target-regions/{id}", h.UpdateTargetRegion)
	ownerID := insertTestUser(t, pool)
	insertActivePrivacyZone(t, pool, ownerID, "POINT(8 49)", 100)

	ask := func(method, path, body string, wantStatus int) string {
		t.Helper()
		rec := performSegmentRequest(t, r, method, path, body, ownerID)
		var refused struct {
			Code, Detail string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusConflict || refused.Code != "segment_publish_privacy_confirmation_required" || strings.Contains(refused.Detail, "segment") {
			t.Fatalf("%s %s: status %d, %s; want the question about the zone", method, path, rec.Code, rec.Body.String())
		}
		rec = performSegmentRequest(t, r, method, path, strings.TrimSuffix(body, "}")+`,"privacy_zone_confirmed":true}`, ownerID)
		if rec.Code != wantStatus {
			t.Fatalf("%s %s confirmed: status %d, %s", method, path, rec.Code, rec.Body.String())
		}
		var saved map[string]struct{ ID string }
		if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
			t.Fatal(err)
		}
		return saved["place"].ID + saved["region"].ID
	}
	place := ask(http.MethodPost, "/target-places",
		`{"name":"Place","place_kind":"custom","origin_key":"manual","visibility":"public","geometry":"{\"type\":\"Point\",\"coordinates\":[8,49]}"}`, http.StatusCreated)
	region := ask(http.MethodPost, "/target-regions",
		`{"name":"Region","region_kind":"custom","origin_key":"manual","visibility":"public","geometry":"{\"type\":\"Polygon\",\"coordinates\":[[[7.9,48.9],[8.1,48.9],[8.1,49.1],[7.9,48.9]]]}"}`, http.StatusCreated)
	ask(http.MethodPatch, "/target-places/"+place, `{"geometry":"{\"type\":\"Point\",\"coordinates\":[8.0001,49]}"}`, http.StatusOK)
	ask(http.MethodPatch, "/target-regions/"+region, `{"geometry":"{\"type\":\"Polygon\",\"coordinates\":[[[7.8,48.9],[8.1,48.9],[8.1,49.1],[7.8,48.9]]]}"}`, http.StatusOK)
}
