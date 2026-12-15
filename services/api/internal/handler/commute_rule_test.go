package handler

import (
	"encoding/json"
	"math"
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

func TestValidCommuteCoordinates(t *testing.T) {
	for _, tc := range []struct {
		lat, lon float64
		want     bool
	}{
		{-90, 180, true}, {90, -180, true}, {0, 0, true},
		{-90.01, 0, false}, {0, 180.01, false},
		{math.Inf(1), 0, false}, {0, math.Inf(-1), false},
		{math.NaN(), 0, false}, {0, math.NaN(), false},
	} {
		if got := validCommuteCoordinates(tc.lat, tc.lon); got != tc.want {
			t.Errorf("validCommuteCoordinates(%v, %v) = %v, want %v", tc.lat, tc.lon, got, tc.want)
		}
	}
}
