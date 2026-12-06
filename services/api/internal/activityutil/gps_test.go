package activityutil

import (
	"math"
	"testing"
)

func TestIsValidGPSCoord(t *testing.T) {
	tests := []struct {
		name string
		lat  float64
		lng  float64
		want bool
	}{
		{"valid alps", 47.2692, 11.4041, true},
		{"valid equator non-zero lng", 0.0, 10.0, true},
		{"valid prime meridian non-zero lat", 51.4769, 0.0, true},
		{"null island exact zero", 0.0, 0.0, false},
		{"null island spike", 0.0005, -0.0005, false},
		{"lat out of range high", 90.1, 10.0, false},
		{"lat out of range low", -90.1, 10.0, false},
		{"lng out of range high", 45.0, 180.1, false},
		{"lng out of range low", 45.0, -180.1, false},
		{"nan lat", math.NaN(), 10.0, false},
		{"inf lng", 45.0, math.Inf(1), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsValidGPSCoord(tc.lat, tc.lng); got != tc.want {
				t.Fatalf("IsValidGPSCoord(%v, %v) = %v, want %v", tc.lat, tc.lng, got, tc.want)
			}
		})
	}
}
