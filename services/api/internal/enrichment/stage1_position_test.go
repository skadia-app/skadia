package enrichment

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	suncalc "github.com/sixdouglas/suncalc"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestHasStartPosition(t *testing.T) {
	tests := []struct {
		name     string
		lat, lng float64
		want     bool
	}{
		{name: "both zero is missing", want: false},
		{name: "equator", lat: 0, lng: 36.0, want: true},
		{name: "prime meridian", lat: 51.5, lng: 0, want: true},
		{name: "regular", lat: 48.1, lng: 11.5, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &model.ActivityData{StartLat: tt.lat, StartLng: tt.lng}
			if got := hasStartPosition(d); got != tt.want {
				t.Errorf("hasStartPosition(%v, %v) = %v, want %v", tt.lat, tt.lng, got, tt.want)
			}
		})
	}
}

type positionTestGeocoder struct {
	calls [][2]float64
}

func (g *positionTestGeocoder) Reverse(_ context.Context, _ *database.DB, _ string, spot Spot) (*GeoResult, error) {
	g.calls = append(g.calls, [2]float64{spot.Lat, spot.Lng})
	return &GeoResult{City: "Resolved"}, nil
}

func TestAddLocationFieldsEndpointPositions(t *testing.T) {
	tests := []struct {
		name       string
		start, end [2]float64
		virtual    bool
		wantCalls  [][2]float64
		wantFields map[string]any
	}{
		{name: "equator endpoints", start: [2]float64{0, 36}, end: [2]float64{0, 37}, wantCalls: [][2]float64{{0, 36}, {0, 37}}, wantFields: map[string]any{"start_city": "Resolved", "end_city": "Resolved"}},
		{name: "prime meridian endpoints", start: [2]float64{51.5, 0}, end: [2]float64{51.75, 0}, wantCalls: [][2]float64{{51.5, 0}, {51.75, 0}}, wantFields: map[string]any{"start_city": "Resolved", "end_city": "Resolved"}},
		{name: "negative axis coordinates", start: [2]float64{0, -36}, end: [2]float64{-35, 0}, wantCalls: [][2]float64{{0, -36}, {-35, 0}}, wantFields: map[string]any{"start_city": "Resolved", "end_city": "Resolved"}},
		{name: "missing start", end: [2]float64{0, 37}, wantCalls: [][2]float64{{0, 37}}, wantFields: map[string]any{"end_city": "Resolved"}},
		{name: "missing end", start: [2]float64{0, 36}, wantCalls: [][2]float64{{0, 36}}, wantFields: map[string]any{"start_city": "Resolved"}},
		{name: "both missing", wantFields: map[string]any{}},
		{name: "virtual", start: [2]float64{0, 36}, end: [2]float64{51.5, 0}, virtual: true, wantFields: map[string]any{}},
		{name: "regular", start: [2]float64{48.1, 11.5}, end: [2]float64{48.2, 11.6}, wantCalls: [][2]float64{{48.1, 11.5}, {48.2, 11.6}}, wantFields: map[string]any{"start_city": "Resolved", "end_city": "Resolved"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := &model.ActivityData{
				StartLat: tt.start[0], StartLng: tt.start[1],
				EndLat: tt.end[0], EndLng: tt.end[1], IsVirtual: tt.virtual,
			}
			geocoder := &positionTestGeocoder{}
			fields := map[string]any{}
			if err := addLocationFields(context.Background(), nil, "", "", data, geocoder, fields); err != nil {
				t.Fatalf("addLocationFields: %v", err)
			}
			if !slices.Equal(geocoder.calls, tt.wantCalls) {
				t.Errorf("geocoded positions = %v, want %v", geocoder.calls, tt.wantCalls)
			}
			if !reflect.DeepEqual(fields, tt.wantFields) {
				t.Errorf("location fields = %v, want %v", fields, tt.wantFields)
			}
		})
	}
}

func TestCalculateSunTimesUsesEndPositionAfterActivity(t *testing.T) {
	startedAt := time.Date(2026, 6, 21, 10, 0, 0, 0, time.UTC)
	endedAt := startedAt.Add(time.Hour)
	startSunset := suncalc.GetTimes(startedAt, 35, -20)[suncalc.Sunset].Value
	if !startSunset.After(endedAt) {
		t.Fatal("fixture must end before sunset at the start position")
	}
	tests := []struct {
		name         string
		endLat       float64
		endLng       float64
		wantLat      float64
		wantLng      float64
		wantFallback bool
	}{
		{name: "equator east", endLat: 0, endLng: 40, wantLat: 0, wantLng: 40},
		{name: "equator west", endLat: 0, endLng: -60, wantLat: 0, wantLng: -60},
		{name: "prime meridian", endLat: 20, endLng: 0, wantLat: 20, wantLng: 0},
		{name: "regular", endLat: 20, endLng: 40, wantLat: 20, wantLng: 40},
		{name: "missing end falls back to start", wantLat: 35, wantLng: -20, wantFallback: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Use the underlying astronomy calculation as the independent oracle
			// for which endpoint is selected, not CalculateSunTimes itself.
			want := suncalc.GetTimes(startedAt, tt.wantLat, tt.wantLng)[suncalc.Sunset].Value
			if want.IsZero() || !want.After(endedAt) {
				t.Fatal("fixture must have a sunset after the activity")
			}
			if !tt.wantFallback && want.Sub(startSunset).Abs() < time.Minute {
				t.Fatal("end and start sunsets must be distinguishable")
			}
			got := CalculateSunTimes(35, -20, tt.endLat, tt.endLng, startedAt, endedAt, nil)
			if got.SunsetAt == nil || !got.SunsetAt.Equal(want) {
				t.Errorf("sunset = %v, want %v", got.SunsetAt, want)
			}
		})
	}
}
