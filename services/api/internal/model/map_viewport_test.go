package model

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestMapViewportRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		raw             string
		longitude, zoom float64
	}{
		{`{"center":[0,0],"zoom":0,"viewMode":"off","baseStyle":"offline"}`, 0, 0},
		{`{"center":[370,51.25],"zoom":6.75,"viewMode":"tracks","baseStyle":"custom-17"}`, 10, 6.75},
		{`{"center":[-350,-90],"zoom":24,"viewMode":"heatmap","baseStyle":"Karte Süd"}`, 10, 24},
		{`{"center":[180,90],"zoom":12.125,"viewMode":"terra_incognita","baseStyle":"osm"}`, -180, 12.125},
	} {
		got, err := ParseMapViewport([]byte(tc.raw))
		if err != nil || got == nil {
			t.Fatalf("parse preference: %v", err)
		}
		if got.Center[0] != tc.longitude || got.Zoom != tc.zoom {
			t.Fatal("normalization changed viewport")
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ParseMapViewport(raw)
		if err != nil || *again != *got {
			t.Fatal("viewport roundtrip changed values")
		}
	}
	if v, err := ParseMapViewport([]byte(" null \n")); err != nil || v != nil {
		t.Fatalf("reset: %v", err)
	}
}

func TestMapViewportRejectsIncompleteOrInvalidValues(t *testing.T) {
	valid := `{"center":[1,2],"zoom":3.25,"viewMode":"tracks","baseStyle":"osm"}`
	for _, raw := range []string{
		``, `{}`, `[]`, `{"center":[1,2],"viewMode":"tracks","baseStyle":"osm"}`,
		strings.Replace(valid, `[1,2]`, `[1]`, 1), strings.Replace(valid, `[1,2]`, `[1,2,3]`, 1),
		strings.Replace(valid, `[1,2]`, `[null,2]`, 1), strings.Replace(valid, `[1,2]`, `[1,91]`, 1),
		strings.Replace(valid, `3.25`, `null`, 1), strings.Replace(valid, `3.25`, `"3.25"`, 1),
		strings.Replace(valid, `3.25`, `-1`, 1), strings.Replace(valid, `3.25`, `24.1`, 1),
		strings.Replace(valid, `3.25`, `1e999`, 1), strings.Replace(valid, `"tracks"`, `"unknown"`, 1),
		strings.Replace(valid, `"osm"`, `""`, 1), strings.Replace(valid, `"osm"`, `"line\nfeed"`, 1),
		strings.Replace(valid, `"osm"`, `"`+strings.Repeat("a", 257)+`"`, 1),
		strings.Replace(valid, `}`, `,"user_id":"other"}`, 1), valid + ` null`, strings.Repeat(" ", MapViewportMaxBytes) + valid,
	} {
		if _, err := ParseMapViewport([]byte(raw)); err == nil {
			t.Errorf("invalid viewport accepted (length %d)", len(raw))
		}
	}
	for _, n := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		v := MapViewport{Center: [2]float64{n, 0}, Zoom: 1, ViewMode: "off", BaseStyle: "osm"}
		if _, err := NormalizeMapViewport(v); err == nil {
			t.Fatal("nonfinite longitude accepted")
		}
		v.Center[0] = 0
		v.Center[1] = n
		if _, err := NormalizeMapViewport(v); err == nil {
			t.Fatal("nonfinite latitude accepted")
		}
		v.Center[1] = 0
		v.Zoom = n
		if _, err := NormalizeMapViewport(v); err == nil {
			t.Fatal("nonfinite zoom accepted")
		}
	}
}
