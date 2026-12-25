package handler

import (
	"slices"
	"testing"
)

func descriptorKeys(ds []VariantDescriptor) []string {
	var keys []string
	for _, d := range ds {
		keys = append(keys, d.Key)
	}
	return keys
}

// A route that stands out in every respect gets all descriptors in a fixed
// order, which is the order the client shows them in.
func TestComputeDescriptors_AllInOrder(t *testing.T) {
	me := RouteCandidate{
		DistanceM: 10100, AscentM: 500, HasCoverage: true,
		MergedForestPct: 0.75, MergedRiverProximity: 0.5, MergedProtectedArea: 1,
		MergedTrafficClass: 0.125, MergedNoiseScore: 0.125,
		MaxMtbScale: 3, TaggedPctMtb: 0.5,
		MaxSacScale: 4, TaggedPctSac: 0.5,
		MaxViaFerrataScale: 2, TaggedPctVia: 0.5,
		MaxTrailVisibility: 4, TaggedPctTv: 0.5,
	}
	others := []RouteCandidate{
		{DistanceM: 11000, AscentM: 400, MergedForestPct: 0.25, MergedRiverProximity: 0.25, MergedProtectedArea: 0.5, MergedTrafficClass: 0.5, MergedNoiseScore: 0.5},
		{DistanceM: 9000, AscentM: 200, MergedForestPct: 0.5, MergedTrafficClass: 1, MergedNoiseScore: 1},
	}
	want := []VariantDescriptor{
		{Key: "high_ascent", Magnitude: 0.25, DisplayValue: "+100m"},
		{Key: "high_forest", Magnitude: 0.25, DisplayValue: "75%"},
		{Key: "high_water", Magnitude: 0.25, DisplayValue: "50%"},
		{Key: "high_protected", Magnitude: 0.5, DisplayValue: "100%"},
		{Key: "low_traffic_noise", Magnitude: 0.375, DisplayValue: "12%"},
		{Key: "mtb_technical", Magnitude: 3, DisplayValue: "bis S2"},
		{Key: "alpine_hiking", Magnitude: 4, DisplayValue: "bis T4"},
		{Key: "exposed", Magnitude: 2, DisplayValue: "bis K2"},
		{Key: "low_visibility", Magnitude: 4, DisplayValue: "bis schlecht sichtbar"},
		{Key: "target_distance", Magnitude: 0.01, DisplayValue: "10.1km"},
	}
	if got := computeDescriptorsFor(me, others, 10000, true, defaultOutdoorThresholds); !slices.Equal(got, want) {
		t.Errorf("descriptors = %+v\nwant %+v", got, want)
	}
	// Without coverage data, the descriptors that depend on it are left out.
	withoutCoverage := slices.Concat(want[:1], want[5:])
	if got := computeDescriptorsFor(me, others, 10000, false, defaultOutdoorThresholds); !slices.Equal(got, withoutCoverage) {
		t.Errorf("without coverage layer = %+v\nwant %+v", got, withoutCoverage)
	}
	me.HasCoverage = false
	if got := computeDescriptorsFor(me, others, 10000, true, defaultOutdoorThresholds); !slices.Equal(got, withoutCoverage) {
		t.Errorf("without coverage of the route = %+v\nwant %+v", got, withoutCoverage)
	}
}

func TestComputeDescriptors_Ascent(t *testing.T) {
	for name, tc := range map[string]struct {
		me     float64
		others []float64
		want   []VariantDescriptor
	}{
		"low":                                    {me: 200, others: []float64{400, 300}, want: []VariantDescriptor{{Key: "low_ascent", Magnitude: 100.0 / 300, DisplayValue: "-100m"}}},
		"low, almost flat others":                {me: 0, others: []float64{50}, want: []VariantDescriptor{{Key: "low_ascent", Magnitude: 0.5, DisplayValue: "-50m"}}},
		"high, almost flat others":               {me: 50, others: []float64{0}, want: []VariantDescriptor{{Key: "high_ascent", Magnitude: 0.5, DisplayValue: "+50m"}}},
		"low, difference too small in relation":  {me: 960, others: []float64{1000}},
		"high, difference too small in relation": {me: 1040, others: []float64{1000}},
		"between the others":                     {me: 300, others: []float64{100, 500}},
	} {
		t.Run(name, func(t *testing.T) {
			var others []RouteCandidate
			for _, ascent := range tc.others {
				others = append(others, RouteCandidate{AscentM: ascent})
			}
			got := computeDescriptorsFor(RouteCandidate{AscentM: tc.me}, others, 0, false, defaultOutdoorThresholds)
			if !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
				t.Errorf("descriptors = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A forest share above 1 counts as 1.
func TestComputeDescriptors_ForestShareIsLimited(t *testing.T) {
	me := RouteCandidate{HasCoverage: true, MergedForestPct: 70}
	got := computeDescriptorsFor(me, []RouteCandidate{{MergedForestPct: 0.5}}, 0, true, defaultOutdoorThresholds)
	if want := []VariantDescriptor{{Key: "high_forest", Magnitude: 0.5, DisplayValue: "100%"}}; !slices.Equal(got, want) {
		t.Errorf("descriptors = %+v, want %+v", got, want)
	}
	if got := computeDescriptorsFor(me, []RouteCandidate{{MergedForestPct: 70}}, 0, true, defaultOutdoorThresholds); got != nil {
		t.Errorf("same share as another route: %+v, want none", got)
	}
}

// The metric counts descriptors that are only missing because too little of
// the route is tagged.
func TestComputeDescriptors_CoverageGateMetric(t *testing.T) {
	others := []RouteCandidate{{}}
	for name, tc := range map[string]struct {
		me    RouteCandidate
		gated []string
		want  []string
	}{
		"nothing to report": {me: RouteCandidate{MaxMtbScale: 2, MaxSacScale: 3, MaxTrailVisibility: 3, IntermediatePctTv: 0.125}},
		"too few tags": {
			me:    RouteCandidate{MaxMtbScale: 3, MaxSacScale: 4, HasViaFerrataHighway: true, MaxTrailVisibility: 4, TaggedPctMtb: 0.125, TaggedPctSac: 0.125, TaggedPctTv: 0.125},
			gated: []string{"mtb_technical", "alpine_hiking", "exposed", "low_visibility"},
		},
		"too few tags for the share": {me: RouteCandidate{IntermediatePctTv: 0.25}, gated: []string{"low_visibility"}},
		"enough tags": {
			me:   RouteCandidate{MaxMtbScale: 3, MaxSacScale: 4, HasViaFerrataHighway: true, MaxTrailVisibility: 4, TaggedPctMtb: 0.25, TaggedPctSac: 0.25, TaggedPctVia: 0.25, TaggedPctTv: 0.25},
			want: []string{"mtb_technical", "alpine_hiking", "exposed", "low_visibility"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			keys := []string{"mtb_technical", "alpine_hiking", "exposed", "low_visibility"}
			before := map[string]float64{}
			for _, key := range keys {
				before[key] = counterValue(t, routingMetricDescriptorCoverageGated.WithLabelValues(key))
			}
			got := descriptorKeys(computeDescriptorsFor(tc.me, others, 0, false, defaultOutdoorThresholds))
			if !slices.Equal(got, tc.want) {
				t.Errorf("descriptors = %v, want %v", got, tc.want)
			}
			var gated []string
			for _, key := range keys {
				if counterValue(t, routingMetricDescriptorCoverageGated.WithLabelValues(key)) != before[key] {
					gated = append(gated, key)
				}
			}
			if !slices.Equal(gated, tc.gated) {
				t.Errorf("counted as gated = %v, want %v", gated, tc.gated)
			}
		})
	}
}

// The share of moderately visible ways counts if no way is badly visible.
func TestComputeDescriptors_LowVisibilityShare(t *testing.T) {
	me := RouteCandidate{MaxTrailVisibility: 3, IntermediatePctTv: 0.5, TaggedPctTv: 1}
	got := computeDescriptorsFor(me, []RouteCandidate{{IntermediatePctTv: 0.25}, {IntermediatePctTv: 0.125}}, 0, false, defaultOutdoorThresholds)
	if want := []VariantDescriptor{{Key: "low_visibility", Magnitude: 3, DisplayValue: "50% mäßig sichtbar"}}; !slices.Equal(got, want) {
		t.Errorf("descriptors = %+v, want %+v", got, want)
	}
}
