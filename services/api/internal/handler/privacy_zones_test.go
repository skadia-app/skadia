package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The answer to a saved zone names what became private.
func TestPrivacyZoneAnswersNameHiddenSegments_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/privacy-zones", h.CreatePrivacyZone)
	r.Put("/api/v1/privacy-zones/{id}", h.UpdatePrivacyZone)
	userID := insertTestUser(t, pool)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, userID) })
	near := insertTestSegment(t, pool, userID, TestSegmentOpts{Track: "LINESTRING(8 49, 8.001 49.001)"})
	far := insertTestSegment(t, pool, userID, TestSegmentOpts{Track: "LINESTRING(8.01 49, 8.011 49.001)"})

	place := createHandlerPlace(t, h, userID, "public", nil) // at 8, 49
	region, err := h.DB.CreateTargetRegion(t.Context(), userID, model.TargetRegionCreate{RegionKind: "custom",
		Name: "region", Visibility: "public", OriginKey: "manual",
		GeometryGeoJSON: `{"type":"Polygon","coordinates":[[[8.01,49],[8.02,49],[8.02,49.01],[8.01,49]]]}`})
	if err != nil {
		t.Fatal(err)
	}

	var hidden []string
	zoneID := ""
	save := func(method, path, body string, wantStatus int, want ...string) {
		t.Helper()
		rec := performSegmentRequest(t, r, method, path, body, userID)
		if rec.Code != wantStatus {
			t.Fatalf("%s %s: status = %d, want %d; body: %s", method, path, rec.Code, wantStatus, rec.Body.String())
		}
		var answer struct {
			ID             string `json:"id"`
			RadiusM        int    `json:"radius_m"`
			HiddenSegments []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"hidden_segments"`
			HiddenPlaces  []model.TargetObjectRef `json:"hidden_places"`
			HiddenRegions []model.TargetObjectRef `json:"hidden_regions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.ID == "" || answer.RadiusM == 0 || answer.HiddenSegments == nil || len(answer.HiddenSegments) != len(want) {
			t.Fatalf("answer = %s, want the zone and %d segments", rec.Body.String(), len(want))
		}
		for i, segmentID := range want {
			if answer.HiddenSegments[i].ID != segmentID || answer.HiddenSegments[i].Name == "" {
				t.Fatalf("hidden segments = %+v, want %v", answer.HiddenSegments, want)
			}
		}
		if answer.HiddenPlaces == nil || answer.HiddenRegions == nil {
			t.Fatalf("answer = %s, want lists of places and regions", rec.Body.String())
		}
		for _, object := range append(answer.HiddenPlaces, answer.HiddenRegions...) {
			hidden = append(hidden, object.Name)
		}
		zoneID = answer.ID
	}
	save(http.MethodPost, "/api/v1/privacy-zones", `{"name":"Zone","lat":49,"lng":8,"radius_m":50}`, http.StatusCreated, near)
	save(http.MethodPut, "/api/v1/privacy-zones/"+zoneID, `{"name":"Home"}`, http.StatusOK)
	save(http.MethodPut, "/api/v1/privacy-zones/"+zoneID, `{"radius_m":1000}`, http.StatusOK, far)
	if want := []string{place.Name, region.Name}; !slices.Equal(hidden, want) {
		t.Errorf("hidden places and regions = %v, want %v", hidden, want)
	}
}
