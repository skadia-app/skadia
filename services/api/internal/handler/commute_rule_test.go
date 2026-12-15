package handler

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCommuteRouteExists(t *testing.T) {
	const (
		start  = `{"field":"geofence","value":{"check":"start","lat":11,"lon":12}}`
		end    = `{"field":"geofence","value":{"check":"end","lat":13,"lon":14}}`
		home   = `{"field":"geofence","value":{"check":"end","lat":11,"lon":12}}`
		dwell  = `{"field":"geofence","value":{"check":"dwell","lat":13,"lon":14}}`
		scalar = `{"field":"has_gps","value":true}`
		split  = ` ]},{"conditions":[ `
	)
	for _, tc := range []struct {
		name, conditions string
		want             bool
	}{
		{"reverse", `{"field":"geofence","value":{"check":"start","lat":13,"lon":14}},{"field":"geofence","value":{"check":"end","lat":11,"lon":12}}`, true},
		{"second group after scalar", scalar + split + start + "," + end, true},
		{"scalar alongside route", start + "," + scalar + "," + end, true},
		{"different groups", start + split + end, false},
		{"round trip", scalar + split + start + "," + home + "," + dwell, true},
		{"unrelated dwell", start + "," + home + split + dwell, false},
		{"missing end", start + "," + dwell, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := model.AutomationRule{Branches: json.RawMessage(`[{"type":"if","condition_groups":[{"conditions":[` + tc.conditions + `]}]}]`)}
			if !json.Valid(rule.Branches) {
				t.Fatal("invalid fixture")
			}
			if got := commuteRouteExists(&rule, 11, 12, 13, 14, commuteRadiusM); got != tc.want {
				t.Fatalf("matched = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCommuteRuleRejectsContradictoryOrPartialInput(t *testing.T) {
	for _, body := range []string{
		`{"activity_id":"a","dest_lat":1}`,
		`{"activity_id":"a","dest_lon":2}`,
		`{"activity_id":"a","dest_lat":null,"dest_lon":2}`,
		`{"activity_id":"a","dest_lat":90.1,"dest_lon":0}`,
		`{"activity_id":"a","dest_lat":0,"dest_lon":-180.1}`,
		`{"activity_id":"a","dest_lat":0,"dest_lon":0,"dest_zone_id":"b"}`,
		`{"activity_id":"a","start_zone_id":"b","end_zone_id":"c"}`,
		`{"start_zone_id":"b"}`,
		`{"end_zone_id":"c"}`,
	} {
		rr := httptest.NewRecorder()
		h := &Handler{}
		h.CreateOrExtendCommuteRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/commute", "owner", "", body))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s: got HTTP %d, want 400", body, rr.Code)
		}
	}
}

func TestValidLatLng(t *testing.T) {
	for _, tc := range []struct {
		lat, lon float64
		want     bool
	}{
		{-90, 180, true}, {90, -180, true}, {0, 0, true},
		{-90.01, 0, false}, {0, 180.01, false},
		{math.Inf(1), 0, false}, {0, math.Inf(-1), false},
		{math.NaN(), 0, false}, {0, math.NaN(), false},
	} {
		if got := validLatLng(tc.lat, tc.lon); got != tc.want {
			t.Errorf("validLatLng(%v, %v) = %v, want %v", tc.lat, tc.lon, got, tc.want)
		}
	}
}

func TestCommuteRuleRoundTripHTTP(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	var activityID string
	if err := db.Pool.QueryRow(t.Context(), `
		INSERT INTO activities(user_id, sport_type, started_at, start_location, end_location)
		VALUES ($1, 'cycling', NOW(), ST_SetSRID(ST_Point(12, 11), 4326), ST_SetSRID(ST_Point(12, 11), 4326))
		RETURNING id`, userID).Scan(&activityID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dest string
		want int
	}{
		{"", http.StatusUnprocessableEntity},
		{`,"dest_lat":13,"dest_lon":14`, http.StatusCreated},
		{`,"dest_lat":13,"dest_lon":14`, http.StatusConflict},
		{`,"dest_lat":15,"dest_lon":16`, http.StatusOK},
	} {
		body := `{"activity_id":"` + activityID + `"` + tc.dest + `}`
		rr := httptest.NewRecorder()
		h.CreateOrExtendCommuteRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/commute", userID, "", body))
		if rr.Code != tc.want {
			t.Fatalf("destination %q: HTTP %d, want %d: %s", tc.dest, rr.Code, tc.want, rr.Body.String())
		}
	}
}
