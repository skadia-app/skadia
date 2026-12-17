package lifts

import (
	"fmt"
	"math"
	"os"
)

// debugTrace dumps every break/branch decision when LIFT_DEBUG_TRACE is set.
var debugTrace = os.Getenv("LIFT_DEBUG_TRACE") != ""

func dprintf(format string, args ...any) {
	if debugTrace {
		fmt.Fprintf(os.Stderr, format, args...)
	}
}

// DetectHeuristic is the Method-B fallback that flags lift-like ride windows
// in the activity stream without consulting OSM data. It uses three confidence
// classes:
//
//   - "high"   — speed-stable + gradient-strict unidirectional ride
//   - "medium" — no usable speed but altitude-rate strong unidirectional ride
//   - "bidir"  — speed-stable, low-sinuosity ride whose net altitude change is
//     small but cumulative |delta_alt| is large (bidirectional aerial tramway-class)
//
// The detector mirrors services/ml/enrichment/lifts.py with edge-case fixes
// for: GPS-delta-speed fallback when the speed sensor reports zero on a
// moving lift; smart-recording gaps; bidirectional rides; intra-lift stops
// with altitude-direction-reversal check on resume; mid-recording starts.
type rideWithIdx struct {
	ride             LiftRide
	startIdx, endIdx int
}

type RideWithIndices struct {
	Ride           LiftRide
	StartSampleIdx int
	EndSampleIdx   int
}

func DetectHeuristic(rows []StreamPoint, cfg DetectorConfig) []LiftRide {
	indexed := DetectHeuristicWithIndices(rows, cfg)
	if indexed == nil {
		return nil
	}
	out := make([]LiftRide, len(indexed))
	for k, r := range indexed {
		out[k] = r.Ride
	}
	return out
}

func DetectHeuristicWithIndices(rows []StreamPoint, cfg DetectorConfig) []RideWithIndices {
	if len(rows) < cfg.MinSamples {
		return nil
	}
	var raw []rideWithIdx
	i := 0
	prevFinalEnd := -1 // index after which a backward extension may walk; stays -1 until first ride
	for i < len(rows) {
		start, end, ok := buildInitialWindow(rows, i, cfg)
		if !ok {
			i++
			continue
		}
		ws := computeStats(rows, start, end, cfg)
		kind := classify(ws, cfg)
		if kind == "" {
			i++
			continue
		}
		finalEnd := extendCandidate(rows, start, end, kind, ws, cfg)
		preTrimStart := start
		start, finalEnd, final, ok := validateForwardCandidate(rows, start, finalEnd, kind, cfg)
		if !ok {
			i++
			continue
		}
		if cfg.BoundarySpeedDropEnabled && !boundarySpeedDropOK(rows, start, finalEnd, cfg) {
			i++
			continue
		}
		boundaryStart := start
		start, final = extendValidatedCandidateBackward(rows, preTrimStart, start, finalEnd, prevFinalEnd, kind, final, cfg)
		if !roadClimbBoundaryOK(rows, start, boundaryStart, finalEnd, kind, cfg) {
			i++
			continue
		}
		// Post-extension lift-mass floor: every real lift in the corpus
		// covers ≥66 m of vertical (slow-cable bikepark case T-bar A asc 66 m / 309 s
		// is the calibrated minimum). After backward-extension has had a
		// chance to capture the cable lift-off, anything still below 60 m
		// is a hike segment that incidentally cleared the speed/sin gates
		// (high-end cycling computer hike at asc 47 m, GPS-corrupt sample case stationary
		// jitter at asc 42 m). The 6 m headroom over the Wb T-bar floor
		// shields against ±5 m barometer noise on a real ride end.
		// validateRide's initial 40 m floor stays loose so multi-section
		// gondolas (multi-section case multi-C: forward window asc 56 m → after
		// backward-ext asc 224 m) survive the first gate.
		//
		// Bidir exception: a saddle-shaped cable (SyntheticCableTraverse return-trip
		// seg3: 32 m peak rise + 33 m descent = 65 m total) splits its
		// vertical mass roughly in half. Using max(altPos, altNeg) here
		// rejects these (33 < 60) even though the *combined* lift-mass is
		// well above the unidirectional floor. The bidir branch already
		// gated upstream on sin ≤ 1.05 and speedCV ≤ 0.04 — anything
		// reaching this point is cable-class. Use altPos+altNeg as the
		// post-floor for bidir.
		finalAbsAlt := math.Max(final.altPosDelta, final.altNegDelta)
		floorMetric := finalAbsAlt
		if kind == "bidir" {
			floorMetric = final.altPosDelta + final.altNegDelta
		}
		if floorMetric < 60 {
			dprintf("REJECT-POST absAlt=%.1f sum=%.1f kind=%s mean=%.2f rate=%.2f sin=%.3f dur=%.0f\n",
				finalAbsAlt, final.altPosDelta+final.altNegDelta, kind,
				final.meanSpeed, final.altRateMs, final.sinuosity, final.durationS)
			i = finalEnd + 1
			continue
		}
		raw = append(raw, rideWithIdx{
			ride: LiftRide{
				StartedAt:  rows[start].Time,
				EndedAt:    rows[finalEnd].Time,
				DurationS:  int(rows[finalEnd].Time.Sub(rows[start].Time).Seconds()),
				AscentM:    final.altPosDelta,
				DescentM:   final.altNegDelta,
				DistanceM:  final.cumDist,
				Confidence: kind,
			},
			startIdx: start,
			endIdx:   finalEnd,
		})
		prevFinalEnd = finalEnd
		i = finalEnd + 1
	}
	// Saddle-cable recovery pass: rescues short fast-flat saddle cables
	// (the calibrated saddle-cable corpus case — top-station → mid-
	// station, 163 s, mass 43 m, speedCV ≈ 0.17) that the main forward
	// walk misses because the cable's alt profile dips through a saddle
	// and total alt-mass falls below the 60 m floorMetric. Recovery
	// scans uncovered stream windows for cable-class signatures and
	// gates admission with a dual-position anchor against `raw`'s
	// endpoints. Cycling activities have no detected lifts → no anchors
	// → recovery returns `raw` unchanged. Recovered rides are tagged
	// "bidir" so the downstream mid-station splitter can still split
	// them at mid-stations if applicable.
	raw = recoverSaddleCables(raw, rows, cfg)
	// Mid-lift-split merge pass: a pylon stop, mid-station glitch, or a
	// brief recording pause splits one physical lift ride into two adjacent
	// candidates. Conservative criteria (per "FP > gap-bridging"):
	//   - gap ≤ 20 s wall-clock between r1.End and r2.Start
	//   - geographic distance r1.End ↔ r2.Start ≤ 25 m (one cabin length)
	//   - same direction (both ascend or both descend)
	//   - neither candidate is bidir (bidir crosses both directions; chaining
	//     two ascends is never the right merge)
	//   - merged window still validateRide()s under the original kind
	merged := mergeMidLiftSplits(raw, rows, cfg)
	// Multi-station-cable split: a bidir candidate that traversed two
	// physical cable segments (SyntheticCableTraverse seg2+seg3 forward) shows a
	// sustained mid-station alt-plateau in the middle of its window.
	// Splitting it there into two sub-rides recovers the missing seg3
	// match in the per-lift count.
	merged = splitAtMidStations(merged, rows, cfg)
	// Pure-descent reclassification: bidir rides whose full-ride stats
	// describe a descending gondola (very low ascent, monotonic drop,
	// straight chord, low CV) get promoted to "high" for per-direction
	// confidence accuracy. Operates post-merge / post-split so the gate
	// sees the final ride boundaries.
	merged = reclassifyPureDescentRides(merged, rows, cfg)
	out := make([]RideWithIndices, len(merged))
	for k, r := range merged {
		out[k] = RideWithIndices{
			Ride:           r.ride,
			StartSampleIdx: r.startIdx,
			EndSampleIdx:   r.endIdx,
		}
	}
	return out
}
