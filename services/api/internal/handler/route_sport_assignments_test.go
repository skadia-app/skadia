package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func assignRouteSportsRequest(t *testing.T, h *Handler, userID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/routes/sport-assignments", strings.NewReader(body))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	h.AssignRouteSports(rec, req)
	return rec
}

func TestAssignRouteSports_RejectsInvalidRequests(t *testing.T) {
	h := &Handler{}
	for name, body := range map[string]string{
		"empty":     `{"assignments":[]}`,
		"no id":     `{"assignments":[{"route_id":"","sport_type":"hiking"}]}`,
		"unknown":   `{"assignments":[{"route_id":"a","sport_type":"unknown"}]}`,
		"duplicate": `{"assignments":[{"route_id":"a","sport_type":"hiking"},{"route_id":"a","sport_type":"cycling"}]}`,
		"same ID":   `{"assignments":[{"route_id":"a","sport_type":"hiking"},{"route_id":"A","sport_type":"cycling"}]}`,
	} {
		if rec := assignRouteSportsRequest(t, h, "user", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400; body: %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestOpenSportRoute_EditableCopyableAndAssignable_Integration(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := routePublicationRouter(h)
	userID := insertTestUser(t, pool)
	platform, sourceID := "garmin", "open-"+userID
	routeID, err := h.DB.CreateRouteFromImport(context.Background(), userID, &model.RouteImportData{
		Name: "open", SportType: "unknown", Profile: "outdoor",
		GeometryGeoJSON: `{"type":"LineString","coordinates":[[11.0,47.0],[11.1,47.1]]}`,
		WaypointsJSON:   "[]", SegmentsJSON: "[]",
		SourcePlatform: &platform, SourceID: &sourceID,
	})
	if err != nil {
		t.Fatalf("CreateRouteFromImport: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM planned_routes WHERE user_id = $1", userID)
	})

	if rec := patchRouteRequest(t, h, userID, routeID, []byte(`{"name":"renamed"}`)); rec.Code != http.StatusOK {
		t.Fatalf("rename status = %d; body: %s", rec.Code, rec.Body.String())
	}
	fork := `{"name":"copy","source_route_version":2,"operation_id":"fork-open"}`
	if rec := performRoutePublicationRequest(t, r, http.MethodPost, "/api/v1/routes/"+routeID+"/fork", fork, userID); rec.Code != http.StatusCreated {
		t.Fatalf("fork status = %d; body: %s", rec.Code, rec.Body.String())
	}

	snapshot, err := h.DB.CreatePlannedRouteSnapshot(context.Background(), model.CreatePlannedRouteSnapshotInput{
		RouteID: routeID, UserID: userID, SourceRouteVersion: 2, OperationID: "snapshot-open",
	})
	if err != nil {
		t.Fatalf("CreatePlannedRouteSnapshot: %v", err)
	}
	publish := `{"route_snapshot_id":"` + snapshot.ID + `","source_route_version":2,"operation_id":"publish-open"}`
	if rec := performRoutePublicationRequest(t, r, http.MethodPost, "/api/v1/routes/"+routeID+"/publish-course", publish, userID); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no sport") {
		t.Fatalf("publish status = %d, want 400 for the open sport; body: %s", rec.Code, rec.Body.String())
	}

	rec := assignRouteSportsRequest(t, h, userID, `{"assignments":[{"route_id":"`+routeID+`","sport_type":"hiking"}]}`)
	var response AssignRouteSportsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, error %v; body: %s", rec.Code, err, rec.Body.String())
	}
	if len(response.AssignedRouteIDs) != 1 || response.AssignedRouteIDs[0] != routeID {
		t.Fatalf("assigned = %v, want %s", response.AssignedRouteIDs, routeID)
	}
	if rec := patchRouteRequest(t, h, userID, routeID, []byte(`{"sport_type":"unknown"}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("reopening the sport: status = %d, want 400", rec.Code)
	}
}
