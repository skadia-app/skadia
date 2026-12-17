package lifts

import (
	"fmt"
	"math"
	"os"
	"time"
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
		// Leading-low-gradient trim: when the initial classify window happens
		// to align by chance over a boarding-plateau (gate-shuffle into the
		// gondola, T-bar wait-line foot approach), the ride latches onto
		// 30–120 s of foot-pace movement before the actual cable lift-off.
		// Mirror of the trailing-trim chain — see trimLeadingLowGradient.
		// boarding-plateau case.gpx ride[1]: 83 m → 13 m start drift.
		preTrimStart := start
		trailAnchor := findTrailApproachStopAnchor(rows, start, finalEnd, kind, cfg)
		start = trimLeadingLowGradient(rows, start, finalEnd, kind)
		final := computeStats(rows, start, finalEnd, cfg)
		applyTrailAnchor := func() bool {
			if trailAnchor <= start {
				return true
			}
			anchorFinal := computeStats(rows, trailAnchor, finalEnd, cfg)
			if !validateRide(anchorFinal, kind, cfg) {
				return false
			}
			dprintf("TRAIL-ANCHOR start %d->%d t=%s\n", start, trailAnchor, rows[trailAnchor].Time.Format("15:04:05"))
			start = trailAnchor
			final = anchorFinal
			return true
		}
		if !validateRide(final, kind, cfg) {
			// Sinuosity-fail tail-peel retry. ONLY runs when the full-window
			// failure is sinuosity above MaxSinuosity by a small margin —
			// the "stitched-pair" signature where extendCandidate captured
			// two adjacent lift segments connected by a top↔base walk
			// (alpine bikepark L02-Berg → L01-Tal at a shared mid-station: 88 m walk on
			// alt-flat 1745–1750, the merged path turns ~120° at the
			// transit and pushes sin from L02-only 1.00 to merged 1.083).
			//
			// Restricting to sin failure (and a tight upper band 1.30) keeps
			// the retry from accepting a shorter version of an intrinsically
			// invalid ride: alt-mass / hike-band / monotonicity / CV
			// failures are not stitched-window artifacts and peeling would
			// fabricate spurious shorter rides.
			peeled := false
			sinStitched := final.sinuosity > cfg.MaxSinuosity && final.sinuosity <= 1.30
			if sinStitched && (kind == "high" || kind == "medium") {
				// peelStepS / peelMaxS: walk back 30 s at a time up to 900 s (15 min). 30 s matches
				// the segment granularity of the stitched-pair case (L02→L01 walk ≈ 30–120 s);
				// 900 s is the longest observed single-lift ride in the corpus.
				const peelStepS = 30.0
				const peelMaxS = 900.0
				for stepS := peelStepS; stepS <= peelMaxS; stepS += peelStepS {
					cutoffT := rows[finalEnd].Time.Add(-time.Duration(stepS) * time.Second)
					if !cutoffT.After(rows[start].Time.Add(60 * time.Second)) {
						break
					}
					retryEnd := -1
					for k := finalEnd - 1; k > start; k-- {
						if !rows[k].Time.After(cutoffT) {
							retryEnd = k
							break
						}
					}
					if retryEnd < 0 || retryEnd-start < cfg.MinSamples {
						break
					}
					retryStats := computeStats(rows, start, retryEnd, cfg)
					if validateRide(retryStats, kind, cfg) {
						dprintf("PEEL-OK step=%.0fs new finalEnd=%d t=%s sin=%.3f cv=%.3f rate=%.2f\n",
							stepS, retryEnd, rows[retryEnd].Time.Format("15:04:05"),
							retryStats.sinuosity, retryStats.speedCV, retryStats.altRateMs)
						finalEnd = retryEnd
						final = retryStats
						peeled = true
						break
					}
				}
			}
			if !peeled {
				if trailAnchor <= start || !applyTrailAnchor() {
					i++
					continue
				}
			}
		}
		if !applyTrailAnchor() {
			i++
			continue
		}
		if cfg.BoundarySpeedDropEnabled && !boundarySpeedDropOK(rows, start, finalEnd, cfg) {
			i++
			continue
		}
		// Backward-extension: buildInitialWindow only finds a stable lift
		// window once the ride is mid-flight (boarding-phase speed-CV spikes
		// or sinuosity folds at the lower station push classify out of band
		// for the first 30–120 s). Walk start backward sample-by-sample with
		// the same stop set extendCandidate uses going forward, then keep the
		// extension iff computeStats+validateRide still pass — that guards
		// against pulling in pre-boarding bike-track samples.
		//
		// Lower-bound clamp: when trimLeadingLowGradient moved start
		// forward, the trimmed region falls into one of two shapes —
		//
		//   (a) boarding-shuffle: the rider walks at 0.5–1.3 m/s through
		//       the lift queue, alt-flat. Walk-back through this region
		//       silently re-absorbs the queue and spoils the boundary
		//       (boarding-plateau case ride[1] would drift 13 m → 83 m
		//       without a guard).
		//   (b) slow-cable Anfang: the cable runs at 1.8–2.5 m/s with
		//       low altitude rate (cabin still close to the lower
		//       station). Walk-back across this region is *desirable*
		//       because the actual ride boundary — the boarding-plateau
		//       end — sits before preTrimStart and is unreachable
		//       otherwise (SyntheticCableTraverse Lift E Auffahrt 2: slow-anfang
		//       trims 80 s of cable advance, boarding plateau 12:21:55–
		//       12:22:35 sits ~80 s before preTrimStart).
		//
		// Mean haversine speed across [preTrimStart, start) cleanly
		// separates the two — shuffle stays well under 1.5 m/s, slow-
		// cable stays at 2.0 m/s+. Clamp lowerBound to start only when
		// the trimmed region was shuffle (mean speed < 1.5 m/s).
		lowerBound := max(prevFinalEnd+1, 0)
		if start > preTrimStart && lowerBound < start {
			const trimCableMeanMs = 1.5
			if trimRegionMeanSpeed(rows, preTrimStart, start) < trimCableMeanMs {
				lowerBound = start
			}
		}
		boundaryStart := start
		if newStart := extendCandidateBackward(rows, start, finalEnd, kind, final, cfg, lowerBound); newStart < start {
			extFinal := computeStats(rows, newStart, finalEnd, cfg)
			// Relaxed CV cap for backward-extension: the boarding phase (queue
			// shuffle 0.1–1.5 m/s ramping into lift band 3–8 m/s over the
			// first 60–180 s) legitimately raises window CV from <0.04 to
			// 0.05–0.08, even after SpeedCVTrimSeconds removes the leading
			// 30 s. Sinuosity (≤MaxSinuosity 1.08) and mean speed (in lift
			// band) remain the hard discriminators against bike-trail
			// false positives — those have sinuosity ≥1.20.
			//
			// Three-tier cap on backward-extension:
			//   sin ≤ 1.02 AND altRate ≥ 0.50 m/s — cable-perfect geometry
			//     plus fast-lift class. Tolerate CV up to 0.40. Multi-section
			//     gondolas with sector-boundary speed changes (multi-section case
			//     Multi-C pass1: 48 s @ 4.85 m/s, 100 s @ 1.97 m/s, 17 s
			//     @ 4.12 m/s — sin 1.000, altRate 0.77, CV 0.37) sit here.
			//     Bike trails cannot reproduce sin ≤ 1.02 over 200+ samples
			//     while also climbing > 0.50 m/s.
			//   sin ≤ 1.05 — aerial tramway ride[02] (sin 1.009,
			//     CV 0.119) and ride[04] (sin 1.018, CV 0.118): aerial
			//     tramways / gondolas where the cabin briefly accelerates
			//     from boarding speed to lift speed. CV up to 0.15.
			//   else — generic relaxation. CV up to 0.10.
			relaxed := cfg
			switch {
			case extFinal.sinuosity <= 1.02 && math.Abs(extFinal.altRateMs) >= 0.50:
				relaxed.MaxSpeedCV = 0.40
			case extFinal.sinuosity <= 1.05:
				relaxed.MaxSpeedCV = 0.15
			default:
				relaxed.MaxSpeedCV = 0.10
			}
			ok := validateRide(extFinal, kind, relaxed)
			dprintf("BACK-EXT old=%d new=%d t=%s..%s dur=%.0f mean=%.2f cv=%.3f sin=%.3f rate=%.2f -> validate=%v\n",
				start, newStart,
				rows[newStart].Time.Format("15:04:05"), rows[finalEnd].Time.Format("15:04:05"),
				extFinal.durationS, extFinal.meanSpeed, extFinal.speedCV, extFinal.sinuosity, extFinal.altRateMs, ok)
			if ok {
				start = newStart
				final = extFinal
			}
		}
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
