package lifts

import (
	"math"
	"time"
)

// extendCandidate advances the window forward from initialEnd. The extension
// rule depends on the kind:
//
//   - high / medium — altitude direction continues (Python rule, ±2 m tolerance)
//     plus stop-tolerance with altitude-reversal-on-resume check.
//   - bidir         — extend while effective speed stays in lift band; close on
//     the same stop-tolerance + altitude-reversal-on-resume check.
//     No per-step direction check (the whole point of bidir).
func extendCandidate(rows []StreamPoint, start, initialEnd int, kind string, ws stats, cfg DetectorConfig) int {
	end := initialEnd
	stopStartIdx := -1
	stopAccumS := 0.0
	goingUp := ws.altRateMs > 0
	// endViaStopIndicator: set when the loop terminates because the data
	// already encodes "the lift has stopped here" (cabin parked, plateau,
	// disembark, peak reversal). Used downstream to suppress PEAKADV /
	// trimTrailingLowGradient — those trims peel back past the bergstation
	// when the stop-indicator already pinned end correctly.
	endViaStopIndicator := false

	// peakAlt tracks running max (going up) or min (going down) so we can
	// close the window when altitude has fallen/risen far enough off the
	// peak — sustained reversal that per-pair `altDelta < -2` cannot catch
	// (skiing between lifts loses altitude at <1 m/s, never tripping the
	// per-pair 2 m threshold).
	//
	// peakStallMaxS guards against lift-top plateau over-extension: once the
	// peak altitude stops advancing for this many seconds, the lift has
	// effectively ended (rider has dismounted, even if speed has not yet
	// risen above MinSpeedMs).
	// peakDropThreshM = single-sample altitude drop off the peak that signals
	// the lift has ended. Originally 5 m, but ski-FIT barometers produce 5–9 m
	// single-sample wobble on a steadily climbing lift (multi-resort case 15:19:15
	// peak 1985 → 1978 → 1995 within 30 s). 12 m holds against the wobble
	// while still firing on real disembarks — stepping off the chair drops
	// alt 20–30 m within the first 30 s of skiing.
	const peakDropThreshM = 12.0
	const peakAdvanceMinM = 3.0 // m; robust to ±1 m barometer noise — only a real advance counts
	const stallTimeoutS = 20.0  // s; seconds with no altitude advance before declaring a stall; short enough to fire before the rider walks far off the lift top
	// stallMinDropM aligned with peakDropThreshM = 12 — both gate the same
	// physical event (sustained altitude reversal); the difference is only
	// the time aspect (stall = drop + 20 s without advance, peakDrop =
	// instant single-sample drop). 12 m holds against the 5–10 m ski-FIT
	// barometer wobble without losing real disembarks.
	const stallMinDropM = 12.0
	lastAlt := math.NaN()
	peakAlt := math.NaN()
	peakAdvanceAlt := math.NaN()
	peakAdvanceIdx := initialEnd
	lastAdvanceTime := rows[initialEnd].Time
	for k := initialEnd; k >= start; k-- {
		if rows[k].AltitudeM != nil {
			lastAlt = *rows[k].AltitudeM
			peakAdvanceIdx = k
			lastAdvanceTime = rows[k].Time
			break
		}
	}
	if !math.IsNaN(lastAlt) {
		peakAlt = lastAlt
		peakAdvanceAlt = lastAlt
	}

	// Bidir-only sinuosity guard: an aerial tramway track is a straight line, so
	// the cumulative-distance / straight-line ratio stays near 1.0 for the
	// entire ride. Without this check, a bidir window keeps growing when
	// the rider dismounts at the upper station and immediately rolls into
	// a bike-park trail (smartphone GPX 11:16: real bidirectional tramway ~260 s,
	// extension ran 1577 s with sin=1.94). Probed every 30 indices to keep
	// the cost down — the rider's first off-lift turn pushes sin above the
	// 1.05 cap within a chunk. validateRide()'s final sinuosity check uses
	// the same cap; this just stops the window from over-extending into
	// non-lift terrain before the trim/validate stage runs.
	const bidirSinCheckEvery = 30
	bidirSinLastCheckEnd := initialEnd
	// ws covers exactly [start, initialEnd], so the probes only add what follows.
	bidirPath := ws.windowPath

	for end+1 < len(rows) {
		cur := rows[end]
		nxt := rows[end+1]
		dt := nxt.Time.Sub(cur.Time).Seconds()
		if dt <= 0 || dt > float64(cfg.SmartRecMaxGapS) {
			dprintf("BREAK gap dt=%.1f at end=%d t=%s\n", dt, end, cur.Time.Format("15:04:05"))
			break
		}
		spd, spdOK := effectiveSpeedCfg(rows, end+1, cfg)
		// Stop branch. Ambiguous (no usable speed) samples interleaved into
		// a real stop must not break the stop accumulation — at the
		// bergstation GPS often drops out for 1–6 s while the cabin is
		// stationary, and a 30 s disembark would otherwise be split into
		// 5–11 s sub-stops. While already in a stop, we stay in the stop
		// until a clear moving sample arrives (spdOK && spd >= MinSpeed).
		var isStop bool
		if stopStartIdx != -1 {
			isStop = !(spdOK && spd >= cfg.MinSpeedMs)
		} else {
			isStop = spdOK && spd < cfg.MinSpeedMs
		}
		if isStop {
			if stopStartIdx == -1 {
				stopStartIdx = end
				dprintf("STOP enter at end=%d t=%s spd=%.2f\n", end, cur.Time.Format("15:04:05"), spd)
			}
			stopAccumS += dt
			if stopAccumS > float64(cfg.StopToleranceS) {
				dprintf("BREAK stop overflow %.1fs\n", stopAccumS)
				end = stopStartIdx
				endViaStopIndicator = true
				break
			}
			end++
			continue
		}
		// Resume from stop
		if stopStartIdx != -1 {
			if shouldCloseOnResume(rows, start, stopStartIdx, end+1, cfg) {
				dprintf("BREAK resume reversal at stopStart=%d resume=%d\n", stopStartIdx, end+1)
				end = stopStartIdx
				endViaStopIndicator = true
				break
			}
			// Disembark vs pylon-stop: a real lift-end stop has the rider
			// stepping off and rolling/walking on a near-flat plateau —
			// post-resume altitude rate stays well below pre-stop rate. A
			// pylon stop interrupts the same cable run, so post-resume rate
			// recovers to the pre-stop level. DB cross-check on
			// mtb-park case-2 ride[3] (14:45:27→14:45:39): 12 s stop, pre-stop
			// rate 0.55 m/s on the chairlift cable, post-resume 0.05 m/s
			// crossing the bergstation plateau — ratio 0.09. Cap at 0.40
			// to keep variability in real lift cables (cabin-brake regions
			// drift to 0.5 × cable rate at most).
			if (kind == "high" || kind == "medium") && stopStartIdx >= 0 {
				stopDur := rows[end+1].Time.Sub(rows[stopStartIdx].Time).Seconds()
				if stopDur >= 8.0 {
					// Pre-stop window 60 s: at the bergstation cable cars decelerate
					// for the last 15–30 s, so a 30 s window already shows half the
					// disembark drift (alpine ski-resort case ride[01]: pre-30s rate 0.20 m/s
					// even though the cable was running 0.7+ m/s through the
					// preceding minute). 60 s averages over enough cable to hold
					// pre-stop rate above the 0.30 m/s lift floor while the brake
					// drift dilutes only to ~0.32 m/s.
					preStopRate := altRateLastSeconds(rows, start, stopStartIdx, 60.0)
					postResumeRate := altRateNextSeconds(rows, end+1, 30.0, len(rows)-1)
					// Pre-stop floor 0.40 m/s ensures we are clearly on a lift
					// cable (chairlifts run 0.5–2 m/s vertical, gondolas 1–3.8;
					// boarding-zone shuffles sit at 0.1–0.3 even with a mild
					// alt drift). Ratio cap 0.30 keeps the test sharp: a true
					// disembark drops to 0.05–0.15 m/s of skating, while a
					// resuming pylon stop returns to >0.5 × pre-stop rate.
					if preStopRate >= 0.40 && postResumeRate < 0.30*preStopRate {
						dprintf("BREAK disembark stopDur=%.1fs preRate=%.3f postRate=%.3f at stopStart=%d\n",
							stopDur, preStopRate, postResumeRate, stopStartIdx)
						end = stopStartIdx
						endViaStopIndicator = true
						break
					}
				}
			}
			dprintf("RESUME ok stopAccum=%.1fs stopStart=%d\n", stopAccumS, stopStartIdx)
			stopStartIdx = -1
			stopAccumS = 0
		}
		// Out-of-band speed → close. The threshold is intentionally above
		// MaxSpeedMs (which validateRide enforces against the mean): a
		// single sample-level GPS speed spike (calibrated aerial tramway 1
		// aerial tramway at 08:58:45: 17.8 m/s instantaneous through a
		// continuously-moving cabin) must not break a real ride. The
		// chunk-mean and median CV gates downstream still reject true
		// over-band candidates.
		const overBandBreakSpdMs = 22.0
		if spdOK && spd > overBandBreakSpdMs {
			dprintf("BREAK over-band spd=%.1f at end=%d t=%s\n", spd, end, cur.Time.Format("15:04:05"))
			break
		}
		// 60-second flat-plateau check: if altitude has barely changed
		// over the past 60 s the lift is stationary or the rider has
		// reached the top — close the window. This is a backstop that
		// catches mid-tour station-to-station transfers (e.g. transfer case
		// transfer-station case → secondary transfer station at 1334 m for 4 minutes) where
		// altitude stays exactly flat so the drop-based stall does not
		// fire, AND boarding-zone idle time longer than 60 s. Disabled
		// for bidir: an aerial tramway's valley crossing (calibrated bidir case:
		// 14:17:06 alt=2446 → 14:18:06 alt=2444) looks identical to a
		// plateau over 60 s; the trim-back-to-lastInBandIdx below handles
		// the trailing disembark zone instead.
		if (kind == "high" || kind == "medium") && nxt.AltitudeM != nil {
			// plateauWinS raised from 60 → 65 s. Mid-lift Stops up to ~50 s
			// (mtb-park case 13:51 ~30 s lift halt, multi-resort case 15:29 mid-chairlift
			// tower / pylon wobble) leave the 65 s window dominated by surrounding
			// climb-segments and stay above the 2 m delta cap. Real station-
			// to-station transfers — transfer case transfer-station case → secondary transfer station
			// (~4 min walk), wrist-device sample (~83 s inter-lift transfer),
			// multi-section connector station (~3 min) — all stretch alt-flat
			// past the 65 s window and still trip the check, so the two lifts
			// are recorded as separate rides.
			const plateauWinS = 65.0
			const plateauMaxDeltaM = 2.0
			// Cable-cruise gate for the tight (2 m) plateau. A multi-section
			// gondola's mid-cable horizontal hand-off (multi-section case 1 multi-A
			// approach to Mid1: 39 s of alt-flat 1628–1631 m at cable-cruise
			// 4.9 m/s before the cabin actually parks) keeps median speed at
			// full cable cruise. The unconditional 2 m gate closed there too
			// eagerly, ending ride0 200 m short of Mid1. Speed-gated tier
			// closes only when the rider has actually disembarked / cable
			// has stopped (median drops below cable cruise band).
			const cableCruiseMinSpd = 2.5
			cutoff := nxt.Time.Add(-time.Duration(plateauWinS) * time.Second)
			var refAlt = math.NaN()
			refOK := false
			for k := end; k >= start; k-- {
				if rows[k].Time.Before(cutoff) {
					break
				}
				if rows[k].AltitudeM != nil {
					refAlt = *rows[k].AltitudeM
					refOK = true
				}
			}
			if refOK && nxt.Time.Sub(rows[start].Time).Seconds() >= plateauWinS {
				altDelta := math.Abs(*nxt.AltitudeM - refAlt)
				if altDelta < plateauMaxDeltaM {
					medSpd := medianEffectiveSpeedLastSeconds(rows, end, plateauWinS, cfg)
					if medSpd < cableCruiseMinSpd {
						dprintf("BREAK plateau60s ref=%.1f cur=%.1f medSpd=%.2f at end=%d t=%s\n",
							refAlt, *nxt.AltitudeM, medSpd, end, cur.Time.Format("15:04:05"))
						endViaStopIndicator = true
						break
					}
					dprintf("plateau60s skip cable-cruise ref=%.1f cur=%.1f medSpd=%.2f at end=%d t=%s\n",
						refAlt, *nxt.AltitudeM, medSpd, end, cur.Time.Format("15:04:05"))
				}
			}
		}

		// Direction continuation for high/medium — peak-reversal only.
		// Per-pair altDelta is too sensitive to barometer sample noise
		// (cycling-computer device streams routinely show ±2-3m single-sample jitter on a
		// steadily climbing gondola); peakDropThreshM=5m catches sustained
		// reversals robustly.
		if (kind == "high" || kind == "medium") && nxt.AltitudeM != nil && !math.IsNaN(lastAlt) {
			// PeakDrop / stall do NOT set endViaStopIndicator: those breaks
			// fire AFTER alt has reversed >= peakDropThreshM (12 m) off the
			// peak — end is already 12 m into the disembark descent / next-
			// ride trail. The trims still need to walk back to the actual
			// peak. Setting the flag here would leak skiing/biking samples
			// into the ride (multi-section case 1 ride[06-08]: desc=46-63 m mixed
			// into asc=89-128 m — the descent leaked from the peak-drop
			// boundary into the ride window).
			if goingUp {
				if !math.IsNaN(peakAlt) && peakAlt-*nxt.AltitudeM > peakDropThreshM {
					dprintf("BREAK peakDrop peak=%.1f cur=%.1f at end=%d t=%s\n", peakAlt, *nxt.AltitudeM, end, cur.Time.Format("15:04:05"))
					break
				}
				// Peak-stall: no upward advance for stallTimeoutS AND alt
				// has dropped at least stallMinDropM off the peak. The drop
				// requirement keeps mid-ride plateaus (gondola dwell at a
				// turn-around / boarding-zone slowdown) from triggering a
				// false close — those leave alt stagnant, not lower.
				stalled := nxt.Time.Sub(lastAdvanceTime).Seconds() > stallTimeoutS
				dropped := !math.IsNaN(peakAlt) && peakAlt-*nxt.AltitudeM >= stallMinDropM
				if stalled && dropped {
					dprintf("BREAK stall lastAdv=%s peak=%.1f cur=%.1f at end=%d\n",
						lastAdvanceTime.Format("15:04:05"), peakAlt, *nxt.AltitudeM, end)
					break
				}
			} else {
				if !math.IsNaN(peakAlt) && *nxt.AltitudeM-peakAlt > peakDropThreshM {
					dprintf("BREAK peakRise at end=%d\n", end)
					break
				}
				stalled := nxt.Time.Sub(lastAdvanceTime).Seconds() > stallTimeoutS
				risen := !math.IsNaN(peakAlt) && *nxt.AltitudeM-peakAlt >= stallMinDropM
				if stalled && risen {
					dprintf("BREAK stall(down) lastAdv=%s\n", lastAdvanceTime.Format("15:04:05"))
					break
				}
			}
		}
		if kind == "bidir" && (end-bidirSinLastCheckEnd) >= bidirSinCheckEvery {
			sin := bidirPath.probe(rows, start, end, bidirSinLastCheckEnd+1)
			if sin > cfg.BidirSinuosityMax {
				dprintf("BREAK bidir-sin sin=%.3f at end=%d t=%s\n",
					sin, end, rows[end].Time.Format("15:04:05"))
				break
			}
			bidirSinLastCheckEnd = end
		}
		if nxt.AltitudeM != nil {
			lastAlt = *nxt.AltitudeM
			if math.IsNaN(peakAlt) {
				peakAlt = *nxt.AltitudeM
				peakAdvanceAlt = *nxt.AltitudeM
				peakAdvanceIdx = end + 1
				lastAdvanceTime = nxt.Time
			} else if goingUp {
				if *nxt.AltitudeM > peakAlt {
					peakAlt = *nxt.AltitudeM
				}
				if *nxt.AltitudeM > peakAdvanceAlt+peakAdvanceMinM {
					peakAdvanceAlt = *nxt.AltitudeM
					peakAdvanceIdx = end + 1
					lastAdvanceTime = nxt.Time
				}
			} else {
				if *nxt.AltitudeM < peakAlt {
					peakAlt = *nxt.AltitudeM
				}
				if *nxt.AltitudeM < peakAdvanceAlt-peakAdvanceMinM {
					peakAdvanceAlt = *nxt.AltitudeM
					peakAdvanceIdx = end + 1
					lastAdvanceTime = nxt.Time
				}
			}
		}
		end++
	}
	// Trim end back to the last sample where altitude actually advanced — any
	// trailing plateau samples (rider waiting at lift top) only inflate the
	// stats with sensor-zero / GPS-noisy speed readings.
	// PeakAdvance trim only when the loop ran out without a stop-indicator
	// break: those breaks (disembark, plateau60s, stop overflow, resume
	// reversal) already pin end at the bergstation arrival. peakAdvanceMinM=3
	// uses strict-greater-than against the running peak, so a final 773→776
	// alt step at the bergstation does not register and leaves
	// peakAdvanceIdx pinned 30 s earlier — slow-cable bikepark case ride[02] @ 11:40:01
	// (disembark BREAK) was cut by this. The stop-indicator gate fixes that
	// while keeping the trim active for natural-end candidates that just hit
	// stream end / a smart-recording gap.
	if (kind == "high" || kind == "medium") && peakAdvanceIdx > start && peakAdvanceIdx < end && !endViaStopIndicator {
		end = peakAdvanceIdx
	}
	// Trailing trim (per-kind selection):
	//   - Stop-indicator end + fast lift (rideAltRate ≥ 0.30 m/s): trim only
	//     the truly stationary tail samples (speed < MinSpeedMs). The BREAK
	//     already pinned end at stopStartIdx (FIRST low-speed sample); the
	//     10–30 s of cable-decel just before it is part of the lift and must
	//     be preserved. Chunk-trim removes those decel chunks because their
	//     GPS-haversine speed (1.5–2 m/s) falls below 0.5 × median (1.95 m/s
	//     for cruise=3.9), landing 30–65 m short of the bergstation. alpine ski-resort case
	//     ride[03] (rideAltRate=0.92, BREAK disembark at 11:15:33, chunk-trim
	//     cuts to 11:15:04 = 63 m short) is the calibrated case. Sample-level
	//     trim walks back only while speed < MinSpeedMs, keeping the entire
	//     decel zone in the ride.
	//   - All other endings (slow chairlift OR natural-end): keep the chunk
	//     trim. Slow chairlifts (slow-cable bikepark case Bahn 2, rideAltRate=0.20) need it
	//     because BREAK fires LATE (preStopRate ≥ 0.40 discriminator unmet on
	//     0.2 m/s cable) and end runs into 80+ s of bergstation walk-around;
	//     chunk-trim correctly peels that back. Natural-end candidates rely
	//     on it for aerial-tramway disembark coast (8 m/s → walk pace in 30 s).
	rideDur := rows[end].Time.Sub(rows[start].Time).Seconds()
	rideAltRate := 0.0
	if rideDur > 0 && rows[start].AltitudeM != nil && rows[end].AltitudeM != nil {
		rideAltRate = math.Abs(*rows[end].AltitudeM-*rows[start].AltitudeM) / rideDur
	}
	const fastLiftAltRate = 0.30
	if endViaStopIndicator && rideAltRate >= fastLiftAltRate {
		end = trimTrailingLowSpeedSamples(rows, start, end, cfg)
		// Walk-off trim: at fast-lift bergstations the cable's altitude
		// plateaus 5–15 s before the rider disembarks, then the rider walks
		// 10–35 m past the cable terminal at 1–3 m/s before BREAK disembark
		// fires on the gate-stop. trimTrailingLowSpeedSamples does not catch
		// it (walking speed is above MinSpeedMs=0.7), so end overshoots the
		// bergstation by 30+ m on stations with longer disembark walks.
		// multi-resort case r9 (Lift 4): 34 m past, r13 (Lift 8): 31 m past.
		// Walk back while the trailing 5 s alt-rate at end is below 0.15 m/s
		// — well under fast-lift cruise (0.30+ m/s) and under the natural
		// cable-decel slope (0.20–0.40 m/s on alpine ski-resort case-class gondolas), so
		// only the truly flat platform tail gets peeled.
		end = trimTrailingAltPlateau(rows, start, end)
	} else {
		end = trimTrailingChunks(rows, start, end)
	}
	// Trailing-sinuosity trim: speed-based trim above misses bike-park trails
	// that descend at lift-comparable speeds (5–10 m/s) but curve sharply —
	// alpine ski-resort case ride[01] end[1] runs the lift-cable straight, then keeps going
	// down a switchback ski/wander trail; mtb-park case ride[7], mtb-park case-2 ride[3]
	// end[3] do the same on bike-park downhill flow. Probe the tail in 30 s
	// windows: while the tail's sinuosity > 1.20, peel back 10 s and re-check.
	// Skip for bidir (the per-loop bidir-sin guard already handles it).
	end = trimTrailingHighSinuosity(rows, start, end, kind)
	// (disembark-discontinuity test was tried and reverted: peel-back logic
	// false-triggered on mid-lift pylon stops, causing 5+ phantom lifts in
	// multi-resort case/multi-section case. Pylon dwell creates the same mid-vs-tail ratio
	// signature as a real disembark. Solving that needs lookahead — checking
	// whether altRate recovers — which the post-trim layer lacks. Disembark
	// detection happens in the forward pass via peakStall + plateau60s.)
	// Trailing-low-gradient trim: catches the post-disembark uphill skating /
	// flat schuss that the discontinuity test misses because the mid-window
	// itself has already dropped below 0.30 m/s. Probe last 60 s; if its
	// gradient + altRate stay below the lift floor, peel back 10 s and retest.
	end = trimTrailingLowGradient(rows, start, end, kind, cfg)
	return end
}

func shouldCloseOnResume(rows []StreamPoint, start, stopIdx, resumeIdx int, cfg DetectorConfig) bool {
	if rows[start].AltitudeM == nil || rows[stopIdx].AltitudeM == nil || rows[resumeIdx].AltitudeM == nil {
		return false
	}
	before := *rows[stopIdx].AltitudeM - *rows[start].AltitudeM
	after := *rows[resumeIdx].AltitudeM - *rows[stopIdx].AltitudeM
	return signWithThresh(before, 2.0)*signWithThresh(after, 2.0) < 0
}

func signWithThresh(x, thresh float64) float64 {
	if x > thresh {
		return 1
	}
	if x < -thresh {
		return -1
	}
	return 0
}
