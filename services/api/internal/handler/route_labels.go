package handler

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// outdoorThresholds bundles fire-trigger + coverage parameters for F26 descriptors.
// Defaults at defaultOutdoorThresholds. profileOutdoorThresholds reserved for future eMTB.
type outdoorThresholds struct {
	MtbTechnicalMin  uint8
	AlpineHikingMin  uint8
	LowVisMaxTrigger uint8
	LowVisIntPct     float32
	LowVisIntDelta   float32
	CoverageGatePct  float32
}

var defaultOutdoorThresholds = outdoorThresholds{
	MtbTechnicalMin:  3, // S2+ encoded
	AlpineHikingMin:  4, // T4+ encoded
	LowVisMaxTrigger: 4, // bad+
	LowVisIntPct:     0.20,
	LowVisIntDelta:   0.10,
	CoverageGatePct:  0.20,
}

var profileOutdoorThresholds = map[string]outdoorThresholds{
	// empty — reserved for future eMTB etc.
}

func thresholdsFor(profile string) outdoorThresholds {
	if t, ok := profileOutdoorThresholds[profile]; ok {
		return t
	}
	return defaultOutdoorThresholds
}

// Threshold seeds for variant descriptors.
// These were validated via POC (Phase 0) and may be re-tuned once
// real coverage data from the next tile rebuild is available.
const (
	// Ascent descriptors
	ascentDeltaThresholdM = 30.0  // min absolute ascent delta (meters) to trigger high/low_ascent
	ascentHighRatioGate   = 1.2   // me.AscentM / max(others.AscentM) must be ≥ this for high_ascent
	ascentLowRatioGate    = 0.8   // me.AscentM / min(others.AscentM) must be ≤ this for low_ascent
	ascentMagnitudeFloorM = 100.0 // divisor floor for ascent magnitude ratio (avoids /0)

	// Coverage descriptors (all absolute pp deltas)
	forestPpDelta     = 0.10
	waterPpDelta      = 0.15
	protectedPpDelta  = 0.33
	trafficNoiseDelta = 0.15

	// exposedCoverageFloor is the minimum TaggedPctVia required to emit an
	// "exposed" descriptor or count a route as outdoor for metric purposes.
	// Kept at package level so route_suggestion.go can reference it without
	// duplicating the magic number.
	exposedCoverageFloor float32 = 0.01

	// Target-distance descriptor
	targetDistanceWithinFraction = 0.05 // |me - target| ≤ this × target
	targetDistanceBestRatio      = 2.0  // min_other_delta must be > this × me_delta
)

// assignLabels assigns a VariantID, VariantLabelKey and dynamic Descriptors to
// each selected candidate. Input selectedIdx refers to indices into pool.
//
// Output is sorted by DistanceM ascending for UX consistency.
// K=1 → "only" with no Descriptors.
// K=2 → "shortest" / "longest".
// K=3 → "shortest" / "medium" / "longest".
// K≥4 → "shortest", "medium" (or numbered "medium-2", "medium-3" …), "longest".
func assignLabels(
	pool []RouteCandidate,
	selectedIdx []int,
	targetDistanceM float64,
	coverageAvailable bool,
	profile string, // NEW
) []LabeledRoute {
	if len(selectedIdx) == 0 {
		return nil
	}

	// Copy and sort indices by DistanceM ascending.
	sorted := make([]int, len(selectedIdx))
	copy(sorted, selectedIdx)
	slices.SortFunc(sorted, func(a, b int) int {
		da := pool[a].DistanceM
		db := pool[b].DistanceM
		switch {
		case da < db:
			return -1
		case da > db:
			return 1
		default:
			return 0
		}
	})

	k := len(sorted)

	// K=1: single route, no comparative descriptors.
	if k == 1 {
		return []LabeledRoute{
			{
				Candidate:       pool[sorted[0]],
				VariantID:       "only",
				VariantLabelKey: "only",
				Descriptors:     nil,
			},
		}
	}

	// Build label keys for positions.
	labelKeys := make([]string, k)
	labelKeys[0] = "shortest"
	labelKeys[k-1] = "longest"
	mediumCount := k - 2
	for i := 1; i < k-1; i++ {
		pos := i // 1-based middle position
		if mediumCount == 1 {
			labelKeys[i] = "medium"
		} else {
			labelKeys[i] = fmt.Sprintf("medium-%d", pos+1)
		}
	}

	thresholds := thresholdsFor(profile)

	// Build candidate slices for descriptor comparison (all candidates in pool
	// that were selected, excluding the one being described).
	result := make([]LabeledRoute, k)
	for i, idx := range sorted {
		me := pool[idx]

		// Collect others (the remaining selected candidates, excluding me).
		others := make([]RouteCandidate, 0, k-1)
		for j, otherIdx := range sorted {
			if j != i {
				others = append(others, pool[otherIdx])
			}
		}

		result[i] = LabeledRoute{
			Candidate:       me,
			VariantID:       labelKeys[i],
			VariantLabelKey: labelKeys[i],
			Descriptors: computeDescriptorsFor(
				me, others, targetDistanceM, coverageAvailable, thresholds,
			),
		}
	}
	return result
}

// computeDescriptorsFor computes dynamic variant descriptors for a single
// candidate relative to a peer set (others). Returns nil when there is nothing
// distinctive to report.
//
// targetDistanceM is the user-requested target distance; it is used only for
// the target_distance descriptor.
//
// Coverage-based descriptors are gated on both coverageAvailable AND
// me.HasCoverage being true; this prevents phantom "greener" labels when the
// coverage layer has no data.
func computeDescriptorsFor(
	me RouteCandidate,
	others []RouteCandidate,
	targetDistanceM float64,
	coverageAvailable bool,
	thresholds outdoorThresholds,
) []VariantDescriptor {
	if len(others) == 0 {
		return nil
	}

	out := ascentDescriptors(me, others)
	// Coverage-gated descriptors: only when coverageAvailable AND me.HasCoverage.
	if coverageAvailable && me.HasCoverage {
		out = append(out, coverageDescriptors(me, others)...)
	}
	out = append(out, gradeDescriptors(me, others, thresholds)...)
	out = append(out, exposedDescriptor(me, others)...)
	out = append(out, lowVisibilityDescriptor(me, others, thresholds)...)
	return append(out, targetDistanceDescriptor(me, others, targetDistanceM)...)
}

// highest returns the largest value among the routes, of which there is at
// least one.
func highest[T cmp.Ordered](routes []RouteCandidate, value func(*RouteCandidate) T) T {
	best := value(&routes[0])
	for i := 1; i < len(routes); i++ {
		best = max(best, value(&routes[i]))
	}
	return best
}

// lowest returns the smallest value among the routes, of which there is at
// least one.
func lowest[T cmp.Ordered](routes []RouteCandidate, value func(*RouteCandidate) T) T {
	best := value(&routes[0])
	for i := 1; i < len(routes); i++ {
		best = min(best, value(&routes[i]))
	}
	return best
}

// ascentDescriptors reports a route that climbs clearly more or clearly less
// than all others.
func ascentDescriptors(me RouteCandidate, others []RouteCandidate) []VariantDescriptor {
	ascent := func(c *RouteCandidate) float64 { return c.AscentM }
	var out []VariantDescriptor

	maxOther := highest(others, ascent)
	if delta := me.AscentM - maxOther; delta >= ascentDeltaThresholdM && me.AscentM >= ascentHighRatioGate*maxOther {
		out = append(out, VariantDescriptor{
			Key:          "high_ascent",
			Magnitude:    delta / max(maxOther, ascentMagnitudeFloorM),
			DisplayValue: fmt.Sprintf("+%dm", int(delta)),
		})
	}

	minOther := lowest(others, ascent)
	if deficit := minOther - me.AscentM; deficit >= ascentDeltaThresholdM && me.AscentM <= ascentLowRatioGate*minOther {
		out = append(out, VariantDescriptor{
			Key:          "low_ascent",
			Magnitude:    deficit / max(minOther, ascentMagnitudeFloorM),
			DisplayValue: fmt.Sprintf("-%dm", int(deficit)),
		})
	}
	return out
}

// coverageDescriptors reports a route that has clearly more forest, water or
// protected area, or clearly less traffic and noise, than all others.
func coverageDescriptors(me RouteCandidate, others []RouteCandidate) []VariantDescriptor {
	var out []VariantDescriptor
	higher := func(key string, mine, minDelta float32, value func(*RouteCandidate) float32) {
		delta := mine - highest(others, value)
		if mine > 0 && delta >= minDelta {
			out = append(out, VariantDescriptor{
				Key:          key,
				Magnitude:    float64(delta),
				DisplayValue: fmt.Sprintf("%.0f%%", mine*100),
			})
		}
	}
	// The limit is a defensive clamp for scale-bug inheritance.
	higher("high_forest", min(me.MergedForestPct, 1), forestPpDelta,
		func(c *RouteCandidate) float32 { return c.MergedForestPct })
	higher("high_water", me.MergedRiverProximity, waterPpDelta,
		func(c *RouteCandidate) float32 { return c.MergedRiverProximity })
	higher("high_protected", me.MergedProtectedArea, protectedPpDelta,
		func(c *RouteCandidate) float32 { return c.MergedProtectedArea })

	trafficNoise := func(c *RouteCandidate) float32 { return (c.MergedTrafficClass + c.MergedNoiseScore) / 2.0 }
	mine := trafficNoise(&me)
	if deficit := lowest(others, trafficNoise) - mine; deficit >= trafficNoiseDelta {
		out = append(out, VariantDescriptor{
			Key:          "low_traffic_noise",
			Magnitude:    float64(deficit),
			DisplayValue: fmt.Sprintf("%.0f%%", mine*100),
		})
	}
	return out
}

// gradeDescriptors reports a route that is technically harder than all others,
// first by its mountain bike scale, then by its hiking scale.
func gradeDescriptors(me RouteCandidate, others []RouteCandidate, thresholds outdoorThresholds) []VariantDescriptor {
	var out []VariantDescriptor
	harder := func(key string, minGrade uint8, taggedPct float32, grade func(*RouteCandidate) uint8, name func(uint8) string) {
		mine := grade(&me)
		if mine < minGrade {
			return
		}
		if taggedPct < thresholds.CoverageGatePct {
			routingMetricDescriptorCoverageGated.WithLabelValues(key).Inc()
			return
		}
		if mine > highest(others, grade) {
			out = append(out, VariantDescriptor{
				Key:          key,
				Magnitude:    float64(mine),
				DisplayValue: "bis " + name(mine),
			})
		}
	}
	harder("mtb_technical", thresholds.MtbTechnicalMin, me.TaggedPctMtb,
		func(c *RouteCandidate) uint8 { return c.MaxMtbScale }, graph.MtbScaleShort)
	harder("alpine_hiking", thresholds.AlpineHikingMin, me.TaggedPctSac,
		func(c *RouteCandidate) uint8 { return c.MaxSacScale }, graph.SacScaleShort)
	return out
}

// hasViaFerrata reports whether a part of the route is a via ferrata, with or
// without a known scale.
func (c *RouteCandidate) hasViaFerrata() bool {
	return c.HasViaFerrataHighway || c.MaxViaFerrataScale > 0
}

// exposedDescriptor reports the only route with a via ferrata. It has a 1%
// coverage floor (exposedCoverageFloor).
func exposedDescriptor(me RouteCandidate, others []RouteCandidate) []VariantDescriptor {
	if !me.hasViaFerrata() {
		return nil
	}
	if me.TaggedPctVia < exposedCoverageFloor {
		routingMetricDescriptorCoverageGated.WithLabelValues("exposed").Inc()
		return nil
	}
	if slices.ContainsFunc(others, func(o RouteCandidate) bool { return o.hasViaFerrata() }) {
		return nil
	}
	display := "Klettersteig-Abschnitt"
	if me.MaxViaFerrataScale > 0 {
		display = "bis " + graph.ViaFerrataScaleShort(me.MaxViaFerrataScale)
	}
	return []VariantDescriptor{{
		Key:          "exposed",
		Magnitude:    float64(me.MaxViaFerrataScale),
		DisplayValue: display,
	}}
}

// lowVisibilityDescriptor reports a route with a badly visible way, or with
// clearly more moderately visible ways than all others.
func lowVisibilityDescriptor(me RouteCandidate, others []RouteCandidate, thresholds outdoorThresholds) []VariantDescriptor {
	badlyVisible := me.MaxTrailVisibility >= thresholds.LowVisMaxTrigger
	if !badlyVisible && me.IntermediatePctTv < thresholds.LowVisIntPct {
		return nil
	}
	if me.TaggedPctTv < thresholds.CoverageGatePct {
		routingMetricDescriptorCoverageGated.WithLabelValues("low_visibility").Inc()
		return nil
	}
	if !badlyVisible {
		maxOther := highest(others, func(c *RouteCandidate) float32 { return c.IntermediatePctTv })
		if me.IntermediatePctTv-maxOther < thresholds.LowVisIntDelta {
			return nil
		}
	}
	display := fmt.Sprintf("%.0f%% mäßig sichtbar", me.IntermediatePctTv*100)
	if me.MaxTrailVisibility >= 4 {
		display = "bis " + tvDisplayName(me.MaxTrailVisibility)
	}
	return []VariantDescriptor{{
		Key:          "low_visibility",
		Magnitude:    float64(me.MaxTrailVisibility),
		DisplayValue: display,
	}}
}

// targetDistanceDescriptor reports a route that is close to the requested
// distance and clearly closer than all others. It is only meaningful when
// comparing to at least two other routes.
func targetDistanceDescriptor(me RouteCandidate, others []RouteCandidate, targetDistanceM float64) []VariantDescriptor {
	if targetDistanceM <= 0 || len(others) < 2 {
		return nil
	}
	fromTarget := func(c *RouteCandidate) float64 { return absDeltaFloat64(c.DistanceM, targetDistanceM) }
	mine := fromTarget(&me)
	if mine > targetDistanceWithinFraction*targetDistanceM || lowest(others, fromTarget) <= targetDistanceBestRatio*mine {
		return nil
	}
	return []VariantDescriptor{{
		Key:          "target_distance",
		Magnitude:    mine / targetDistanceM,
		DisplayValue: fmt.Sprintf("%.1fkm", me.DistanceM/1000.0),
	}}
}

// absDeltaFloat64 returns |a - b|.
func absDeltaFloat64(a, b float64) float64 {
	d := a - b
	if d < 0 {
		return -d
	}
	return d
}

// --- F26 German labels for trail_visibility display (user-facing) ---

var tvDisplayNames = [7]string{
	"",
	"sehr gut sichtbar",
	"gut sichtbar",
	"mäßig sichtbar",
	"schlecht sichtbar",
	"kaum sichtbar",
	"nicht sichtbar",
}

func tvDisplayName(v uint8) string {
	if int(v) >= len(tvDisplayNames) {
		return ""
	}
	return tvDisplayNames[v]
}
