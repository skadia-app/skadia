package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
)

// The answer to a saved zone names the segments that became private.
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
		zoneID = answer.ID
	}
	save(http.MethodPost, "/api/v1/privacy-zones", `{"name":"Zone","lat":49,"lng":8,"radius_m":50}`, http.StatusCreated, near)
	save(http.MethodPut, "/api/v1/privacy-zones/"+zoneID, `{"name":"Home"}`, http.StatusOK)
	save(http.MethodPut, "/api/v1/privacy-zones/"+zoneID, `{"radius_m":1000}`, http.StatusOK, far)
}
