package lifts

import (
	"math"
	"time"
)

// findTrailApproachStopAnchor handles lift candidates that begin on a
// straight rolling approach after a fast downhill segment. The initial 30 s
// window can look lift-like, but the station boundary is the first sustained
// stop after that approach.
func findTrailApproachStopAnchor(rows []StreamPoint, start, end int, kind string, cfg DetectorConfig) int {
	if kind != "high" && kind != "medium" {
		return start
	}
	if start <= 0 || end <= start {
		return start
	}
	if !hasFastDescentBefore(rows, start, cfg) {
		return start
	}
	anchor := firstSustainedStopAfter(rows, start, end, cfg)
	if anchor <= start {
		return start
	}
	return anchor
}

func hasFastDescentBefore(rows []StreamPoint, start int, cfg DetectorConfig) bool {
	// lookbackS: 2 min covers a full fast-MTB descent run from bergstation to talstation before queuing.
	const lookbackS = 120.0
	// fastSpeedMs: 8 m/s — MTB descents and fast skiers; cable cars never reach this in descent.
	const fastSpeedMs = 8.0
	// minDropM: same as peakDropThreshM — requires the descent to be substantial (not GPS jitter).
	const minDropM = 12.0
	cutoff := rows[start].Time.Add(-time.Duration(lookbackS) * time.Second)
	lo := start
	for lo > 0 && !rows[lo-1].Time.Before(cutoff) {
		lo--
	}
	if lo >= start {
		return false
	}
	maxAlt := math.NaN()
	maxDrop := 0.0
	maxSpeed := 0.0
	for k := lo; k < start; k++ {
		if spd, ok := effectiveSpeedCfg(rows, k, cfg); ok && spd > maxSpeed {
			maxSpeed = spd
		}
		if rows[k].AltitudeM == nil {
			continue
		}
		alt := *rows[k].AltitudeM
		if math.IsNaN(maxAlt) || alt > maxAlt {
			maxAlt = alt
			continue
		}
		if drop := maxAlt - alt; drop > maxDrop {
			maxDrop = drop
		}
	}
	return maxSpeed >= fastSpeedMs && maxDrop >= minDropM
}

func firstSustainedStopAfter(rows []StreamPoint, start, end int, cfg DetectorConfig) int {
	// maxSearchS: 4 min search window — talstation boarding queues are typically resolved within this time.
	const maxSearchS = 240.0
	// stopSpeedMs: 1.0 m/s — slow walking pace; below this the rider is queuing at the gate.
	const stopSpeedMs = 1.0
	// stopDurS: 5 s sustained below stopSpeedMs confirms a genuine queue-stop vs a momentary GPS dip.
	const stopDurS = 5.0
	limit := rows[start].Time.Add(time.Duration(maxSearchS) * time.Second)
	stopStart := -1
	stopDur := 0.0
	for k := start + 1; k <= end && !rows[k].Time.After(limit); k++ {
		dt := rows[k].Time.Sub(rows[k-1].Time).Seconds()
		if dt <= 0 || dt > float64(cfg.SmartRecMaxGapS) {
			stopStart = -1
			stopDur = 0
			continue
		}
		spd, ok := effectiveSpeedCfg(rows, k, cfg)
		if !ok || spd > stopSpeedMs {
			stopStart = -1
			stopDur = 0
			continue
		}
		if stopStart < 0 {
			stopStart = k
		}
		stopDur += dt
		if stopDur >= stopDurS {
			return stopStart
		}
	}
	return start
}

func roadClimbBoundaryOK(rows []StreamPoint, start, boundaryStart, end int, kind string, cfg DetectorConfig) bool {
	if !cfg.RoadClimbBoundaryGuard {
		return true
	}
	if kind != "high" && kind != "medium" && kind != "bidir" {
		return true
	}
	if kind == "high" {
		st := computeStats(rows, start, end, cfg)
		if st.meanSpeed < 4.0 && st.sinuosity > 1.02 {
			dprintf("REJECT-BOARDING curved slow cycling climb mean=%.2f sin=%.3f start=%d end=%d\n",
				st.meanSpeed, st.sinuosity, start, end)
			return false
		}
	}
	// lookbackS: 75 s context before start — enough to detect a boarding-line stop without
	// reaching back into the previous lift ride (lift rides typically ≥ 60 s apart).
	const lookbackS = 75.0
	// minContextS: need at least 30 s of pre-ride data to say anything about the approach.
	const minContextS = 30.0
	// afterStartS: include samples up to 8 s after start to capture the cabin's first clear motion.
	const afterStartS = 8.0
	if start <= 0 || start >= len(rows) {
		return true
	}
	cutoff := rows[start].Time.Add(-time.Duration(lookbackS) * time.Second)
	lo := start
	for lo > 0 && !rows[lo-1].Time.Before(cutoff) {
		lo--
	}
	if rows[start].Time.Sub(rows[lo].Time).Seconds() < minContextS {
		return true
	}
	hi := start
	limit := rows[start].Time.Add(time.Duration(afterStartS) * time.Second)
	for hi+1 < len(rows) && !rows[hi+1].Time.After(limit) {
		hi++
	}
	if sustainedStopInRange(rows, lo, hi, cfg) {
		return roadClimbExitBoundaryOK(rows, end, cfg)
	}
	dprintf("REJECT-BOARDING no stop start=%d t=%s kind=%s context=%.0fs\n",
		start, rows[start].Time.Format("15:04:05"), kind, rows[start].Time.Sub(rows[lo].Time).Seconds())
	return false
}

func roadClimbExitBoundaryOK(rows []StreamPoint, end int, cfg DetectorConfig) bool {
	if end < 0 || end >= len(rows)-1 {
		return true
	}
	// lookaheadS / minContextS: mirror of roadClimbBoundaryOK's lookbackS/minContextS — 75 s is enough
	// to observe the post-ride departure signature without reaching into the next lift ride.
	const lookaheadS = 75.0
	const minContextS = 30.0
	// fastDepartureMs: 8 m/s — MTB / ski speed after disembarking signals the ride ended at a real bergstation.
	const fastDepartureMs = 8.0
	limit := rows[end].Time.Add(time.Duration(lookaheadS) * time.Second)
	hi := end
	for hi+1 < len(rows) && !rows[hi+1].Time.After(limit) {
		hi++
	}
	if rows[hi].Time.Sub(rows[end].Time).Seconds() < minContextS {
		return true
	}
	if sustainedStopInRange(rows, end, hi, cfg) {
		return true
	}
	if maxEffectiveSpeedInRange(rows, end+1, hi, cfg) >= fastDepartureMs {
		return true
	}
	dprintf("REJECT-BOARDING no exit cue end=%d t=%s context=%.0fs\n",
		end, rows[end].Time.Format("15:04:05"), rows[hi].Time.Sub(rows[end].Time).Seconds())
	return false
}

func sustainedStopInRange(rows []StreamPoint, lo, hi int, cfg DetectorConfig) bool {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(rows) {
		hi = len(rows) - 1
	}
	if hi <= lo {
		return false
	}
	const stopDurS = 5.0 // s; same as firstSustainedStopAfter — 5 s is the minimum to distinguish a queue from a GPS dip
	stopSpeedMs := cfg.BoundarySpeedDropMs
	if stopSpeedMs <= 0 {
		stopSpeedMs = 1.5
	}
	stopStart := -1
	stopDur := 0.0
	for k := lo + 1; k <= hi; k++ {
		dt := rows[k].Time.Sub(rows[k-1].Time).Seconds()
		if dt <= 0 || dt > float64(cfg.SmartRecMaxGapS) {
			stopStart = -1
			stopDur = 0
			continue
		}
		spd, ok := effectiveSpeedCfg(rows, k, cfg)
		if !ok || spd > stopSpeedMs {
			stopStart = -1
			stopDur = 0
			continue
		}
		if stopStart < 0 {
			stopStart = k
		}
		stopDur += dt
		if stopDur >= stopDurS {
			return true
		}
	}
	return false
}

func maxEffectiveSpeedInRange(rows []StreamPoint, lo, hi int, cfg DetectorConfig) float64 {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(rows) {
		hi = len(rows) - 1
	}
	maxSpeed := 0.0
	for k := lo; k <= hi; k++ {
		if spd, ok := effectiveSpeedCfg(rows, k, cfg); ok && spd > maxSpeed {
			maxSpeed = spd
		}
	}
	return maxSpeed
}

// trimLeadingLowGradient walks start forward in 10 s steps while the leading
// 30 s window's altitude rate sits markedly below the rest of the ride.
// Mirror of trimTrailingLowGradient for the boarding-phase boundary.
//
// Boarding plateaus (ski-resort gondola gate-shuffle, T-bar wait-line foot
// approach) tag 30–120 s of foot-pace movement (1–2 m/s, alt-rate 0.1–
// 0.3 m/s) onto the front of an otherwise valid lift window. The 30 s
// initial-classify window can satisfy the mean speed, CV, sinuosity, and
// gradient gates by chance, before cable lift-off. Trimming to the
// higher-gradient ride reduces the start offset from the station.
//
// Two-strikes gate (must trip both):
//   - leading 30 s alt-rate below leadAbsCapMs = 0.40 m/s — absolute
//     boarding-flat ceiling. Slow chairlifts cruise above this even at
//     start (slow-cable bikepark case Bahn 2 cable-cruise alt-rate ≈ 0.20 m/s — but the
//     SECOND gate spares it; see below).
//   - leading rate below 0.5 × rest-of-ride alt-rate — the relative
//     contrast that distinguishes a flat boarding plateau from a uniformly
//     low-gradient lift. A genuine 0.20 m/s slow lift has rest-rate ≈
//     0.20 too → ratio = 1.0, gate refuses to trim. boarding-plateau case rest-rate
//     1.05 m/s vs leading 0.27 → ratio 0.26 << 0.5, trim fires.
//
// Hard ceiling maxTotalTrimS = 120 s: longer than that the candidate is
// structurally suspect and the trailing-trim chain or validateRide should
// take over. Bidir kinds are skipped — bidir crosses both directions and
// has no clean boarding-vs-cable boundary in altRate.
func trimLeadingLowGradient(rows []StreamPoint, start, end int, kind string) int {
	if kind != "high" && kind != "medium" {
		return start
	}
	if end <= start {
		return start
	}
	const leadWindowS = 30.0      // s; matches buildInitialWindow width — one classify-window at a time
	const leadStepS = 10.0        // s; step ≈ one chunk so the trim aligns with chunkedSpeeds boundaries
	const leadAbsCapMs = 0.40     // m/s; boarding-plateau absolute ceiling — see function comment
	const leadRelativeRatio = 0.5 // lead/rest ratio — see function comment
	const maxTotalTrimS = 120.0   // s; hard ceiling — see function comment
	const minRestSecs = 60.0      // s; at least one classify-window worth of cable ride must remain
	pos := start
	elapsedTrim := 0.0
	for elapsedTrim < maxTotalTrimS {
		// Find leadEnd such that rows[leadEnd].Time - rows[pos].Time >=
		// leadWindowS. Bail out if the leading window can't be measured.
		leadEnd := pos
		for leadEnd < end && rows[leadEnd].Time.Sub(rows[pos].Time).Seconds() < leadWindowS {
			leadEnd++
		}
		if leadEnd >= end {
			return pos
		}
		// Need at least minRestSecs of rest-of-ride to compare against —
		// otherwise we'd be trimming on noise.
		if rows[end].Time.Sub(rows[leadEnd].Time).Seconds() < minRestSecs {
			return pos
		}
		var leadAltStart, leadAltEnd *float64
		for k := pos; k <= leadEnd; k++ {
			if rows[k].AltitudeM == nil {
				continue
			}
			if leadAltStart == nil {
				v := *rows[k].AltitudeM
				leadAltStart = &v
			}
			v := *rows[k].AltitudeM
			leadAltEnd = &v
		}
		if leadAltStart == nil || leadAltEnd == nil {
			return pos
		}
		leadDt := rows[leadEnd].Time.Sub(rows[pos].Time).Seconds()
		if leadDt <= 0 {
			return pos
		}
		leadRate := math.Abs(*leadAltEnd-*leadAltStart) / leadDt
		// Cable-cruise bypass: when the lead window's haversine mean speed
		// is clearly in cable-cruise band (≥2.5 m/s), the segment is not a
		// boarding plateau (those run at walking pace 0.5–1.5 m/s). A
		// horizontal cable section between pylons / through a station can
		// have low alt-rate while still moving at full cable speed —
		// trimming it discards the cable lift-off. Smartphone GPX ride[2] @
		// 10:06 calibrated case: lead 10:06:06–10:06:16 alt-rate 0.39 m/s
		// (would trip the abs cap), haversine speed 4.0 m/s — cable cruise
		// through L08-Tal pylon, must not trim.
		var leadDist float64
		for k := pos + 1; k <= leadEnd; k++ {
			if rows[k-1].Lat == nil || rows[k-1].Lng == nil ||
				rows[k].Lat == nil || rows[k].Lng == nil {
				continue
			}
			leadDist += Haversine(*rows[k-1].Lat, *rows[k-1].Lng, *rows[k].Lat, *rows[k].Lng)
		}
		if leadDist/leadDt >= 2.5 {
			return pos
		}
		var restAltStart, restAltEnd *float64
		for k := leadEnd; k <= end; k++ {
			if rows[k].AltitudeM == nil {
				continue
			}
			if restAltStart == nil {
				v := *rows[k].AltitudeM
				restAltStart = &v
			}
			v := *rows[k].AltitudeM
			restAltEnd = &v
		}
		if restAltStart == nil || restAltEnd == nil {
			return pos
		}
		restDt := rows[end].Time.Sub(rows[leadEnd].Time).Seconds()
		if restDt <= 0 {
			return pos
		}
		restRate := math.Abs(*restAltEnd-*restAltStart) / restDt
		if leadRate >= leadAbsCapMs {
			return pos
		}
		if restRate <= 0 || leadRate >= leadRelativeRatio*restRate {
			return pos
		}
		// Step forward by leadStepS — find the first sample whose time is
		// >= pos + leadStepS, capped at leadEnd.
		nextPos := pos + 1
		for nextPos < leadEnd && rows[nextPos].Time.Sub(rows[pos].Time).Seconds() < leadStepS {
			nextPos++
		}
		if nextPos == pos {
			return pos
		}
		dprintf("LEAD-GRAD trim leadRate=%.3f restRate=%.3f start %d->%d t=%s\n",
			leadRate, restRate, pos, nextPos, rows[nextPos].Time.Format("15:04:05"))
		elapsedTrim += rows[nextPos].Time.Sub(rows[pos].Time).Seconds()
		pos = nextPos
	}
	return pos
}
