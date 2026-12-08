package geodata

import (
	"errors"
	"math"
	"testing"
)

func TestValidateRectangle(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    BBox
		max  float64
		rule string // "" = valid
	}{
		{"ok", BBox{MinLon: 11.3, MinLat: 46.2, MaxLon: 12.4, MaxLat: 46.9}, 25, ""},
		// 11.30 − 11.25 is 0.04999… in floating point: still the minimum.
		{"minimum side with float noise", BBox{MinLon: 11.25, MinLat: 46.2, MaxLon: 11.30, MaxLat: 46.25}, 25, ""},
		{"side too short", BBox{MinLon: 11.25, MinLat: 46.2, MaxLon: 11.29, MaxLat: 46.9}, 25, RectangleRuleSide},
		{"exactly the maximum area", BBox{MinLon: 0, MinLat: 40, MaxLon: 5, MaxLat: 45}, 25, ""},
		{"too large", BBox{MinLon: 0, MinLat: 40, MaxLon: 5.1, MaxLat: 45}, 25, RectangleRuleArea},
		{"smaller setting", BBox{MinLon: 0, MinLat: 40, MaxLon: 2, MaxLat: 42}, 3, RectangleRuleArea},
		{"default for an unset setting", BBox{MinLon: 0, MinLat: 40, MaxLon: 5, MaxLat: 45}, 0, ""},
		{"edge of the range", BBox{MinLon: 179, MinLat: 84, MaxLon: 180, MaxLat: 85}, 25, ""},
		{"beyond 85°", BBox{MinLon: 10, MinLat: 84.5, MaxLon: 11, MaxLat: 85.5}, 25, RectangleRuleRange},
		{"beyond 180°", BBox{MinLon: 179.5, MinLat: 10, MaxLon: 180.5, MaxLat: 11}, 25, RectangleRuleRange},
		{"min not below max", BBox{MinLon: 12, MinLat: 46, MaxLon: 11, MaxLat: 47}, 25, RectangleRuleRange},
		{"not finite", BBox{MinLon: math.NaN(), MinLat: 46, MaxLon: 11, MaxLat: 47}, 25, RectangleRuleRange},
	} {
		err := tc.b.ValidateRectangle(tc.max)
		if tc.rule == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		var ae *AreaError
		if !errors.As(err, &ae) || ae.Code != CodeBBoxInvalid || ae.Params["rule"] != tc.rule || !errors.Is(err, ErrInvalidArea) {
			t.Errorf("%s: %v, want rule %s", tc.name, err, tc.rule)
			continue
		}
		want := tc.max
		if want <= 0 {
			want = DefaultMaxBBoxSqDeg
		}
		if ae.Params["max_sq_deg"] != want {
			t.Errorf("%s: params %v", tc.name, ae.Params)
		}
	}
}

func TestNewRectangleID(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id := NewRectangleID()
		if !rectangleIDPattern.MatchString(id) || !ValidID(id) || seen[id] {
			t.Fatalf("id %q", id)
		}
		seen[id] = true
	}
}

func TestValidateAreaSources(t *testing.T) {
	for _, tc := range []struct {
		a     Area
		valid bool
	}{
		{Area{ID: "austria", Kind: AreaKindCatalog, SourceIDs: []string{"austria"}}, true},
		// An adopted area outside the catalogue keeps its own source.
		{Area{ID: "testland", Kind: AreaKindCatalog, SourceIDs: []string{"testland"}}, true},
		{Area{ID: "austria", Kind: AreaKindCatalog, SourceIDs: []string{}}, false},
		{Area{ID: "austria", Kind: AreaKindCatalog, SourceIDs: []string{"germany"}}, false},
		{Area{ID: "area-1", Kind: AreaKindBBox, SourceIDs: []string{"austria", "nord-est"}}, true},
		// A vanished source is reported by the refresh as source_missing.
		{Area{ID: "area-1", Kind: AreaKindBBox, SourceIDs: []string{"san-marino"}}, true},
		{Area{ID: "area-1", Kind: AreaKindBBox, SourceIDs: nil}, false},
		{Area{ID: "area-1", Kind: AreaKindBBox, SourceIDs: []string{"austria", "austria"}}, false},
		{Area{ID: "area-1", Kind: AreaKindBBox, SourceIDs: []string{"dach"}}, false},
		{Area{ID: "area-1", Kind: AreaKindBBox, SourceIDs: []string{"europe"}}, false},
		{Area{ID: "area-1", Kind: AreaKindBBox, SourceIDs: []string{"testland"}}, false},
	} {
		err := ValidateAreaSources(tc.a)
		var ae *AreaError
		switch {
		case tc.valid && err != nil:
			t.Errorf("%s %v: %v", tc.a.Kind, tc.a.SourceIDs, err)
		case !tc.valid && (!errors.As(err, &ae) || ae.Code != CodeSourcesInvalid || ae.Params["area"] != tc.a.ID):
			t.Errorf("%s %v: %v, want sources_invalid", tc.a.Kind, tc.a.SourceIDs, err)
		}
	}
}

func TestSameFeed(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://h.invalid/europe/germany/updates", "https://h.invalid/europe/germany/updates", true},
		{"https://h.invalid/europe/germany-updates", "https://h.invalid/europe/germany/updates", true},
		{"http://h.invalid/europe/germany-updates/", "https://h.invalid/europe/germany/updates", true},
		{"https://h.invalid/europe/north-macedonia-updates", "https://h.invalid/europe/macedonia/updates", false},
		{"https://h.invalid/old-updates", "https://h.invalid/europe/liechtenstein/updates", false},
		{"", "https://h.invalid/europe/germany/updates", false},
		{"", "", false},
	} {
		if got := sameFeed(tc.a, tc.b); got != tc.want {
			t.Errorf("sameFeed(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}
