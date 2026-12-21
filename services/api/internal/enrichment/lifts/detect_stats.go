package lifts

import (
	"math"
	"sort"
	"time"
)

// stats are the aggregate facts about a [start, end] window in the stream.
type stats struct {
	altPosDelta float64 // sum of positive per-pair altitude deltas
	altNegDelta float64 // sum of (positive-valued) negative per-pair altitude deltas
	altRateMs   float64 // (alt[end] - alt[start]) / duration  (signed)
	cumDist     float64 // path length (haversine sum)
	straight    float64 // start-to-end haversine
	sinuosity   float64 // cumDist / max(straight, 1)
	durationS   float64
	speeds      []float64
	speedsOK    bool
	meanSpeed   float64
	speedCV     float64 // trimmed
	altsOK      bool
}

func computeStats(rows []StreamPoint, start, end int, cfg DetectorConfig) stats {
	var s stats
	if end <= start || end >= len(rows) {
		return s
	}
	s.durationS = rows[end].Time.Sub(rows[start].Time).Seconds()

	// Altitude
	var firstAlt, lastAlt *float64
	prevAlt := math.NaN()
	altCount := 0
	for k := start; k <= end; k++ {
		if rows[k].AltitudeM == nil {
			continue
		}
		altCount++
		a := *rows[k].AltitudeM
		if firstAlt == nil {
			v := a
			firstAlt = &v
			prevAlt = a
			continue
		}
		v := a
		lastAlt = &v
		d := a - prevAlt
		if d > 0 {
			s.altPosDelta += d
		} else {
			s.altNegDelta += -d
		}
		prevAlt = a
	}
	if firstAlt != nil && lastAlt != nil && altCount >= 2 {
		s.altsOK = true
		s.altRateMs = (*lastAlt - *firstAlt) / math.Max(s.durationS, 1)
	}

	// Distance + sinuosity (haversine sum over geo-valid pairs; straight = first→last)
	var firstLat, firstLng, lastLat, lastLng *float64
	var prev *StreamPoint
	for k := start; k <= end; k++ {
		p := rows[k]
		if p.Lat == nil || p.Lng == nil {
			continue
		}
		if firstLat == nil {
			la, ln := *p.Lat, *p.Lng
			firstLat, firstLng = &la, &ln
		}
		la, ln := *p.Lat, *p.Lng
		lastLat, lastLng = &la, &ln
		if prev != nil {
			s.cumDist += Haversine(*prev.Lat, *prev.Lng, *p.Lat, *p.Lng)
		}
		pp := p
		prev = &pp
	}
	if firstLat != nil && lastLat != nil {
		s.straight = Haversine(*firstLat, *firstLng, *lastLat, *lastLng)
	}
	s.sinuosity = s.cumDist / math.Max(s.straight, 1)

	// Chunked speeds: split the window into ~10 s slices, compute mean speed
	// per slice from haversine distance ÷ slice duration. This naturally
	// smooths per-sample GPS noise (a chair-bound bike reads SpeedMs=0 yet
	// GPS shows steady motion) while still discriminating MTB descents
	// whose chunk-to-chunk speed varies as the rider brakes/accelerates.
	const chunkSecs = 10.0
	chunked, _ := chunkedSpeeds(rows, start, end, chunkSecs)
	if len(chunked) > 0 {
		s.speeds = chunked
		s.speedsOK = true
		s.meanSpeed = mean(chunked)
		// Speed dispersion via robust MAD (median absolute deviation
		// over median) instead of stddev/mean CV. Computed over the
		// "core" chunks — drop the first and last chunk when at least 6
		// chunks are present. The first chunk captures the boarding
		// acceleration (cabin going from 0 to 8 m/s in 10 s on a
		// aerial tramway), the last chunk the disembark deceleration. Both
		// are real-but-unrepresentative outliers; including them rejects
		// long but legitimate aerial tramways (calibrated aerial tramway 1, 240 s,
		// raw cv=0.148 vs core cv=0.05).
		//
		// On top of boundary-trimming, rank-trim the top+bottom 10% of
		// chunks once the boundary-trimmed window holds ≥ 10 chunks.
		// Smartphone-grade GPS introduces single-chunk spikes (smartphone GPX
		// mountain station case ride had a 4 m/s mid-window drop in an otherwise 7-8 m/s
		// lift) that alone pushed MAD/median from 0.040 to 0.054 and
		// rejected a real aerial tramway. The rank-trim defangs these without
		// relaxing the absolute MaxSpeedCV cap that protects against
		// MTB-pumptrack false positives.
		core := chunked
		if len(chunked) >= 6 {
			core = chunked[1 : len(chunked)-1]
			if len(core) >= 10 {
				sorted := append([]float64(nil), core...)
				sort.Float64s(sorted)
				trimN := int(math.Round(0.10 * float64(len(sorted))))
				if trimN > 0 {
					core = sorted[trimN : len(sorted)-trimN]
				}
			}
		}
		s.speedCV = robustDispersion(core)
	}
	return s
}

func robustDispersion(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	med := median(xs)
	if med <= 0 {
		return 0
	}
	devs := make([]float64, len(xs))
	for i, x := range xs {
		devs[i] = math.Abs(x - med)
	}
	return median(devs) / med
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sorted := append([]float64(nil), xs...)
	sort.Float64s(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// chunkedSpeeds slices [start, end] into chunks of approximately chunkSecs
// seconds (last chunk may be shorter, dropped if < chunkSecs/2 to avoid
// noise), and returns one mean speed per chunk computed from cumulative
// haversine distance. Returns the chunk count so callers can size CV
// expectations.
func chunkedSpeeds(rows []StreamPoint, start, end int, chunkSecs float64) ([]float64, int) {
	if end <= start {
		return nil, 0
	}
	var out []float64
	cs := start
	for k := start + 1; k <= end; k++ {
		elapsed := rows[k].Time.Sub(rows[cs].Time).Seconds()
		if elapsed < chunkSecs {
			continue
		}
		var dist float64
		for m := cs; m < k; m++ {
			if rows[m].Lat == nil || rows[m+1].Lat == nil {
				continue
			}
			dist += Haversine(*rows[m].Lat, *rows[m].Lng, *rows[m+1].Lat, *rows[m+1].Lng)
		}
		dt := rows[k].Time.Sub(rows[cs].Time).Seconds()
		if dt > 0 {
			out = append(out, dist/dt)
		}
		cs = k
	}
	// Trailing partial chunk: include only if at least chunkSecs/2 seconds long.
	if cs < end {
		dt := rows[end].Time.Sub(rows[cs].Time).Seconds()
		if dt >= chunkSecs/2 {
			var dist float64
			for m := cs; m < end; m++ {
				if rows[m].Lat == nil || rows[m+1].Lat == nil {
					continue
				}
				dist += Haversine(*rows[m].Lat, *rows[m].Lng, *rows[m+1].Lat, *rows[m+1].Lng)
			}
			out = append(out, dist/dt)
		}
	}
	return out, len(out)
}

func classify(ws stats, cfg DetectorConfig) string {
	if ws.sinuosity > cfg.MaxSinuosity {
		return ""
	}
	if !ws.altsOK {
		return ""
	}
	absRate := math.Abs(ws.altRateMs)
	if ws.speedsOK {
		mean := ws.meanSpeed
		// Only accept a candidate when speed is in lift band AND CV bounded.
		if mean < cfg.MinSpeedMs || mean > cfg.MaxSpeedMs {
			return ""
		}
		// Initial classify uses a relaxed CV cap. The 30 s initial window
		// holds only 3 chunks at 10 s each, so MAD/median is volatile —
		// boarding-acceleration plus one normal-running chunk often hits
		// MaxSpeedCV exactly. validateRide() applies the strict cap on
		// the extended-and-trimmed candidate downstream.
		cvCap := cfg.InitialMaxSpeedCV
		if cvCap == 0 {
			cvCap = cfg.MaxSpeedCV
		}
		if ws.speedCV >= cvCap {
			return ""
		}
		gradient := absRate / math.Max(mean, 0.001)
		// Ascending lifts only for the "high" branch — a clean
		// 60–90 s ski descent at constant speed and low sinuosity also
		// passes the gradient/CV gates, so we restrict "high" to the
		// going-up signature. (Pure-descent gondolas reach "high" via
		// the post-hoc reclassifyPureDescentRides pass downstream of
		// merge / split, where full-ride stats give a tighter
		// discriminator than the 30 s seed window.)
		if ws.altRateMs >= 0.05 && gradient > cfg.MinGradient {
			return "high"
		}
		// Bidirectional fallback — straighter than the unidirectional bound.
		if ws.sinuosity <= cfg.BidirSinuosityMax {
			return "bidir"
		}
		return ""
	}
	// No usable speed → medium relies on altitude rate alone.
	if absRate > cfg.NoSpeedMinAltRateMs {
		return "medium"
	}
	return ""
}

// medianEffectiveSpeedLastSeconds returns the median effective speed over the
// last `seconds` of [0, hi]. Median is robust to per-sample GPS noise (smartphone GPS-
// App alternates 1–5 m/s at 1 Hz on the same cable) and to skater-push spikes
// (5–8 m/s 1 Hz bursts when the rider pushes off into the next lift line) —
// mean would be biased by those outliers, median tracks the underlying foot or
// cable cadence. Returns 0 if fewer than 5 samples have a valid speed.
func medianEffectiveSpeedLastSeconds(rows []StreamPoint, hi int, seconds float64, cfg DetectorConfig) float64 {
	if hi <= 0 || hi >= len(rows) {
		return 0
	}
	cutoff := rows[hi].Time.Add(-time.Duration(seconds) * time.Second)
	speeds := make([]float64, 0, 64)
	for k := hi; k >= 0; k-- {
		if rows[k].Time.Before(cutoff) {
			break
		}
		if spd, ok := effectiveSpeedCfg(rows, k, cfg); ok {
			speeds = append(speeds, spd)
		}
	}
	if len(speeds) < 5 {
		return 0
	}
	sort.Float64s(speeds)
	return speeds[len(speeds)/2]
}

// altRateLastSeconds returns |Δalt|/duration over the last `seconds` of the
// range [lo, hi]. lo is the lower bound (typically the ride's start; never
// search past it). Returns 0 if there are not enough altitude-bearing samples.
func altRateLastSeconds(rows []StreamPoint, lo, hi int, seconds float64) float64 {
	if hi <= lo || hi >= len(rows) {
		return 0
	}
	cutoff := rows[hi].Time.Add(-time.Duration(seconds) * time.Second)
	startIdx := lo
	for k := hi; k > lo; k-- {
		if rows[k].Time.Before(cutoff) {
			startIdx = k + 1
			break
		}
	}
	return altitudeRate(rows, startIdx, hi)
}

// altRateNextSeconds returns |Δalt|/duration over the next `seconds` of the
// range starting at lo. hi is the upper bound (last valid stream index).
// Returns 0 if there are not enough altitude-bearing samples or the range
// runs out before reaching `seconds` of data.
func altRateNextSeconds(rows []StreamPoint, lo int, seconds float64, hi int) float64 {
	if lo >= hi || lo < 0 || hi >= len(rows) {
		return 0
	}
	cutoff := rows[lo].Time.Add(time.Duration(seconds) * time.Second)
	endIdx := hi
	for k := lo; k <= hi; k++ {
		if rows[k].Time.After(cutoff) {
			endIdx = k - 1
			break
		}
	}
	if endIdx <= lo {
		return 0
	}
	return altitudeRate(rows, lo, endIdx)
}

// altitudeRate returns |alt[end] - alt[start]| / duration (in m/s) for the
// first/last altitude-bearing samples in [start, end]. Returns 0 if either
// boundary lacks altitude or duration < 1 s.
func altitudeRate(rows []StreamPoint, start, end int) float64 {
	if end <= start {
		return 0
	}
	var firstAlt, lastAlt *float64
	for k := start; k <= end; k++ {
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
		return 0
	}
	dur := rows[end].Time.Sub(rows[start].Time).Seconds()
	if dur < 1 {
		return 0
	}
	return math.Abs(*lastAlt-*firstAlt) / dur
}

// windowSinuosity returns cumulative-distance / straight-line-distance for
// rows[start:end+1]. Mirrors the sinuosity branch of computeStats but skips
// altitude / speed work — used by extendCandidate's bidir loop to break on
// non-lift terrain without paying the full computeStats cost on every probe.
func windowSinuosity(rows []StreamPoint, start, end int) float64 {
	if start >= end || start < 0 || end >= len(rows) {
		return 1.0
	}
	var firstLat, firstLng, lastLat, lastLng float64
	var haveFirst, haveLast bool
	var cumDist float64
	var prev *StreamPoint
	for k := start; k <= end; k++ {
		p := rows[k]
		if p.Lat == nil || p.Lng == nil {
			continue
		}
		if !haveFirst {
			firstLat, firstLng = *p.Lat, *p.Lng
			haveFirst = true
		}
		lastLat, lastLng = *p.Lat, *p.Lng
		haveLast = true
		if prev != nil {
			cumDist += Haversine(*prev.Lat, *prev.Lng, *p.Lat, *p.Lng)
		}
		pp := p
		prev = &pp
	}
	if !haveFirst || !haveLast {
		return 1.0
	}
	straight := Haversine(firstLat, firstLng, lastLat, lastLng)
	return cumDist / math.Max(straight, 1)
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}
