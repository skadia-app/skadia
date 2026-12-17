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

func validateRide(ws stats, kind string, cfg DetectorConfig) bool {
	if ws.sinuosity > cfg.MaxSinuosity {
		return false
	}
	switch kind {
	case "high":
		if ws.durationS < float64(cfg.MinDurationS) {
			return false
		}
		if !ws.speedsOK || ws.meanSpeed < cfg.MinSpeedMs || ws.meanSpeed > cfg.MaxSpeedMs {
			return false
		}
		if ws.speedCV >= cfg.MaxSpeedCV {
			return false
		}
		// Minimum total ascent: real lifts cover at least 40 m of vertical
		// in the candidate's forward-extended window. The floor stays loose
		// at this stage because extendCandidateBackward routinely walks
		// start back through the cable lift-off and doubles asc — requiring
		// full-ride asc here would discard candidates whose forward window
		// only saw the upper 60 s of the cable run (multi-section case 1 multi-C
		// first @ 09:00–09:04: forward window asc 56 m, backward extension
		// reveals true asc 224 m). The post-extension asc floor in
		// DetectHeuristic enforces the lift-vs-hike discriminator.
		absAlt := math.Max(ws.altPosDelta, ws.altNegDelta)
		if absAlt < 40 {
			return false
		}
		absRate := math.Abs(ws.altRateMs)
		if absRate < 0.05 {
			return false
		}
		// Vertical-rate sanity: steep aerial tramways reach ~3.8 m/s
		// vertical (calibrated aerial tramway 2: 906 m in
		// 240 s = 3.78 m/s). Cap at 5 m/s to keep instantaneous GPS /
		// altimeter spikes (typically 7+ m/s when smeared over a
		// 30-60 s window) from validating.
		if absRate > 5.0 {
			return false
		}
		gradient := absRate / math.Max(ws.meanSpeed, 0.001)
		if gradient <= cfg.MinGradient {
			return false
		}
		// Implausible-gradient cap. Real cable angles in the corpus top
		// out at 0.50 (calibrated aerial tramway II: 925 m alt over 270 s with
		// haversine-mean ~6.86 m/s → gradient 0.50). Above 0.65 the
		// candidate is GPS-spike-induced altitude noise on a near-
		// stationary track: GPS-corrupt sample case (GPS-corrupt) ride[3] shows a
		// 60 m alt jump on a 70 m straight-line window → gradient 0.81;
		// ride[0] has cumDist≈0 with a 85 m alt-spike → gradient ~1400.
		// Real gradient 0.50 + 30 % headroom = 0.65 keeps mountain station case safe.
		if gradient > 0.65 {
			return false
		}
		// Hike-band gate: walking/jogging speeds (1.0–2.4 m/s) with low
		// vertical rate (<0.40 m/s) match a slow-cable signature on chunk
		// mean and CV but fail the actual climb work a cable does. The
		// (mean, altRate) plane has a clear gap between real lifts and
		// hikes:
		//   slow-cable bikepark case T-bar (slowest real): mean 0.74–0.88 m/s, altRate
		//     0.20–0.25 m/s → mean below 1.0 floor, gate spares.
		//   T-bar drag-lift case T-bar:     mean 1.91–2.17 m/s, altRate
		//     0.48–0.59 m/s → altRate above 0.40 floor, gate spares.
		//   slow-cable bikepark case slow chairlift class: mean 2.47–2.82 m/s, altRate
		//     0.32–0.39 m/s → mean above 2.4 ceiling, gate spares.
		//   Hike FPs (high-end cycling computer ride[0] @ alt 1380 m): mean 1.97 m/s,
		//     altRate 0.22 m/s → both inside the gate, rejected.
		//   Stationary GPS-jitter (GPS-corrupt sample case ride[4]): mean 1.07 m/s,
		//     altRate 0.22 m/s → both inside, rejected.
		// The 1.0–2.4 m/s band is the zone where humans walk uphill but
		// cables do not cruise (T-bars sit below it, chairlifts above).
		//
		// Cable-lock-step bypass: a real cable run holds sin ≤ 1.02 AND
		// chunked CV ≤ 0.05 over its full duration even on slow chair-
		// lift class. Hikes/walks with similar (mean, altRate) sit at
		// sin ≥ 1.05 OR CV ≥ 0.10 — the calibrated FPs in the Hike-Band
		// gate's comment block (high-end cycling computer hike ride[0]: sin 1.06,
		// CV 0.18; GPS-corrupt sample case GPS-jitter ride[4]: sin 1.05, CV 0.21)
		// both clear it. The legacy old chairlift sits inside the
		// Hike-Band by mean+altRate (mean 2.35 m/s, altRate 0.32 m/s)
		// but presents textbook cable-lock-step geometry (sin 1.009,
		// CV 0.013) — admit it explicitly.
		if ws.meanSpeed >= 1.0 && ws.meanSpeed < 2.4 && math.Abs(ws.altRateMs) < 0.40 {
			cableLockStep := ws.sinuosity <= 1.02 && ws.speedCV <= 0.05
			if !cableLockStep {
				return false
			}
		}
		// Slow-band tightening: catch push/walking phases between proper
		// lifts. They share the slow-speed signature (1–2 m/s) with a real
		// lift but run on a flat hang (~5–7°, gradient < 0.15). FL-1
		// ride[03] (242 s/40 m, gradient 0.136) and bikepark transfer case-2 ride[01]
		// (368 s/52 m, gradient 0.116) are exactly this shape. The check
		// does not endanger genuine slow surface lifts: the calibrated class
		// runs at the same 1.9–2.1 m/s but on a 15–18° hang
		// (gradient ≈ 0.30), well above the 0.15 floor.
		if ws.meanSpeed < 2.0 && gradient < 0.15 {
			return false
		}
		// Monotonicity check: real ascending lifts (T-bar, chairlift,
		// gondola, aerial tramway) have a minor descent component from
		// GPS jitter only — typically 0–5 % of ascent, never above ~6 %
		// across the validated corpus (cycling head-unit ride[5] L05 sits at 5.3 %,
		// the highest). A larger descent signals a hike/push/walk segment
		// that happened to clear the speed/sin gates. multi-section case 1 ride[6]
		// (asc 119 m, desc 21 m = 18 %, mean spd 1.1 m/s, sin 1.05) is the
		// calibrated FP. Threshold 10 % + 5 m absolute keeps a margin to
		// the L05-class real lifts. Bidir kind has its own paired
		// validation; descent is required there, not rejected.
		if ws.altNegDelta > 5.0 && ws.altNegDelta > 0.10*ws.altPosDelta {
			return false
		}
		return true
	case "bidir":
		if ws.durationS < float64(cfg.BidirMinDurationS) {
			return false
		}
		// True bidirectional cable cars (aerial tramway-class) drop AND
		// rise within one ride. Pure ascents (asc>0, desc≈0) go through
		// the "high" branch when altRate ≥ 0.05, so reject them here.
		//
		// Exception: pure-descent gondola-class (top-station →
		// mid-station, alt drops sharply with no rise within the ride;
		// e.g. SyntheticCableTraverse return-trip seg1, ≈ −515 m over 310 s). Admit
		// when altPosDelta < 10 m AND altNegDelta ≥ 200 m (lift-class
		// drop unambiguous). The downstream gates (speedCV ≤
		// MaxSpeedCV AND sinuosity ≤ BidirSinuosityMax AND meanSpeed ≥
		// 4 m/s) reject ski descents, which always carry CV ≥ 0.10 or
		// sinuosity > 1.05.
		const pureDescentMinDropM = 200.0
		isPureDescent := ws.altPosDelta < 10.0 && ws.altNegDelta >= pureDescentMinDropM
		minDir := math.Min(ws.altPosDelta, ws.altNegDelta)
		if minDir < 10.0 && !isPureDescent {
			return false
		}
		if ws.altPosDelta+ws.altNegDelta < cfg.BidirAltAbsM {
			return false
		}
		// Cumulative-vertical-rate cap: real aerial tramways run < 1.5 m/s
		// vertical accumulated. A bidir candidate with > 3 m/s
		// (altPos+altNeg)/dur is barometer-noise (multi-section case 1 14:07:21:
		// 354m up + 336m down in 145 s = 4.76 m/s — physically impossible
		// on a real lift). Mirrors the high-kind sanity cap on absRate.
		if (ws.altPosDelta+ws.altNegDelta)/math.Max(ws.durationS, 1) > 3.0 {
			return false
		}
		if ws.sinuosity > cfg.BidirSinuosityMax {
			return false
		}
		if !ws.speedsOK || ws.meanSpeed < cfg.MinSpeedMs || ws.meanSpeed > cfg.MaxSpeedMs {
			return false
		}
		// aerial tramway-class minimum mean speed: real bidirectional cable
		// cars (bidirectional aerial tramway-class) run at 6–10 m/s. A bidir candidate with
		// mean < 4 m/s is not an aerial tramway — it is most likely a slow
		// MTB segment crossing a saddle (multi-section case 1 13:50:49: mean
		// 1.05 m/s, 268 m absolute alt change in 170 s, sin 1.05 — the
		// shape of a bidir lift but at walking pace, physically only
		// possible as an ascent-rich trail not a cable car).
		if ws.meanSpeed < 4.0 {
			return false
		}
		if ws.speedCV >= cfg.MaxSpeedCV {
			return false
		}
		return true
	case "medium":
		if ws.durationS < float64(cfg.NoSpeedMinDurationS) {
			return false
		}
		if math.Abs(ws.altRateMs) <= cfg.NoSpeedMinAltRateMs {
			return false
		}
		return true
	}
	return false
}

func boundarySpeedDropOK(rows []StreamPoint, start, end int, cfg DetectorConfig) bool {
	dropFound := meanSpeedAround(rows, start, -cfg.BoundarySpeedDropWindowS, cfg) < cfg.BoundarySpeedDropMs

	if !dropFound && meanSpeedAround(rows, end, +cfg.BoundarySpeedDropWindowS, cfg) < cfg.BoundarySpeedDropMs {
		dropFound = true
	}
	return dropFound
}

// meanSpeedAround returns the mean effective speed in a window of N seconds
// before (windowS<0) or after (windowS>0) anchor index. Returns +Inf if no
// usable samples — interpreted as "no drop observed" by the caller.
func meanSpeedAround(rows []StreamPoint, anchor, windowS int, cfg DetectorConfig) float64 {
	if anchor < 0 || anchor >= len(rows) {
		return math.Inf(1)
	}
	t0 := rows[anchor].Time
	var sum float64
	var n int
	if windowS < 0 {
		for k := anchor - 1; k >= 0; k-- {
			if t0.Sub(rows[k].Time).Seconds() > float64(-windowS) {
				break
			}
			if v, ok := effectiveSpeedCfg(rows, k, cfg); ok {
				sum += v
				n++
			}
		}
	} else {
		for k := anchor + 1; k < len(rows); k++ {
			if rows[k].Time.Sub(t0).Seconds() > float64(windowS) {
				break
			}
			if v, ok := effectiveSpeedCfg(rows, k, cfg); ok {
				sum += v
				n++
			}
		}
	}
	if n == 0 {
		return math.Inf(1)
	}
	return sum / float64(n)
}
