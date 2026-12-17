package lifts

import "math"

func mergeMidLiftSplits(in []rideWithIdx, rows []StreamPoint, cfg DetectorConfig) []rideWithIdx {
	if len(in) < 2 {
		return in
	}
	// maxGapS / maxPosDistM: standard merge tier — pylon-stop and recording-glitch splits
	// produce gaps < 20 s with endpoints < one cabin-length (25 m) apart.
	const maxGapS = 20.0
	const maxPosDistM = 25.0
	// Cable-hold tier: a chairlift / gondola operator stops the cable mid-ride
	// when someone needs help boarding or disembarking at a station. The rider
	// hangs in the air at the same GPS position for 30–210 s, then the cable
	// resumes. Calibrated cases — both user-confirmed as a single physical
	// lift ride (no mid-station, same lift as adjacent un-split rides):
	//   wrist-device ride 9/10: L03 express lift, 70 s halt @ alt 1715
	//   cycling head-unit ride 2/3:   L08, 210 s halt @ alt 2336
	// Distinguishing cable-hold from a true mid-station boarding-transfer:
	//   - drift between gap.start and gap.end ≤ 5 m (cabin held in place)
	//   - max sample drift inside the gap ≤ 10 m (rider not walking around)
	// Together these gates allow up to 240 s gap to merge — long enough for a
	// realistic cable hold plus disembark-help, short enough to refuse a true
	// mid-station walk (L03→L04 at the shared platform, where
	// the rider walks ≥30 m across to board the next lift in 25–60 s).
	const cableHoldGapS = 240.0
	// cableHoldEndDriftM raised 5 → 15 m. Two effects accumulate:
	//   1. Trim peels trailing cable-decel from prev's end and trailing
	//      cable-accel from cur's start, so the trimmed boundaries sit a
	//      few metres inside the cable line on each side.
	//   2. The continuous-stream gap may end with a no-sample sub-window
	//      (cycling-computer device auto-pause): GPS jitter during the no-sample
	//      portion adds another 3–5 m drift between the last gap sample
	//      and cur.startIdx.
	// cycling head-unit ride 2/3 calibrated case: prev.endIdx (12:03:13) vs
	// cur.startIdx (12:06:43) sit 14.2 m apart — every gap sample stays
	// ≤ 10 m from the anchor (cableHoldSampleDriftM still 10), so the per-
	// sample drift gate keeps a true mid-station walk (rider crosses ≥ 30 m
	// to the next lift's boarding line, drift > 15 m within the gap) from
	// sneaking through. 15 m is safely below adjacent-lift platform
	// distances in the corpus (L03→L04 ≈ 30 m, FL-1 multi-A→B
	// ≈ 165 m, L09↔L10b ≈ 36 m).
	const cableHoldEndDriftM = 15.0
	const cableHoldSampleDriftM = 10.0
	out := make([]rideWithIdx, 0, len(in))
	out = append(out, in[0])
	for i := 1; i < len(in); i++ {
		cur := in[i]
		prev := out[len(out)-1]
		if prev.ride.Confidence == "bidir" || cur.ride.Confidence == "bidir" {
			out = append(out, cur)
			continue
		}
		gap := cur.ride.StartedAt.Sub(prev.ride.EndedAt).Seconds()
		if gap < 0 {
			out = append(out, cur)
			continue
		}
		pe, cs := rows[prev.endIdx], rows[cur.startIdx]
		if pe.Lat == nil || pe.Lng == nil || cs.Lat == nil || cs.Lng == nil {
			out = append(out, cur)
			continue
		}
		dist := Haversine(*pe.Lat, *pe.Lng, *cs.Lat, *cs.Lng)
		// Three acceptance tiers:
		//   standard merge: gap ≤20 s, dist ≤25 m — covers pylon-stop and
		//     recording-glitch splits in continuous streams.
		//   cable-hold continuous-stream: gap ≤240 s, every sample inside
		//     the gap stays within 10 m of the prev-end coord (cabin pinned
		//     in place by the cable). Wrist-device ride 9/10.
		//   cable-hold smart-recording: gap ≤240 s, no samples in the gap
		//     (cycling-computer device smart-record drops points while stationary), endpoint
		//     distance ≤25 m to allow for trim-induced cable-decel/accel
		//     offset. Cycling head-unit ride 2/3 (14 m endpoint offset across a
		//     203 s no-sample gap).
		gapHasSamples := cur.startIdx > prev.endIdx+1
		// gpsFrozenGapS / gpsFrozenSampleDriftM / gpsFrozenSampleSpeedMs:
		// the GPS-frozen cable-traverse tier admits a fourth merge case
		// where the recording reports a "stuck" GPS for tens of seconds
		// (every sample pinned within 5 m of the prev-end fix and v=0)
		// while the cable physically keeps moving the rider — the
		// resume-sample lands well past the cable-hold's ≤15 m endpoint
		// distance because the cabin advanced during the freeze. The
		// post-freeze jump must be consistent with prev's cable speed
		// and altitude rate within ±50 % to refuse a true mid-station
		// walk (which would step out of the cable line and fail the
		// jump-consistency check). Calibrated against the SyntheticCableTraverse
		// activity 12:27:24–12:28:14 freeze (49 s of v=0 with prev-cable
		// speed 1.96 m/s × 54 s = 105.8 m expected ↔ measured 100 m, alt
		// rate 0.62 m/s × 54 s = 33.5 m expected ↔ measured 32 m).
		const gpsFrozenGapS = 120.0
		const gpsFrozenSampleDriftM = 5.0
		// Frozen-sample speed cap follows the same stop floor the
		// forward-extend uses (MinSpeedMs). The first in-gap sample
		// often still carries a sub-floor decel reading (e.g. 0.65 m/s
		// when v cycles 0.7→0.0) before the GPS truly freezes; pinning
		// the cap to MinSpeedMs keeps that decel ramp inside the
		// frozen-window without admitting samples that are clearly
		// moving.
		gpsFrozenSampleSpeedMs := cfg.MinSpeedMs
		switch {
		case gap <= maxGapS && dist <= maxPosDistM:
			// standard merge — keep going
		case gap <= cableHoldGapS && gapHasSamples && dist <= cableHoldEndDriftM:
			anchorLat, anchorLng := *pe.Lat, *pe.Lng
			holdOK := true
			for k := prev.endIdx + 1; k < cur.startIdx; k++ {
				if rows[k].Lat == nil || rows[k].Lng == nil {
					continue
				}
				if Haversine(anchorLat, anchorLng, *rows[k].Lat, *rows[k].Lng) > cableHoldSampleDriftM {
					holdOK = false
					break
				}
			}
			if !holdOK {
				out = append(out, cur)
				continue
			}
		case gap <= cableHoldGapS && !gapHasSamples && dist <= maxPosDistM:
			// smart-recording cable-hold — no samples to verify drift, but
			// the SmartRecMaxGapS-tripped gap with endpoints within one
			// cabin-length is the calibrated signature. The 240 s ceiling
			// still excludes a true mid-station walk (rider would walk
			// 30+m to the next lift's boarding line, dist > 25 m).
		case gap <= gpsFrozenGapS && gapHasSamples && dist > cableHoldEndDriftM &&
			isGPSFrozenCableTraverse(rows, prev, cur, gap, dist,
				gpsFrozenSampleDriftM, gpsFrozenSampleSpeedMs):
			// gps-frozen cable-traverse — handled inline because the
			// in-gap frozen samples (49 × v=0 in the calibrated case)
			// would push mergedStats.computeStats's chunked-speed CV
			// well above MaxSpeedCV and mean-speed below MinSpeedMs,
			// making the common mergedStats validateRide tail reject a
			// physically valid merge. prev and cur each already passed
			// validateRide; isGPSFrozenCableTraverse confirmed the gap
			// is a recording pause. Sum the per-leg asc/desc/distance
			// (frozen samples contribute zero to all three) rather
			// than recompute over the contaminated merged window.
			prevAsc := prev.ride.AscentM > prev.ride.DescentM
			curAsc := cur.ride.AscentM > cur.ride.DescentM
			if prevAsc != curAsc {
				out = append(out, cur)
				continue
			}
			dprintf("MERGE-FROZEN gap=%.1fs dist=%.1fm prev=%s..%s cur=%s..%s\n",
				gap, dist,
				prev.ride.StartedAt.Format("15:04:05"), prev.ride.EndedAt.Format("15:04:05"),
				cur.ride.StartedAt.Format("15:04:05"), cur.ride.EndedAt.Format("15:04:05"))
			out[len(out)-1] = rideWithIdx{
				ride: LiftRide{
					StartedAt:  prev.ride.StartedAt,
					EndedAt:    cur.ride.EndedAt,
					DurationS:  int(cur.ride.EndedAt.Sub(prev.ride.StartedAt).Seconds()),
					AscentM:    prev.ride.AscentM + cur.ride.AscentM,
					DescentM:   prev.ride.DescentM + cur.ride.DescentM,
					DistanceM:  prev.ride.DistanceM + cur.ride.DistanceM,
					Confidence: prev.ride.Confidence,
				},
				startIdx: prev.startIdx,
				endIdx:   cur.endIdx,
			}
			continue
		default:
			out = append(out, cur)
			continue
		}
		prevAsc := prev.ride.AscentM > prev.ride.DescentM
		curAsc := cur.ride.AscentM > cur.ride.DescentM
		if prevAsc != curAsc {
			out = append(out, cur)
			continue
		}
		mergedStats := computeStats(rows, prev.startIdx, cur.endIdx, cfg)
		if !validateRide(mergedStats, prev.ride.Confidence, cfg) {
			out = append(out, cur)
			continue
		}
		dprintf("MERGE rides gap=%.1fs dist=%.1fm prev=%s..%s cur=%s..%s\n",
			gap, dist,
			prev.ride.StartedAt.Format("15:04:05"), prev.ride.EndedAt.Format("15:04:05"),
			cur.ride.StartedAt.Format("15:04:05"), cur.ride.EndedAt.Format("15:04:05"))
		out[len(out)-1] = rideWithIdx{
			ride: LiftRide{
				StartedAt:  prev.ride.StartedAt,
				EndedAt:    cur.ride.EndedAt,
				DurationS:  int(cur.ride.EndedAt.Sub(prev.ride.StartedAt).Seconds()),
				AscentM:    mergedStats.altPosDelta,
				DescentM:   mergedStats.altNegDelta,
				DistanceM:  mergedStats.cumDist,
				Confidence: prev.ride.Confidence,
			},
			startIdx: prev.startIdx,
			endIdx:   cur.endIdx,
		}
	}
	return out
}

// isGPSFrozenCableTraverse reports whether the gap between prev and cur
// matches the "stuck GPS, cable still moving" signature: every in-gap
// sample is pinned within frozenDriftM of the prev-end coord with an
// effective speed at most frozenSpeedMs, the prev-end ↔ cur-start
// horizontal jump matches prev's cable speed × gap within ±50 %, and
// the altitude jump matches prev's altitude rate × gap within ±50 %.
// The tolerances absorb cable-resume GPS jitter without admitting a
// true mid-station walk (whose start would land at an adjacent lift's
// boarding line, well off the prev-cable trajectory).
func isGPSFrozenCableTraverse(rows []StreamPoint, prev, cur rideWithIdx, gap, endDist, frozenDriftM, frozenSpeedMs float64) bool {
	if prev.ride.DurationS <= 0 || gap <= 0 {
		dprintf("FROZEN reject: prev.dur=%d gap=%.1f\n", prev.ride.DurationS, gap)
		return false
	}
	pe, cs := rows[prev.endIdx], rows[cur.startIdx]
	if pe.Lat == nil || pe.Lng == nil || cs.Lat == nil || cs.Lng == nil {
		dprintf("FROZEN reject: missing latlng on prev/cur boundary\n")
		return false
	}
	if pe.AltitudeM == nil || cs.AltitudeM == nil {
		dprintf("FROZEN reject: missing alt on prev/cur boundary\n")
		return false
	}
	// Walk the gap with two phases against a *floating* anchor — the
	// in-gap freeze does not necessarily snap to the prev.endIdx GPS
	// fix; the trim chain often leaves prev.endIdx 1–4 samples earlier
	// than the actual frozen point, so the cable-decel between
	// prev.endIdx and the freeze anchor drifts a few metres further.
	// Phase one is leading-decel: every sample whose speed is still
	// above frozenSpeedMs (the cable is winding down) is tolerated up
	// to maxLeadingDecelSamples to absorb that decel ramp. Phase two
	// starts at the first sample whose speed has fallen ≤ frozenSpeedMs
	// — its position becomes the cluster-anchor. From that anchor every
	// remaining in-gap sample must stay within frozenDriftM AND keep
	// speed ≤ frozenSpeedMs, otherwise the merge is rejected (we cannot
	// have a re-moving sub-block followed by another freeze). The
	// frozen-cluster duration must cover at least minFrozenS seconds.
	const maxLeadingDecelSamples = 10
	const minFrozenS = 20.0
	leadingDecel := 0
	firstFrozen := -1
	lastFrozen := -1
	clusterLat, clusterLng := 0.0, 0.0
	for k := prev.endIdx + 1; k < cur.startIdx; k++ {
		s := rows[k]
		if s.Lat == nil || s.Lng == nil {
			dprintf("FROZEN reject: missing latlng at gap k=%d t=%s\n", k, s.Time.Format("15:04:05"))
			return false
		}
		spd := 0.0
		if s.SpeedMs != nil {
			spd = *s.SpeedMs
		}
		if firstFrozen < 0 {
			// Phase 1: looking for the first frozen sample.
			if spd <= frozenSpeedMs {
				firstFrozen = k
				lastFrozen = k
				clusterLat, clusterLng = *s.Lat, *s.Lng
				continue
			}
			leadingDecel++
			if leadingDecel > maxLeadingDecelSamples {
				dprintf("FROZEN reject: leading-decel count=%d > %d at gap k=%d t=%s spd=%.2f\n",
					leadingDecel, maxLeadingDecelSamples, k, s.Time.Format("15:04:05"), spd)
				return false
			}
			continue
		}
		// Phase 2: must stay anchored.
		d := Haversine(clusterLat, clusterLng, *s.Lat, *s.Lng)
		if d > frozenDriftM || spd > frozenSpeedMs {
			dprintf("FROZEN reject: cluster broken at gap k=%d t=%s drift=%.1f spd=%.2f\n",
				k, s.Time.Format("15:04:05"), d, spd)
			return false
		}
		lastFrozen = k
	}
	if firstFrozen < 0 {
		dprintf("FROZEN reject: no frozen sample in gap\n")
		return false
	}
	frozenDur := rows[lastFrozen].Time.Sub(rows[firstFrozen].Time).Seconds()
	if frozenDur < minFrozenS {
		dprintf("FROZEN reject: frozenDur=%.1fs < %.1fs (gap too short to be a recording pause)\n",
			frozenDur, minFrozenS)
		return false
	}
	prevDur := float64(prev.ride.DurationS)
	prevSpeed := prev.ride.DistanceM / prevDur
	var prevAltRate float64
	if prev.ride.AscentM > prev.ride.DescentM {
		prevAltRate = prev.ride.AscentM / prevDur
	} else {
		prevAltRate = -prev.ride.DescentM / prevDur
	}
	expectedDist := prevSpeed * gap
	expectedAlt := prevAltRate * gap
	const tolFactor = 0.5
	// Distance and altitude tolerances both scale with the expected
	// jump (with a 1 m floor so a near-zero expected value still admits
	// minor GPS resume jitter).
	if math.Abs(endDist-expectedDist) > tolFactor*math.Max(expectedDist, 1) {
		dprintf("FROZEN reject: dist=%.1f vs expected=%.1f tol=%.1f\n", endDist, expectedDist, tolFactor*math.Max(expectedDist, 1))
		return false
	}
	altJump := *cs.AltitudeM - *pe.AltitudeM
	if math.Abs(altJump-expectedAlt) > tolFactor*math.Max(math.Abs(expectedAlt), 1) {
		dprintf("FROZEN reject: altJump=%.1f vs expected=%.1f tol=%.1f\n", altJump, expectedAlt, tolFactor*math.Max(math.Abs(expectedAlt), 1))
		return false
	}
	dprintf("FROZEN accept: gap=%.1fs endDist=%.1fm expectedDist=%.1fm altJump=%.1fm expectedAlt=%.1fm\n",
		gap, endDist, expectedDist, altJump, expectedAlt)
	return true
}
