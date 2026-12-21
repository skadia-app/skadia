package lifts

import (
	"math"
	"time"
)

// trimTrailingDisembarkDiscontinuity searches the last 3 minutes of the ride
// for the altitude-rate step that marks lift-end-to-disembark. Slides pos
// backward in 10 s steps; at each pos compares 30 s tail vs preceding 60 s
// mid window. When mid is firmly in lift band (≥ 0.30 m/s) AND tail collapses
// to ≤ 25 % of mid, the disembark step is at midEnd — single trim, return.
// midAltRateFloor must be lower than typical cable speeds so we find the
// step even on slow drag-lifts; tailRatioMax stays well below 0.5 so a
// genuine cabin-brake (0.5 m/s tail vs 1.0 m/s mid → ratio 0.50) is kept.
func trimTrailingDisembarkDiscontinuity(rows []StreamPoint, start, end int, kind string) int {
	if kind == "bidir" {
		return end
	}
	const midWindowS = 60.0
	const tailWindowS = 30.0
	const stepS = 10.0
	const maxScanBackS = 180.0   // s; never scan more than 3 min from initial end
	const midAltRateFloor = 0.30 // m/s; must be clearly on-cable (lift floor is 0.10 m/s; 0.30 is safely above noise from walking post-disembark)
	const tailRatioMax = 0.25    // tail/mid ratio below which the tail counts as disembarked; 0.25 keeps genuine braking zones (cabin-brake ≈ 0.50) intact
	scanLimitT := rows[end].Time.Add(-time.Duration(maxScanBackS) * time.Second)
	pos := end
	for pos > start+30 {
		if rows[pos].Time.Before(scanLimitT) {
			return pos
		}
		tailEndT := rows[pos].Time
		tailStartT := tailEndT.Add(-time.Duration(tailWindowS) * time.Second)
		midEndT := tailStartT
		midStartT := midEndT.Add(-time.Duration(midWindowS) * time.Second)
		if midStartT.Before(rows[start].Time) {
			return pos
		}
		findIdxAfter := func(t time.Time) int {
			for k := pos; k > start; k-- {
				if rows[k].Time.Before(t) {
					return k + 1
				}
			}
			return start
		}
		tailStart := findIdxAfter(tailStartT)
		midStart := findIdxAfter(midStartT)
		midEnd := findIdxAfter(midEndT) - 1
		if midEnd < midStart || tailStart > pos {
			return pos
		}
		midRate := altitudeRate(rows, midStart, midEnd)
		tailRate := altitudeRate(rows, tailStart, pos)
		// Discontinuity criterion: clear lift mid AND tail collapse.
		if midRate >= midAltRateFloor && tailRate < tailRatioMax*midRate {
			dprintf("TAIL-DISC mid=%.3f tail=%.3f ratio=%.2f trim pos %d->%d\n",
				midRate, tailRate, tailRate/midRate, pos, midEnd)
			return midEnd
		}
		// Either mid not yet at lift level (whole window post-disembark) or
		// tail still lift-like (haven't reached the step). Peel back 10 s
		// and retry. Never returns "ride extended" — only same or shorter.
		cutBackT := rows[pos].Time.Add(-time.Duration(stepS) * time.Second)
		newPos := pos
		for k := pos - 1; k > start; k-- {
			if !rows[k].Time.After(cutBackT) {
				newPos = k
				break
			}
		}
		if newPos >= pos {
			return pos
		}
		pos = newPos
	}
	return pos
}

// trimTrailingLowGradient walks end backward in 10 s steps while the trailing
// 60 s window's vertical-to-horizontal speed ratio stays under
// 0.5 × cfg.MinGradient OR its altRate stays under altRateFloor.
// Distinguishes a real lift's steady climb from a disembark-zone schuss /
// skating push / bergstation walk-around.
//
// altRateFloor is adaptive: max(absoluteFloor, 0.5 × ride-altRate). Slow
// chairlifts (slow-cable bikepark case Bahn 2: ride altRate ≈ 0.19 m/s; tail when on
// cable still ≈ 0.15 m/s) need a lower floor than fast gondolas (altRate
// ≥ 0.5 m/s). Anchoring to half the ride-altRate keeps the floor below
// the natural cable rate — the trim then only fires once the tail collapses
// to clearly-not-on-cable rates (bergstation walking ≈ 0.0 m/s, schuss off
// disembark ≈ 0.05 m/s). Absolute floor 0.05 m/s prevents the gate from
// vanishing on edge-case low-altRate rides.
func trimTrailingLowGradient(rows []StreamPoint, start, end int, kind string, cfg DetectorConfig) int {
	if kind == "bidir" {
		return end
	}
	const tailWindowS = 60.0 // s; long enough to span cable-decel (15–30 s) plus walk-off (10–30 s) as a unit
	const stepS = 10.0       // s; step aligns with chunkedSpeeds boundaries
	gradFloor := 0.5 * cfg.MinGradient
	// Compute the candidate's overall altRate so the floor scales with the
	// natural lift class. altDelta uses end-start direction-agnostic absolute.
	rideDur := rows[end].Time.Sub(rows[start].Time).Seconds()
	rideAltRate := 0.0
	if rideDur > 0 && rows[start].AltitudeM != nil && rows[end].AltitudeM != nil {
		rideAltRate = math.Abs(*rows[end].AltitudeM-*rows[start].AltitudeM) / rideDur
	}
	pos := end
	for pos > start+10 {
		cutoffT := rows[pos].Time.Add(-time.Duration(tailWindowS) * time.Second)
		if cutoffT.Before(rows[start].Time) {
			return pos
		}
		tailStart := -1
		for k := pos; k > start; k-- {
			if rows[k].Time.Before(cutoffT) {
				tailStart = k + 1
				break
			}
		}
		if tailStart < 0 || tailStart >= pos-2 {
			return pos
		}
		tailDur := rows[pos].Time.Sub(rows[tailStart].Time).Seconds()
		if tailDur < 30 {
			return pos
		}
		var firstAlt, lastAlt *float64
		for k := tailStart; k <= pos; k++ {
			if rows[k].AltitudeM == nil {
				continue
			}
			if firstAlt == nil {
				v := *rows[k].AltitudeM
				firstAlt = &v
			}
			v := *rows[k].AltitudeM
			lastAlt = &v
		}
		if firstAlt == nil || lastAlt == nil {
			return pos
		}
		altRate := math.Abs(*lastAlt-*firstAlt) / tailDur
		var sumSpd, cntSpd float64
		for k := tailStart; k <= pos; k++ {
			if spd, ok := effectiveSpeedCfg(rows, k, cfg); ok {
				sumSpd += spd
				cntSpd++
			}
		}
		if cntSpd < 5 {
			return pos
		}
		meanSpd := sumSpd / cntSpd
		if meanSpd < 0.001 {
			return pos
		}
		gradient := altRate / meanSpd
		// Two-strikes trim: ride continues only if BOTH gradient AND altitude
		// rate clear the lift floor. Floor scales with rideAltRate (slow
		// chairlifts run terminal cable at ~0.15 m/s — fixed 0.15 absolute
		// over-trims them). Absolute floor 0.05 keeps the gate active for
		// edge-case low-altRate rides where 0.5 × rideAltRate falls below
		// disembark schuss (~0.05–0.10 m/s). Upper cap 0.20 prevents over-
		// trimming the cable-decel zone of fast lifts: at the bergstation a
		// gondola/aerial-tramway brakes from cruise to ~0 m/s over the last
		// 60 s, dropping tail altRate to 0.25–0.30 m/s while still on the
		// cable. Smartphone GPX ride 7 calibrated case: cable run alt 1247 →
		// 1923 over 9 min (rideAltRate 1.26 m/s) but the last 60 s only
		// rises 16 m (0.27 m/s) approaching L06a — without the cap the floor
		// sits at 0.63 and trims 51 s of real cable. Above 0.20 the gate
		// stops triggering on cable-decel; walk-off still falls below
		// (alt-flat at the cable terminal yields altRate ≈ 0).
		altRateFloor := 0.5 * rideAltRate
		if altRateFloor > 0.20 {
			altRateFloor = 0.20
		}
		if altRateFloor < 0.05 {
			altRateFloor = 0.05
		}
		if gradient >= gradFloor && altRate >= altRateFloor {
			return pos
		}
		// Cable-continuation bypass: a multi-section gondola (multi-section case
		// "Arena Express" Tal→Mid1→Mid2→Berg) holds a quasi-horizontal cable
		// segment for 60–120 s mid-ride, dropping tail altRate to 0.03–0.10
		// m/s while the cabin still glides on the cable. The two-strikes
		// gate then peels back through that segment until it meets the
		// preceding steep phase. Geometric signature distinguishes mid-cable
		// from a true bergstation/disembark tail:
		//   - sinuosity stays at 1.00–1.02 (pylon-straight cable line); a
		//     walk-around / disembark-schuss/skating departure produces
		//     ≥ 1.05 within 60 s.
		//   - speed CV stays low. Cable cruise is steady within the 60 s
		//     window even when the cable itself decelerates for boarding
		//     turbulence; walk-off collapses speed to walking pace and the
		//     cable-decel into bergstation halt drops speed across the
		//     window. CV ≤ 0.05 retains both classic gondolas and slow
		//     chairlifts (slow-cable bikepark case Bahn 2 cable cruise CV ≈ 0.03).
		// Both gates must pass — sinuosity alone misses linear walk-offs
		// and CV alone misses slow walks on the cable line.
		tailSinOK := false
		if rows[tailStart].Lat != nil && rows[tailStart].Lng != nil &&
			rows[pos].Lat != nil && rows[pos].Lng != nil {
			cumDist := 0.0
			for k := tailStart + 1; k <= pos; k++ {
				if rows[k-1].Lat == nil || rows[k-1].Lng == nil ||
					rows[k].Lat == nil || rows[k].Lng == nil {
					continue
				}
				cumDist += Haversine(*rows[k-1].Lat, *rows[k-1].Lng, *rows[k].Lat, *rows[k].Lng)
			}
			straight := Haversine(*rows[tailStart].Lat, *rows[tailStart].Lng, *rows[pos].Lat, *rows[pos].Lng)
			if straight > 1.0 && cumDist/straight <= 1.02 {
				tailSinOK = true
			}
		}
		if tailSinOK {
			var sumSqDev float64
			for k := tailStart; k <= pos; k++ {
				if spd, ok := effectiveSpeedCfg(rows, k, cfg); ok {
					d := spd - meanSpd
					sumSqDev += d * d
				}
			}
			cv := math.Sqrt(sumSqDev/cntSpd) / meanSpd
			if cv <= 0.05 {
				dprintf("TAIL-GRAD bypass cable-cont sin≈cable cv=%.3f tail=[%d..%d] pos=%d\n",
					cv, tailStart, pos, pos)
				return pos
			}
		}
		cutBackT := rows[pos].Time.Add(-time.Duration(stepS) * time.Second)
		newPos := pos
		for k := pos - 1; k > start; k-- {
			if !rows[k].Time.After(cutBackT) {
				newPos = k
				break
			}
		}
		if newPos >= pos {
			return pos
		}
		dprintf("TAIL-GRAD trim grad=%.3f<floor=%.3f tail=[%d..%d] pos %d->%d\n",
			gradient, gradFloor, tailStart, pos, pos, newPos)
		pos = newPos
	}
	return pos
}

// trimTrailingHighSinuosity walks the end backward in 10 s steps while the
// trailing 30 s window's sinuosity stays above sinTrimThresh. Stops when
// either the tail is straight again, or the window can no longer be measured
// (start of the ride approached). Skips bidir kinds because bidir lifts have
// per-loop sinuosity gating in extendCandidate.
//
// sinTrimThresh = 1.10: the bergstation-arrival walk-around (rider stepping
// off, circling 5–10 m to clear the lift exit) adds 10–30 curving samples
// that push the trailing 30 s sinuosity to 1.08–1.12. With the old 1.20 cap
// these samples leaked past the trim and pushed final ws.sinuosity above
// MaxSinuosity=1.08 — slow-cable bikepark case ride[05] @ 12:27:54 and ride[13] @ 14:53:12
// failed validateRide on sin=1.09. 1.10 strips the walking samples without
// false-trimming chairlifts whose cable curves slightly (Bahn 1 mid-cable
// sin = 1.005, well clear).
func trimTrailingHighSinuosity(rows []StreamPoint, start, end int, kind string) int {
	if kind == "bidir" {
		return end
	}
	const tailWindowS = 30.0
	const stepS = 10.0
	const sinTrimThresh = 1.10
	pos := end
	for pos > start+5 {
		cutoffT := rows[pos].Time.Add(-time.Duration(tailWindowS) * time.Second)
		if cutoffT.Before(rows[start].Time) {
			return pos
		}
		tailStart := -1
		for k := pos; k > start; k-- {
			if rows[k].Time.Before(cutoffT) {
				tailStart = k + 1
				break
			}
		}
		if tailStart < 0 || tailStart >= pos-2 {
			return pos
		}
		sin := windowSinuosity(rows, tailStart, pos)
		if sin <= sinTrimThresh {
			return pos
		}
		cutBackT := rows[pos].Time.Add(-time.Duration(stepS) * time.Second)
		newPos := pos
		for k := pos - 1; k > start; k-- {
			if !rows[k].Time.After(cutBackT) {
				newPos = k
				break
			}
		}
		if newPos >= pos {
			return pos
		}
		dprintf("TAIL-SIN trim sin=%.3f tail=[%d..%d] pos %d->%d\n", sin, tailStart, pos, pos, newPos)
		pos = newPos
	}
	return pos
}

// trimTrailingChunks walks chunkedSpeeds([start,end], 10s) from the back and
// drops trailing chunks whose mean speed < 0.5 × median(chunk-speeds). Returns
// the index of the last sample inside the kept chunks. Conservative guards:
// only trims when at least 6 chunks remain (so the median is meaningful) and
// when the trim doesn't shrink below 6 chunks.
// trimTrailingLowSpeedSamples walks end backward sample-by-sample while the
// effective speed at end is below MinSpeedMs. Used as the alternative to
// trimTrailingChunks for fast-lift stop-indicator endings: the cable's decel
// zone (samples with speed ≥ MinSpeedMs but below cruise) stays in the ride,
// while the truly stationary tail (speed < MinSpeedMs at the bergstation
// arrival) gets peeled off. Conservative — never removes more than ~5 samples
// in practice because BREAK disembark fires on the FIRST low-speed sample.
func trimTrailingLowSpeedSamples(rows []StreamPoint, start, end int, cfg DetectorConfig) int {
	for end > start+1 {
		spd, ok := effectiveSpeedCfg(rows, end, cfg)
		if !ok || spd >= cfg.MinSpeedMs {
			return end
		}
		end--
	}
	return end
}

// trimTrailingAltPlateau walks end backward sample-by-sample while the
// trailing 5 s altitude rate at end is essentially flat (< 0.15 m/s)
// AND every sample in that window kept moving at cable-cruise speed.
// Used after trimTrailingLowSpeedSamples for fast-lift stop-indicator
// endings to catch walk-off zones where the rider walks 10–35 m past the
// cable terminal at 1–3 m/s.
//
// Two gates, both required:
//  1. alt-rate < 0.15 m/s — well below fast-lift cable cruise (0.30+) and
//     below the natural cable-decel slope (0.20–0.40 m/s on alpine ski-resort case-class
//     gondolas the trim must preserve).
//  2. min speed in window ≥ 3.0 m/s — fast-lift cable cruise sits at
//     3.5–9 m/s and stays steady through pylon transitions / mid-cable
//     horizontal sections (multi-section case 1 multi-A 08:50:49–08:51:00: alt-rate
//     0.05 m/s while every sample holds 4.85–4.95 m/s — that is mid-cable,
//     NOT walk-off). A bergstation walk-off always contains at least one
//     sub-3 m/s sample: pure walking (multi-resort case r9: min 0.69 m/s) or the
//     bar-release jump-and-slide pattern of surface lifts (calibration class:
//     min 2.45 m/s while the rider accelerates off the bar). Using the
//     window minimum (not mean) is what discriminates those cases — the
//     mean of the slide pattern climbs back above 3 m/s once the rider
//     gains glide momentum, but the entry samples never do.
//
// The fast-lift branch (rideAltRate ≥ 0.30) is the only caller, so the 3 m/s
// floor sits comfortably above the slowest infrastructure that hits this
// path; drag-lifts and slow chairs route through trimTrailingChunks instead.
//
// Bounded by MinDurationS so a heavily over-trimmed window does not
// invalidate the ride downstream.
func trimTrailingAltPlateau(rows []StreamPoint, start, end int) int {
	const windowS = 5.0
	const flatRateMs = 0.15
	const cableSpeedFloorMs = 3.0
	const minRideDurS = 60.0
	startT := rows[start].Time
	for end > start+5 {
		if rows[end].AltitudeM == nil {
			return end
		}
		cutoffT := rows[end].Time.Add(-time.Duration(windowS * float64(time.Second)))
		if cutoffT.Before(startT) {
			return end
		}
		ref := -1
		for k := end - 1; k > start; k-- {
			if !rows[k].Time.After(cutoffT) {
				ref = k
				break
			}
		}
		if ref < 0 || rows[ref].AltitudeM == nil {
			return end
		}
		dur := rows[end].Time.Sub(rows[ref].Time).Seconds()
		// Sampling-gap guard: if the 5 s window only covers a fraction of
		// the expected duration (e.g. smart-recording gap, FIT 1 Hz vs
		// stationary), the rate becomes noisy. Require at least 3.5 s.
		if dur < 3.5 {
			return end
		}
		rate := (*rows[end].AltitudeM - *rows[ref].AltitudeM) / dur
		if rate >= flatRateMs {
			return end
		}
		// Cable-cruise discriminator: if EVERY sample in the window held
		// cable-cruise speed, the alt-flat is a mid-cable horizontal section,
		// not a bergstation walk-off. The window is small (≈5 s, 5–6 samples
		// at 1 Hz). Nil speed samples are skipped (medium-confidence rides
		// without sensor speed); if the window has no usable speed at all,
		// fall through to the original alt-only behaviour.
		speedSeen := false
		speedMin := math.Inf(1)
		for k := ref; k <= end; k++ {
			if rows[k].SpeedMs != nil {
				speedSeen = true
				if *rows[k].SpeedMs < speedMin {
					speedMin = *rows[k].SpeedMs
				}
			}
		}
		if speedSeen && speedMin >= cableSpeedFloorMs {
			return end
		}
		// Stop when peeling another sample would shrink the ride below
		// MinDurationS. Cheaper than trial-trim-then-validateRide.
		if rows[end-1].Time.Sub(startT).Seconds() < minRideDurS {
			return end
		}
		end--
	}
	return end
}

func trimTrailingChunks(rows []StreamPoint, start, end int) int {
	const chunkSecs = 10.0 // s; matches computeStats chunk size — trims at the same granularity used for CV
	chunks, _ := chunkedSpeeds(rows, start, end, chunkSecs)
	if len(chunks) < 6 {
		return end
	}
	med := median(chunks)
	if med <= 0 {
		return end
	}
	threshold := 0.5 * med
	keep := len(chunks)
	for keep > 0 && chunks[keep-1] < threshold {
		keep--
	}
	if keep == len(chunks) || keep < 6 {
		return end
	}
	cutoffTime := rows[start].Time.Add(time.Duration(keep*int(chunkSecs)) * time.Second)
	for k := end; k > start; k-- {
		if !rows[k].Time.After(cutoffTime) {
			return k
		}
	}
	return end
}
