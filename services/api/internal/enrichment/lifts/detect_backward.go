package lifts

import "math"

// trimRegionMeanSpeed returns the mean haversine speed across
// rows[lo:hi] (samples that LEAD-GRAD trim peeled off the start of a
// candidate). Used to discriminate boarding-shuffle (mean < 1.5 m/s,
// alt-flat queue walk) from slow-cable Anfang (mean ≥ 1.8 m/s, cabin
// running through pylon clusters at low altitude rate). Returns 0 when
// the region cannot be measured (missing geo, zero duration).
func trimRegionMeanSpeed(rows []StreamPoint, lo, hi int) float64 {
	if hi <= lo || lo < 0 || hi >= len(rows) {
		return 0
	}
	dt := rows[hi].Time.Sub(rows[lo].Time).Seconds()
	if dt <= 0 {
		return 0
	}
	var dist float64
	for k := lo; k < hi; k++ {
		if rows[k].Lat == nil || rows[k].Lng == nil ||
			rows[k+1].Lat == nil || rows[k+1].Lng == nil {
			continue
		}
		dist += Haversine(*rows[k].Lat, *rows[k].Lng, *rows[k+1].Lat, *rows[k+1].Lng)
	}
	return dist / dt
}

// extendCandidateBackward walks start toward lowerBoundIdx (exclusive of any
// previous ride's samples) using the same stop set as the forward pass,
// inverted. Returns the extended start (≤ oldStart). Caller validates the
// extended window with computeStats + validateRide and discards the
// extension if it no longer passes — that guard keeps pre-boarding
// bike-track segments out of the ride.
//
// Stop conditions when walking from oldStart backward:
//   - time gap > SmartRecMaxGapS (recording was paused)
//   - speed under MinSpeedMs accumulating past StopToleranceS (boarding-zone
//     idle leading into the lift line; we pin start at the moment the rider
//     stopped moving so the ride begins at the boarding-line entry, not at
//     the parking lot)
//   - speed over overBandBreakSpdMs (instantaneous GPS spike outside lift
//     band — in backward direction this typically means a free-rolling bike
//     descent on a bike-park trail before entering the lift line)
//   - altitude reversal: for an ascending ride, alt rising > peakDropThreshM
//     above the original ride's start altitude; for a descending ride, the
//     mirror. The ride start anchors the "peak" — anything past it on the
//     wrong side belongs to a different segment.
//   - 65-second altitude plateau (high/medium only): if the altitude has not
//     advanced toward the ride direction for plateauWinS, we have walked
//     into the boarding-zone idle and must stop. Mirrors extendCandidate's
//     forward 65-s plateau check.
func extendCandidateBackward(rows []StreamPoint, oldStart, end int, kind string, ws stats, cfg DetectorConfig, lowerBoundIdx int) int {
	if oldStart <= 0 || oldStart <= lowerBoundIdx {
		return oldStart
	}
	start := oldStart
	goingUp := ws.altRateMs > 0

	// initialAlt anchors the "ride-direction peak" — any backward sample with
	// altitude past this anchor by more than peakDropThreshM has crossed into
	// non-lift terrain.
	initialAlt := math.NaN()
	for k := oldStart; k <= end; k++ {
		if rows[k].AltitudeM != nil {
			initialAlt = *rows[k].AltitudeM
			break
		}
	}

	const peakDropThreshM = 12.0    // m; mirrors extendCandidate — altitude past this off the ride-start anchor means we have crossed into different terrain
	const overBandBreakSpdMs = 22.0 // m/s; mirrors extendCandidate — GPS spike above this is pre-boarding bike descent, not lift
	// backwardStopToleranceS is intentionally tighter than the forward
	// cfg.StopToleranceS (120 s). The forward pass tolerates long mid-lift
	// halts (mtb-park case 30 s tower-stop, multi-resort case pylon wobble). Backward,
	// the same tolerance lets the start drift through the boarding-line
	// queue (skiers shuffle 50–100 m before the gondola at < 0.5 m/s for
	// upwards of a minute) — exactly the boarding-plateau case "start before gondola"
	// shape. 30 s lets us absorb a mid-lift stop that bridges into the
	// upper part of the same ride while shielding boarding-queue drift.
	const backwardStopToleranceS = 30.0
	// altAdvanceStallBackS: walking backward, every prv sample whose
	// altitude does not move further "below" the running min (for an
	// ascending ride) increments a stall counter. After altAdvanceStallBackS
	// consecutive seconds without altitude advance, we are in the boarding
	// queue — alt-flat horizontal motion that the speed-stop branch never
	// catches because skiers shuffle at 0.8–1.2 m/s, well above MinSpeedMs.
	// 45 s tolerates mid-lift altitude wobble (multi-resort case 15:29 ride[10]:
	// barometer + GPS oscillates 2106→2121→2113 over 30 s while the cable
	// is steadily climbing) and pylon dwell/cabin-tilt micro-flats. The
	// boarding-plateau case (boarding-plateau case, transfer case transfer) takes well over
	// 60 s of strict alt-flat — those still trip the gate. validateRide
	// (with the relaxed CV cap on the backward extension) is the
	// downstream check that keeps over-reach in line.
	const altAdvanceStallBackS = 45.0
	const altAdvanceMinM = 3.0 // m; mirrors peakAdvanceMinM — altitude must advance by this much to count as cable-direction progress

	stopAccumS := 0.0
	stopStartIdx := -1
	// extremeAlt = lowest seen so far walking back when goingUp; highest
	// when descending. lastAdvanceTime = wall-clock of the last sample whose
	// altitude pushed extremeAlt past altAdvanceMinM in the ride direction.
	// lastAdvanceIdx = index of that same sample, used to pin start back to
	// the true boarding-to-lift boundary on alt-stall break (otherwise the
	// stall-break's `start` lands inside the boarding plateau and pulls
	// 30–180 s of low-speed queue-shuffle into the window — those samples
	// then explode SpeedCV past validateRide's 0.04 cap and the entire
	// extension is discarded by the caller).
	extremeAlt := initialAlt
	lastAdvanceTime := rows[oldStart].Time
	lastAdvanceIdx := oldStart

	// Sinuosity guard for the freshly-extended slice. Boarding queues
	// (skiers shuffling at the gondola entrance) and bike-park access trails
	// have markedly higher curvature than the lift cable itself. We probe
	// every backwardSinCheckEvery samples (≈ 30 s at 1 Hz, the dominant
	// sample rate); the slice [start-1, sliceTopIdx] captures only the just-
	// added samples, so a queue/trail entry shows up as a sharp ratio jump
	// that the global window-sinuosity (averaged over the whole ride) would
	// dilute. Threshold backwardSinMiniMax = 1.20 sits above MaxSinuosity
	// (1.08) so straight mid-lift segments stay intact, but below the 1.30+
	// values typical of queue zigzag.
	const backwardSinCheckEvery = 30
	const backwardSinMiniMax = 1.20
	// minBoardingPlateauBackS: minimum distance (oldStart → pin-target,
	// in seconds) for alt-reversal and mini-sin pins to commit. Both
	// pins replace the post-BREAK walk-state with a "last clean point"
	// (lastAdvanceIdx / sliceTopIdx) and frequently flip the caller-
	// side validate from false→true. The floor stops that flip when
	// the BREAK fires too close to oldStart for the pin-target to
	// plausibly be a real cable-boarding boundary — short pins land on
	// random pre-cable bike/ski motion and walk the boundary 37–75 m
	// back into pre-boarding terrain.
	//
	// Calibration anchors:
	//   • Edge-830 Ride 4 alt-reversal pin distance 31 s — must NOT fire
	//   • SyntheticBikeparkA Ride 3 alt-reversal pin distance 19 s — must NOT fire
	//   • SyntheticBikeparkA Ride 10 alt-reversal pin distance 24 s — must NOT fire
	//   • Bug-A3 synth alt-reversal pin distance 88 s — must fire
	//   • Strava-App L02 ride 10 mini-sin pin distance 147 s — must fire
	//   • SyntheticBikeparkB L10 mini-sin pin distance 155 s — fires (admits +6 m
	//     boundary drift inside the ✓-band, acceptable per "kaum
	//     verschlechtern" budget; tightening the floor breaks Strava L02).
	//   • SyntheticCableTraverse Lift E Auffahrt 2 mini-sin pin distance 367 s — must fire
	//
	// 60 s separates the must-NOT-fire band (≤31 s) from the must-fire
	// band (≥88 s) cleanly. Threshold 200 s would break Strava-App L02
	// ride 10 (147 s) — verified empirically against the corpus.
	const minBoardingPlateauBackS = 60.0
	// maxCablePlateauBackS: once the cable-plateau bypass fires, limit how long the plateau can extend
	// backward (45 s ≈ two probed windows). Prevents the bypass from absorbing an entire boarding queue
	// whose horizontal speed happens to match cable cruise.
	const maxCablePlateauBackS = 45.0
	// Boarding-plateau hard-boundary (Bug-E): tracks consecutive low-
	// speed samples encountered walking back. When ≥ 5 consecutive
	// samples land below 1.5 m/s AND the current alt sits ≥ 10 m
	// below initialAlt (rules out mid-cable pylon stops at the same
	// alt as the cable proper), the walk has crossed into a true
	// boarding plateau — pin start to the latest plateau sample + 1
	// (the first non-plateau sample on the cable side) and break
	// before the walk overshoots into the preceding ski approach
	// where path zigzag would inflate sinuosity past MaxSinuosity
	// and validateRide would discard the entire extension.
	const plateauLowSpdThresh = 1.5
	const plateauMinConsec = 5
	const plateauMinAltDropM = 10.0
	// plateauMaxCumDistM caps the path length over the consec samples.
	// A true boarding plateau is near-stationary (skiers shuffling
	// 0.5–1.0 m total over 5 s); a mid-cable horizontal section keeps
	// the cabin at cable-class speed (4 m/s × 5 s = 20 m motion). The
	// 3 m cap admits stationary boarding shuffle and rejects motion.
	const plateauMaxCumDistM = 3.0
	plateauConsec := 0
	plateauLatestIdx := -1
	plateauCumDist := 0.0
	sliceTopIdx := oldStart
	sinCheckCounter := 0
	cablePlateauTopIdx := -1

	for start-1 >= lowerBoundIdx {
		cur := rows[start]
		prv := rows[start-1]
		dt := cur.Time.Sub(prv.Time).Seconds()
		if dt <= 0 || dt > float64(cfg.SmartRecMaxGapS) {
			dprintf("BACK BREAK gap dt=%.1f at start=%d t=%s\n", dt, start, cur.Time.Format("15:04:05"))
			break
		}
		// effectiveSpeedCfg(rows, k) = haversine(rows[k-1]→rows[k]) / dt; that
		// is the speed entering 'cur' from 'prv', exactly what we want when
		// deciding whether to absorb prv into the ride.
		spd, spdOK := effectiveSpeedCfg(rows, start, cfg)
		// Boarding-plateau hard-boundary (Bug-E): a sustained low-
		// speed cluster while walking backward at significant alt
		// drop below initialAlt is a true boarding plateau. Pin
		// start to plateauLatestIdx+1 and break — the alt-drop guard
		// prevents mid-cable pylon stops (at the cable's alt) from
		// triggering the gate. Runs before isStop so the cluster
		// counter sees every plateau sample (isStop's < 0.7 m/s
		// cap is stricter than this gate's 1.5 m/s).
		if spdOK && spd < plateauLowSpdThresh {
			if plateauConsec == 0 {
				plateauLatestIdx = start
				plateauCumDist = 0.0
			} else if cur.Lat != nil && cur.Lng != nil &&
				rows[start+1].Lat != nil && rows[start+1].Lng != nil {
				// Walking back: the segment crossed in this iteration
				// connects rows[start] (cur) to rows[start+1] (the
				// previously-walked cur, one step later in time).
				plateauCumDist += Haversine(*cur.Lat, *cur.Lng, *rows[start+1].Lat, *rows[start+1].Lng)
			}
			plateauConsec++
			if plateauConsec >= plateauMinConsec && !math.IsNaN(initialAlt) &&
				rows[start].AltitudeM != nil &&
				initialAlt-*rows[start].AltitudeM >= plateauMinAltDropM &&
				plateauCumDist < plateauMaxCumDistM {
				dprintf("BACK BREAK boarding-plateau consec=%d at start=%d t=%s alt=%.1f init=%.1f cumDist=%.1f pin->latest+1=%d\n",
					plateauConsec, start, cur.Time.Format("15:04:05"), *rows[start].AltitudeM, initialAlt, plateauCumDist, plateauLatestIdx+1)
				if plateauLatestIdx+1 <= oldStart && plateauLatestIdx+1 > start {
					start = plateauLatestIdx + 1
				}
				break
			}
		} else {
			plateauConsec = 0
			plateauLatestIdx = -1
			plateauCumDist = 0.0
		}
		isStop := spdOK && spd < cfg.MinSpeedMs
		if isStop {
			if stopStartIdx == -1 {
				stopStartIdx = start
				dprintf("BACK STOP enter at start=%d t=%s spd=%.2f\n", start, cur.Time.Format("15:04:05"), spd)
			}
			stopAccumS += dt
			if stopAccumS > backwardStopToleranceS {
				dprintf("BACK BREAK stop overflow %.1fs\n", stopAccumS)
				start = stopStartIdx
				break
			}
			start--
			continue
		}
		if spdOK && spd > overBandBreakSpdMs {
			dprintf("BACK BREAK over-band spd=%.1f at start=%d\n", spd, start)
			break
		}
		if stopStartIdx != -1 {
			stopStartIdx = -1
			stopAccumS = 0
		}
		// Altitude-reversal anchor. When the back-walk drifts into
		// pre-boarding terrain whose altitude clearly contradicts the
		// ride direction (e.g. ski approach 30+ m above the cable's
		// valley station), pin start to lastAdvanceIdx — the last
		// sample where altitude actually advanced in the cable
		// direction. This mirrors alt-stall's behaviour and matters
		// for the SyntheticCableTraverse Lift E Auffahrt 2 shape, where the boarding
		// plateau is shorter than altAdvanceStallBackS (35 s plateau
		// vs 45 s threshold) and the in-plateau speed jitter prevents
		// stop-overflow — without the pin, walk just halts inside the
		// ski terrain and validateRide rejects the entire extension
		// for sin > MaxSinuosity, losing the boarding boundary the
		// pin would otherwise capture.
		if (kind == "high" || kind == "medium") && prv.AltitudeM != nil && !math.IsNaN(initialAlt) {
			var hitReversal bool
			if goingUp {
				if *prv.AltitudeM > initialAlt+peakDropThreshM {
					hitReversal = true
				}
			} else {
				if *prv.AltitudeM < initialAlt-peakDropThreshM {
					hitReversal = true
				}
			}
			if hitReversal {
				pinDistS := rows[oldStart].Time.Sub(rows[lastAdvanceIdx].Time).Seconds()
				dprintf("BACK BREAK alt-reversal prv=%.1f init=%.1f at start=%d pin->lastAdvIdx=%d distS=%.1f\n",
					*prv.AltitudeM, initialAlt, start, lastAdvanceIdx, pinDistS)
				if lastAdvanceIdx > start && lastAdvanceIdx <= oldStart && pinDistS >= minBoardingPlateauBackS {
					start = lastAdvanceIdx
				}
				break
			}
		}
		// Alt-advance stall (high/medium): walking backward, the ride direction
		// expects altitude to keep dropping (goingUp) / rising (descending).
		// When that advance stalls for altAdvanceStallBackS seconds, we have
		// crossed out of the lift line into the boarding queue — boarding-plateau case
		// "start before gondola" is exactly this shape: skiers shuffle 50–
		// 100 m on flat terrain before stepping onto the moving gondola, and
		// the per-step speed sits above MinSpeedMs so the speed-stop branch
		// never fires.
		if (kind == "high" || kind == "medium") && prv.AltitudeM != nil && !math.IsNaN(extremeAlt) {
			advanced := false
			if goingUp {
				if *prv.AltitudeM < extremeAlt-altAdvanceMinM {
					extremeAlt = *prv.AltitudeM
					lastAdvanceTime = prv.Time
					lastAdvanceIdx = start - 1
					cablePlateauTopIdx = -1
					advanced = true
				}
			} else {
				if *prv.AltitudeM > extremeAlt+altAdvanceMinM {
					extremeAlt = *prv.AltitudeM
					lastAdvanceTime = prv.Time
					lastAdvanceIdx = start - 1
					cablePlateauTopIdx = -1
					advanced = true
				}
			}
			if !advanced && lastAdvanceTime.Sub(prv.Time).Seconds() > altAdvanceStallBackS {
				// Cable-plateau bypass: a real lift can hold a horizontal
				// cable section for 30–60 s mid-route (multi-section gondola
				// passing through a station, sag-cable approaching the pylon
				// near a turn-around). During that section alt stays flat but
				// the cable moves the rider at full cable speed (3–8 m/s),
				// well above any boarding-queue shuffle (0.1–1.5 m/s). The
				// alt-stall gate is meant for the boarding-queue case: walk
				// further back through the plateau iff mean speed clearly
				// stays in cable-cruise band. Smartphone GPX ride 2 calibrated
				// case: 38 s alt-flat plateau at 1842 m between 10:05:30 and
				// 10:06:08 with chunked-mean speed 4.0 m/s — the cable was
				// running through a horizontal section at L08-Tal pylon.
				stallSpdMean := backwardStallMeanSpeed(rows, start-1, lastAdvanceIdx, cfg)
				if stallSpdMean >= 2.5 {
					if cablePlateauTopIdx < 0 {
						cablePlateauTopIdx = lastAdvanceIdx
					}
					dprintf("BACK skip alt-stall mean=%.2f≥2.5 (cable-plateau) at start=%d\n",
						stallSpdMean, start)
					// Reset the stall counter so the loop keeps walking back
					// without re-firing the gate on the same plateau.
					lastAdvanceTime = prv.Time
					lastAdvanceIdx = start - 1
				} else {
					dprintf("BACK BREAK alt-stall extreme=%.1f prv=%.1f stall=%.1fs spdMean=%.2f at start=%d pin->lastAdvIdx=%d\n",
						extremeAlt, *prv.AltitudeM, lastAdvanceTime.Sub(prv.Time).Seconds(), stallSpdMean, start, lastAdvanceIdx)
					if lastAdvanceIdx > start && lastAdvanceIdx <= oldStart {
						start = lastAdvanceIdx
					}
					break
				}
			}
		}
		if cfg.RoadClimbBoundaryGuard && cablePlateauTopIdx >= 0 &&
			rows[cablePlateauTopIdx].Time.Sub(prv.Time).Seconds() > maxCablePlateauBackS {
			dprintf("BACK BREAK cable-plateau overrun dur=%.1fs start=%d pin->lastAdvIdx=%d\n",
				rows[cablePlateauTopIdx].Time.Sub(prv.Time).Seconds(), start, lastAdvanceIdx)
			if lastAdvanceIdx > start && lastAdvanceIdx <= oldStart {
				start = lastAdvanceIdx
			}
			break
		}
		sinCheckCounter++
		if sinCheckCounter >= backwardSinCheckEvery && (kind == "high" || kind == "medium") {
			if start-1 < sliceTopIdx {
				sin := windowSinuosity(rows, start-1, sliceTopIdx)
				if sin > backwardSinMiniMax {
					// Pin start to the last clean slice top so the
					// ride boundary doesn't dangle inside the high-
					// sinuosity spike (boarding queue / ski approach).
					// Mirrors the alt-stall break further up which
					// already pins start to lastAdvanceIdx. Only
					// activates when at least one prior probe has
					// succeeded (sliceTopIdx walked below oldStart) —
					// a first-probe BREAK leaves start unchanged so
					// the legitimate near-window cable lift-off
					// samples (≤30 s of pre-initial-window cable
					// acceleration) are not discarded.
					pinDistS := rows[oldStart].Time.Sub(rows[sliceTopIdx].Time).Seconds()
					dprintf("BACK BREAK mini-sin=%.3f > %.3f for [%d..%d] sliceTop=%d oldStart=%d distS=%.1f\n",
						sin, backwardSinMiniMax, start-1, sliceTopIdx, sliceTopIdx, oldStart, pinDistS)
					if sliceTopIdx < oldStart && sliceTopIdx > start && pinDistS >= minBoardingPlateauBackS {
						start = sliceTopIdx
					}
					break
				}
			}
			sliceTopIdx = start - 1
			sinCheckCounter = 0
		}
		start--
	}
	return start
}

// backwardStallMeanSpeed returns the mean effective speed across the alt-
// stall window [lo, hi] inclusive. Walks `lo`→`hi` and averages every
// sample whose effective speed (sensor or haversine fallback) is reported.
// Returns 0 when fewer than 5 valid samples — a small window cannot
// reliably distinguish boarding queue from cable plateau, so the caller
// treats it as if mean were below the cable threshold.
func backwardStallMeanSpeed(rows []StreamPoint, lo, hi int, cfg DetectorConfig) float64 {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(rows) {
		hi = len(rows) - 1
	}
	if lo >= hi {
		return 0
	}
	var sum float64
	var n int
	for k := lo; k <= hi; k++ {
		if spd, ok := effectiveSpeedCfg(rows, k, cfg); ok {
			sum += spd
			n++
		}
	}
	if n < 5 {
		return 0
	}
	return sum / float64(n)
}

// extendValidatedCandidateBackward keeps the earlier start only if it still passes validation.
func extendValidatedCandidateBackward(rows []StreamPoint, preTrimStart, start, finalEnd, prevFinalEnd int, kind string, final stats, cfg DetectorConfig) (int, stats) {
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
	//       otherwise.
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
	return start, final
}
