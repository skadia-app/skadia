package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestAttachRoutePreviewNormalizesFeatureGeometryWithElevation(t *testing.T) {
	userID := "00000000-0000-0000-0000-000000000123"
	result := map[string]any{
		"type": "FeatureCollection",
		"features": []any{map[string]any{
			"type": "Feature",
			"geometry": map[string]any{
				"type": "LineString",
				"coordinates": []any{
					[]any{7.0, 47.0, 500.0},
					[]any{7.1, 47.1, 510.0},
				},
			},
			"properties": map[string]any{},
		}},
	}

	deps, _ := withReferences(&Deps{}, userID)
	attachRoutePreview(deps, userID, result, "hiking-mountain", "hiking-mountain", "test:1")
	token, ok := result["route_preview_token"].(string)
	if !ok || token == "" {
		t.Fatalf("route_preview_token missing from %#v", result)
	}

	if got := result["geometry_geojson"]; got != `{"type":"LineString","coordinates":[[7,47],[7.1,47.1]]}` {
		t.Fatalf("geometry_geojson = %v", got)
	}
}

func TestPrepareSavePlannedRouteRejectsTamperedPreviewMetadata(t *testing.T) {
	userID := "00000000-0000-0000-0000-000000000123"
	geometry := `{"type":"LineString","coordinates":[[7,47],[7.1,47.1]]}`
	result := map[string]any{
		"type": "FeatureCollection",
		"features": []any{map[string]any{
			"type": "Feature",
			"geometry": map[string]any{
				"type":        "LineString",
				"coordinates": []any{[]any{7.0, 47.0}, []any{7.1, 47.1}},
			},
			"properties": map[string]any{
				"segments": []any{map[string]any{
					"from_idx": 0,
					"to_idx":   1,
					"surface":  "gravel",
				}},
			},
		}},
	}
	deps, _ := withReferences(&Deps{}, userID)
	attachRoutePreview(deps, userID, result, "hiking-mountain", "hiking-mountain", "test:1")
	token := result["route_preview_token"].(string)

	raw, err := json.Marshal(map[string]any{
		"preview_token":    token,
		"name":             "Test Route",
		"sport_type":       "hiking",
		"profile":          "hiking-mountain",
		"geometry_geojson": geometry,
		"segments": []any{map[string]any{
			"from_waypoint":  "start",
			"to_waypoint":    "end",
			"mode":           "routed",
			"smooth":         false,
			"distance_m":     100,
			"elevation_gain": 0,
			"elevation_loss": 0,
			"sub_segments": []any{map[string]any{
				"from_idx": 0,
				"to_idx":   1,
				"surface":  "asphalt",
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := prepareSavePlannedRoute(t.Context(), deps, userID, raw); err == nil || !strings.Contains(err.Error(), "route metadata does not match preview") {
		t.Fatalf("prepareSavePlannedRoute err = %v, want route metadata mismatch", err)
	}
}

// The byte budget of all previews has to hold a useful number of them, also
// of the largest ones the geometry check allows.
func TestRoutePreviewPayloadSize(t *testing.T) {
	const budget = 128 << 20
	for _, tc := range []struct {
		name             string
		vertices, segs   int
		tagged, enriched bool
		maxBytes         int
	}{
		{"typical", 500, 10, false, false, 100 << 10},
		{"worst case", maxRouteGeometryVertices, 1, true, true, 1 << 20},
	} {
		kept := &memoryReferences{}
		deps := &Deps{services: &readServices{references: kept}}
		result := syntheticRoutePreviewResult(tc.vertices, tc.segs, tc.tagged, tc.enriched)
		attachRoutePreview(deps, "user", result, "hiking-mountain", "hiking-mountain", "test:1")
		size := len(kept.payloads[string(database.RouteReferencePreview)+stringValue(result["route_preview_token"])].Payload)
		t.Logf("%s: %d vertices take %d KiB", tc.name, tc.vertices, size>>10)
		if size == 0 || size > tc.maxBytes || budget/size < 100 {
			t.Errorf("%s: %d bytes, budget holds %d", tc.name, size, budget/max(size, 1))
		}
	}
}

// Without the store a route is still shown, but says that it cannot be saved.
func TestRouteWithoutStoreIsShownWithoutKey(t *testing.T) {
	result := syntheticRoutePreviewResult(3, 1, false, false)
	attachRoutePreview(&Deps{}, "user", result, "hiking-mountain", "hiking-mountain", "test:1")
	if _, ok := result["route_preview_token"]; ok || result["route_preview_status"] != "not_saveable_now" || result["geometry_geojson"] == nil {
		t.Fatalf("result = %v", result)
	}
}

// syntheticRoutePreviewResult builds a routing result shaped like the router
// output: a LineString with elevation, one segment per segEvery vertices with
// every optional tag set when tagged, a per-vertex elevation profile and,
// when withEnrichment, range lists for each enrichment key.
func syntheticRoutePreviewResult(vertices, segEvery int, tagged, withEnrichment bool) map[string]any {
	coords := make([]any, vertices)
	profile := make([]any, vertices)
	for i := range vertices {
		lng := 11.123456789012 + float64(i)*0.000731234567
		lat := 47.123456789012 + float64(i)*0.000412345678
		coords[i] = []any{lng, lat, 1234.5 + float64(i%300)}
		profile[i] = map[string]any{"dist_m": float64(i) * 61.234567891, "ele_m": 1234.5 + float64(i%300)}
	}
	var segments []any
	for from := 0; from < vertices-1; from += segEvery {
		to := min(from+segEvery, vertices-1)
		seg := map[string]any{
			"from_idx": from, "to_idx": to,
			"from_dist_m": float64(from) * 61.234567891, "to_dist_m": float64(to) * 61.234567891,
			"highway": "track", "surface": "gravel", "osm_way_id": int64(123456789 + from),
		}
		if tagged {
			for k, v := range map[string]string{
				"sac_scale": "mountain_hiking", "mtb_scale": "2", "tracktype": "grade3",
				"mtb_scale_uphill": "3", "via_ferrata_scale": "2", "trail_visibility": "good",
			} {
				seg[k] = v
			}
		}
		segments = append(segments, seg)
	}
	props := map[string]any{"segments": segments, "elevation_profile": profile}
	if withEnrichment {
		ranges := make([]any, 0, vertices/20)
		for i := 0; i+10 < vertices; i += 20 {
			ranges = append(ranges, []any{i, i + 10})
		}
		props["forest_pct"] = 42.5
		props["protected_pct"] = 12.25
		for _, key := range []string{"forest_ranges", "protected_ranges", "sac_ranges", "mtb_ranges", "vf_ranges", "vf_unknown_ranges"} {
			props[key] = ranges
		}
	}
	return map[string]any{
		"type":           "FeatureCollection",
		"routing_engine": "synthetic",
		"features": []any{map[string]any{
			"type":       "Feature",
			"geometry":   map[string]any{"type": "LineString", "coordinates": coords},
			"properties": props,
		}},
	}
}
