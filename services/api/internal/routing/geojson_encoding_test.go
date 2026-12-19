package routing

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestRouteGeoJSONEncoding(t *testing.T) {
	profile := []ElevationPoint{{DistM: 0, EleM: nil}, {DistM: 25, EleM: new(4.5)}}
	emptyProfile := []ElevationPoint{}
	for _, r := range []*RouteResult{
		{},
		{Coordinates: []LatLonEle{}},
		{Coordinates: []LatLonEle{{Lon: -2, Lat: 1, Ele: 0}, {Lon: -3, Lat: 2, Ele: 4.5, EleValid: true}}, ElevationProfile: &profile},
		{ElevationProfile: &emptyProfile, Segments: []RouteSegment{}},
		{ApproachFrom: []LatLonEle{{Lat: 0, Lon: 1}, {Lat: 0, Lon: 2}}, ApproachTo: []LatLonEle{{Lat: 0, Lon: 3}}, DistanceM: 25.9, TotalDistanceM: 40},
		{Coordinates: []LatLonEle{{Ele: math.NaN()}}},
		{ElevationProfile: &[]ElevationPoint{{DistM: 0, EleM: new(math.Inf(1))}}},
	} {
		if got, want := r.ToGeoJSON(), r.ToGeoJSONWithExtras(nil); !bytes.Equal(got, want) {
			t.Fatalf("encodings differ: %s vs %s", got, want)
		}
		if !bytes.Equal(r.ToGeoJSON(), r.ToGeoJSONWithExtras(map[string]any{})) {
			t.Fatal("empty extras changed encoding")
		}
	}
	empty := (&RouteResult{}).ToGeoJSON()
	const wantEmpty = `{"features":[{"geometry":{"coordinates":[],"type":"LineString"},"properties":{"ascent_m":0,"cost":0,"descent_m":0,"distance_m":0,"elevation_profile":null,"segments":null,"stats":{"pass0_expansions":0,"pass0_duration_ms":0,"pass1_expansions":0,"pass1_duration_ms":0,"total_duration_ms":0},"total_distance_m":0},"type":"Feature"}],"type":"FeatureCollection"}`
	if string(empty) != wantEmpty {
		t.Fatalf("empty encoding = %s", empty)
	}
}

func TestRouteGeoJSONExtrasAndCoordinateOrder(t *testing.T) {
	r := &RouteResult{Coordinates: []LatLonEle{{Lon: -2, Lat: 1, Ele: 0}, {Lon: -3, Lat: 2, Ele: 4.5, EleValid: true}}, DistanceM: 25}
	extras := map[string]any{"distance_m": 30, "forest_pct": 12}
	before := r.ToGeoJSON()
	data := r.ToGeoJSONWithExtras(extras)
	var decoded struct {
		Features []struct {
			Geometry   struct{ Coordinates [][]float64 }
			Properties map[string]any
		}
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Features) != 1 {
		t.Fatalf("features: %s", data)
	}
	feature := decoded.Features[0]
	if !reflect.DeepEqual(feature.Geometry.Coordinates, [][]float64{{-2, 1, 0}, {-3, 2, 4.5}}) {
		t.Fatalf("coordinates changed: %v", feature.Geometry.Coordinates)
	}
	if feature.Properties["distance_m"] != float64(30) || feature.Properties["forest_pct"] != float64(12) {
		t.Fatalf("extras not applied: %s", data)
	}
	if !bytes.Equal(before, r.ToGeoJSON()) || len(extras) != 2 || extras["distance_m"] != 30 {
		t.Fatal("encoding mutated route or extras")
	}
	const fallback = `{"type":"FeatureCollection","features":[]}`
	for _, r := range []*RouteResult{{Coordinates: []LatLonEle{{Ele: math.NaN()}}}, {Coordinates: []LatLonEle{{Lon: math.Inf(1)}}}} {
		if string(r.ToGeoJSON()) != fallback {
			t.Fatalf("invalid number fallback: %s", r.ToGeoJSON())
		}
	}
	if string(r.ToGeoJSONWithExtras(map[string]any{"unsupported": make(chan int)})) != fallback {
		t.Fatal("unsupported extras must use fallback")
	}
}
