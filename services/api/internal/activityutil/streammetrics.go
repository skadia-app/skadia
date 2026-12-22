package activityutil

import (
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const speedGapMaxSeconds = 300.0 // 5 min — don't derive speed across larger gaps

const recordingGapThreshold = 300.0 // 5 min — same as speed gap and CalcMovingTime

// DefaultSpeedSmoothingWindow is the number of points on each side for the
// median filter applied to speed values. A window of 2 means 5-point median
// (2 before + current + 2 after). At 1 Hz recording, this is a 5-second window.
// Median eliminates outliers completely (unlike mean which only reduces them).
const DefaultSpeedSmoothingWindow = 2

// FillMissingDistanceAndSpeed fills nil DistanceM and SpeedMS values by
// deriving them from GPS coordinates and timestamps. Points that already
// have values are preserved — the cumulative distance counter seamlessly
// bridges from real values through GPS-derived gaps and back.
//
// Prerequisites: FixDistanceResets (if applicable) must run BEFORE this.
//
// Algorithm for distance:
//   - Maintain cumDist and prevLat/prevLng.
//   - If point has DistanceM: set cumDist = *DistanceM (adopt real value).
//   - If point has no DistanceM but has Lat/Lng: cumDist += haversine, set DistanceM.
//   - If point has neither: skip (remains nil).
//
// Algorithm for speed:
//   - For each point with nil SpeedMS and both neighbors have GPS:
//     compute speed = haversine(prev, curr) / dt.
//   - Skip if dt <= 0 or gap > 300s (5 min — likely a pause, not travel).
func FillMissingDistanceAndSpeed(points []model.StreamPoint) []model.StreamPoint {
	if len(points) < 2 {
		return points
	}

	// ── Pass 1: Fill distance gaps ──────────────────────────────────────
	var cumDist float64
	var prevLat, prevLng float64
	hasPrev := false

	for i := range points {
		if points[i].DistanceM != nil {
			// Adopt real value as new cumDist baseline.
			// Enforce monotonicity: if GPS-derived cumDist overshot the real
			// value (Haversine overestimates over gaps), take the max to avoid
			// a backwards jump that would break chart rendering.
			if *points[i].DistanceM >= cumDist {
				cumDist = *points[i].DistanceM
			} else {
				// Real value is behind our derived position — adjust upward.
				adjusted := cumDist
				points[i].DistanceM = &adjusted
			}
			if points[i].Lat != nil && points[i].Lng != nil {
				prevLat, prevLng = *points[i].Lat, *points[i].Lng
				hasPrev = true
			}
			continue
		}
		// DistanceM is nil — try to derive from GPS.
		if points[i].Lat == nil || points[i].Lng == nil {
			continue
		}
		if hasPrev {
			cumDist += HaversineMeters(prevLat, prevLng, *points[i].Lat, *points[i].Lng)
		}
		dist := cumDist
		points[i].DistanceM = &dist
		prevLat, prevLng = *points[i].Lat, *points[i].Lng
		hasPrev = true
	}

	// ── Pass 2: Fill speed gaps ─────────────────────────────────────────
	for i := 1; i < len(points); i++ {
		if points[i].SpeedMS != nil {
			continue
		}
		if points[i].Lat == nil || points[i].Lng == nil {
			continue
		}
		if points[i-1].Lat == nil || points[i-1].Lng == nil {
			continue
		}
		dt := points[i].Time.Sub(points[i-1].Time).Seconds()
		if dt <= 0 || dt > speedGapMaxSeconds {
			continue
		}
		var d float64
		if points[i].DistanceM != nil && points[i-1].DistanceM != nil {
			d = *points[i].DistanceM - *points[i-1].DistanceM
		} else {
			d = HaversineMeters(*points[i-1].Lat, *points[i-1].Lng, *points[i].Lat, *points[i].Lng)
		}
		spd := d / dt
		points[i].SpeedMS = &spd
	}

	return points
}

// SmoothSpeed applies a centered median filter to the SpeedMS field.
// The window parameter is the number of points on each side (total window
// = 2*window + 1). Points without speed, at the edges, or across time gaps
// > 5 min are left unchanged.
//
// Median filter completely eliminates outlier spikes (unlike a moving average
// which only reduces them). Median of [20, 20, 120, 20, 20] = 20, not 40.
func SmoothSpeed(points []model.StreamPoint, window int) []model.StreamPoint {
	if window <= 0 || len(points) < 3 {
		return points
	}

	n := len(points)
	raw := make([]float64, n)
	valid := make([]bool, n)
	for i, p := range points {
		if p.SpeedMS != nil {
			raw[i] = *p.SpeedMS
			valid[i] = true
		}
	}

	for i := range points {
		if !valid[i] {
			continue
		}

		// Collect values in the window, respecting time gaps.
		vals := make([]float64, 0, 2*window+1)
		vals = append(vals, raw[i])

		for j := 1; j <= window; j++ {
			if li := i - j; li >= 0 && valid[li] {
				dt := points[i-j+1].Time.Sub(points[li].Time).Seconds()
				if dt > 0 && dt < speedGapMaxSeconds {
					vals = append(vals, raw[li])
				} else {
					break
				}
			}
		}
		for j := 1; j <= window; j++ {
			if ri := i + j; ri < n && valid[ri] {
				dt := points[ri].Time.Sub(points[ri-1].Time).Seconds()
				if dt > 0 && dt < speedGapMaxSeconds {
					vals = append(vals, raw[ri])
				} else {
					break
				}
			}
		}

		// Compute median via partial sort (selection).
		med := Median(vals)
		points[i].SpeedMS = &med
	}

	return points
}

// Median returns the median of a float64 slice (the mean of the two middle
// values for an even length, 0 for an empty slice). Modifies the slice in
// place; meant for the short windows of SmoothSpeed.
func Median(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return 0
	}
	// Insertion sort — vals is small (≤ 2*window+1 ≈ 7).
	for i := 1; i < n; i++ {
		for j := i; j > 0 && vals[j] < vals[j-1]; j-- {
			vals[j], vals[j-1] = vals[j-1], vals[j]
		}
	}
	if n%2 == 1 {
		return vals[n/2]
	}
	return (vals[n/2-1] + vals[n/2]) / 2
}

// FixDistanceResets detects distance counter resets (common in GOTOES-merged
// FIT/TCX files where a second activity starts from 0) and accumulates an
// offset so that the returned distance values are monotonically increasing.
// A reset is detected when distance drops by more than resetThreshold meters.
// Modifies the slice in-place and returns it.
func FixDistanceResets(points []model.StreamPoint) []model.StreamPoint {
	const resetThreshold = 100.0 // meters
	var prevDist float64
	var offset float64
	for i := range points {
		if points[i].DistanceM == nil {
			continue
		}
		dist := *points[i].DistanceM
		if prevDist > 0 && dist+resetThreshold < prevDist {
			// Distance counter reset detected — accumulate offset
			offset += prevDist
		}
		prevDist = dist
		accumulated := dist + offset
		points[i].DistanceM = &accumulated
	}
	return points
}

// ApplySummaryTimes fills in durations for metadata-only imports without
// a timer or records. Moving time may supply a missing window, but
// neither duration is evidence of a device timer.
func ApplySummaryTimes(data *model.ActivityData) {
	if data.ElapsedTimeS <= 0 {
		data.ElapsedTimeS = max(0, data.MovingTimeS)
	}
	data.MovingTimeS = min(data.ElapsedTimeS, max(0, data.MovingTimeS))
	if data.ElapsedTimeS > 0 && !data.StartedAt.IsZero() {
		data.EndedAt = data.StartedAt.Add(time.Duration(data.ElapsedTimeS) * time.Second)
	}
}

// StreamTimeBounds returns the earliest and latest stream timestamps, ignoring
// points without a timestamp.
func StreamTimeBounds(streams []model.StreamPoint) (first, last time.Time) {
	for i := range streams {
		ts := streams[i].Time
		if ts.IsZero() {
			continue
		}
		if first.IsZero() || ts.Before(first) {
			first = ts
		}
		if ts.After(last) {
			last = ts
		}
	}
	return first, last
}

// maxActivityGap separates recordings. No pause within one activity is longer.
const maxActivityGap = 30 * 24 * time.Hour

// RecordingBounds returns the earliest and latest stream timestamps of the
// recording. A single point at either edge that is more than the longest pause
// away from its neighbour carries a wrong clock and is left out. So is a small
// group of points separated by more than maxActivityGap from the rest. Longer
// breaks between recorded sections stay part of the recording.
func RecordingBounds(streams []model.StreamPoint) (first, last time.Time) {
	times := make([]time.Time, 0, len(streams))
	for i := range streams {
		if !streams[i].Time.IsZero() {
			times = append(times, streams[i].Time)
		}
	}
	if len(times) == 0 {
		return first, last
	}
	slices.SortFunc(times, time.Time.Compare)
	var groups [][]time.Time
	size := 0
	for from := 0; from < len(times); {
		to := from + 1
		for to < len(times) && times[to].Sub(times[to-1]) <= maxActivityGap {
			to++
		}
		groups = append(groups, times[from:to])
		size = max(size, to-from)
		from = to
	}
	// Points before the clock was set are few. Sections of similar size were
	// joined on purpose and all count, like their distance.
	isStray := func(group []time.Time) bool { return len(group)*4 < size }
	groups = slices.DeleteFunc(groups, isStray)
	inner := slices.Concat(groups...)
	isolated := func(gap time.Duration) bool { return gap.Seconds() > pauseMaxDurationS }
	if len(inner) > 2 && isolated(inner[1].Sub(inner[0])) {
		inner = inner[1:]
	}
	if n := len(inner); n > 2 && isolated(inner[n-1].Sub(inner[n-2])) {
		inner = inner[:n-1]
	}
	return inner[0], inner[len(inner)-1]
}

// CalcRecordingTime returns the total seconds of actual recording, excluding
// gaps longer than 5 minutes. For a normal activity this equals the elapsed
// time. For merged files (multi-source GPX exports and FIT-stitching tools) with multi-hour gaps between
// sessions, it returns only the sum of the individual recording intervals.
func CalcRecordingTime(points []model.StreamPoint) int {
	var totalSeconds float64
	for i := 1; i < len(points); i++ {
		dt := points[i].Time.Sub(points[i-1].Time).Seconds()
		if dt <= 0 || dt > recordingGapThreshold {
			continue
		}
		totalSeconds += dt
	}
	return int(math.Round(totalSeconds))
}

// Bounds for a pause that continues the recording (see pauseContinuesRecording).
const (
	// pauseMaxAdvanceSpeedMS bounds how far the cumulative distance may
	// advance across a pause, scaled with the length of the gap. A paused
	// device barely moves: the allowance covers the metres between the last
	// record before and the first after the pause, a wearer standing around or
	// crossing a square, and drift on a weak GPS fix. 0.5 m/s is well below
	// walking pace; a gap that advanced faster is treated as a jump and ends
	// the recording (a dropout while walking or riding is therefore still cut
	// off). As every bridged gap exceeds the recording-gap threshold, the
	// allowance is at least 150 m.
	pauseMaxAdvanceSpeedMS = 0.5
	// pauseMaxAdvanceM caps the allowance for long rests: a rest of several
	// hours does not cover kilometres.
	pauseMaxAdvanceM = 1000.0
	// pauseMaxDurationS bounds rests inferred from distance alone.
	// An explicit timer restart can corroborate a longer pause.
	// A shorter clock jump whose following records keep counting the
	// distance below the total is bridged like a pause.
	pauseMaxDurationS = 6 * 3600.0
	// totalDistanceToleranceFrac / totalDistanceToleranceMinM: the recording
	// counts as having reached the total distance when it is within this
	// tolerance of it. Device totals and the cumulative record distance differ
	// by a fraction of a percent.
	totalDistanceToleranceFrac = 0.01
	totalDistanceToleranceMinM = 50.0
)

// pauseContinuesRecording reports whether a gap longer than the recording-gap
// threshold is a pause inside the recording rather than its end. That holds
// when the record after the gap continues the cumulative distance (at least
// the distance reached so far, at most min(gapS * pauseMaxAdvanceSpeedMS,
// pauseMaxAdvanceM) more, and not beyond the total distance plus the
// tolerance), the distance reached so far is still below the total distance
// of the activity (minus the tolerance), and the gap is at most pauseMaxDurationS. reached is
// the highest cumulative distance before the gap (hasReached false when no
// record before it carried one), next the distance of the record after the
// gap, totalDistanceM the activity's total distance (0 = unknown).
func pauseContinuesRecording(reached float64, hasReached bool, next *float64, gapS, totalDistanceM float64) bool {
	if totalDistanceM <= 0 || !hasReached || next == nil || gapS > pauseMaxDurationS {
		return false
	}
	if *next < reached || *next > reached+min(gapS*pauseMaxAdvanceSpeedMS, pauseMaxAdvanceM) {
		return false
	}
	tolerance := max(totalDistanceM*totalDistanceToleranceFrac, totalDistanceToleranceMinM)
	return reached < totalDistanceM-tolerance && *next <= totalDistanceM+tolerance
}

// ContiguousRecordingEnd returns the latest point time reachable from from
// through points that follow each other with gaps of at most the
// recording-gap threshold (the gap CalcRecordingTime treats as a pause). It
// lets an activity window grow over records written after the recorded end
// without jumping to isolated points with a wrong clock. A longer gap does not
// end the walk when it is a pause that continues the recording: the cumulative
// distance resumes where it stopped and the recording has not yet reached
// totalDistanceM (see pauseContinuesRecording). With totalDistanceM 0
// (unknown) every longer gap ends the walk, as does a point after the gap
// without distance or with a distance below the one reached or more than
// the advance allowance above it (see pauseContinuesRecording).
//
// Those distance checks act on the points as given. Streams that already ran
// through FixDistanceResets and FillMissingDistanceAndSpeed (the FIT import
// does both) carry no counter resets and fill missing distances from GPS, so
// a reset or a GPS-only stretch after the gap looks like a continuing
// distance there. For such streams the guards against records that do not
// belong to the recording are the total distance (the walk stops once the
// recording reached it), the distance advance bound and pauseMaxDurationS.
// Isolated far-future points come after the total was reached or lie beyond
// pauseMaxDurationS. A clock jump shorter than pauseMaxDurationS whose
// following records keep counting the distance below the total is bridged
// like a pause: its records are part of the recording, only their clock is
// off.
//
// A timer stop and restart adjacent to a gap, followed by a contiguous
// pair of records, also allow a restart beyond the distance-only limit.
// An isolated sample or a jump in cumulative distance still ends the walk.
// Points without a time and points at or before
// from are not reached (the latter still set the distance reached at from);
// when limit is non-zero, points after it are not reached. Returns from when
// no point extends it.
func ContiguousRecordingEnd(points []model.StreamPoint, from, limit time.Time, totalDistanceM float64, transitions []model.EventRecord) time.Time {
	type timedPoint struct {
		ts   time.Time
		dist *float64
	}
	var (
		after      []timedPoint
		reached    float64
		hasReached bool
		lastRecord time.Time
	)
	reach := func(d *float64) {
		if d != nil && (!hasReached || *d > reached) {
			reached, hasReached = *d, true
		}
	}
	for i := range points {
		ts := points[i].Time
		if ts.IsZero() {
			continue
		}
		if !ts.After(from) {
			reach(points[i].DistanceM)
			if ts.After(lastRecord) {
				lastRecord = ts
			}
			continue
		}
		if !limit.IsZero() && ts.After(limit) {
			continue
		}
		after = append(after, timedPoint{ts: ts, dist: points[i].DistanceM})
	}
	slices.SortStableFunc(after, func(a, b timedPoint) int { return a.ts.Compare(b.ts) })

	end := from
	for i, p := range after {
		if gap := p.ts.Sub(end).Seconds(); gap > recordingGapThreshold &&
			!pauseContinuesRecording(reached, hasReached, p.dist, gap, totalDistanceM) {
			if i+1 == len(after) || !after[i+1].ts.After(p.ts) || after[i+1].ts.Sub(p.ts).Seconds() > recordingGapThreshold ||
				!timerRestartAcrossGap(transitions, lastRecord, p.ts) ||
				(hasReached && p.dist != nil && (*p.dist < reached || *p.dist > reached+min(gap*pauseMaxAdvanceSpeedMS, pauseMaxAdvanceM))) {
				break
			}
		}
		end, lastRecord = p.ts, p.ts
		reach(p.dist)
	}
	return end
}

// HaversineMeters returns the great-circle distance in metres between two
// WGS-84 coordinate pairs. Delegates to geo.DistanceHaversine.
func HaversineMeters(lat1, lng1, lat2, lng2 float64) float64 {
	return geo.DistanceHaversine(lat1, lng1, lat2, lng2)
}

// Both boundaries must be close to the observed samples. A start at an
// unrelated time in a gap is not evidence that the later records belong.
func timerRestartAcrossGap(events []model.EventRecord, before, after time.Time) bool {
	const tolerance = recordingGapThreshold * time.Second
	i, _ := slices.BinarySearchFunc(events, before.Add(-tolerance), func(e model.EventRecord, t time.Time) int {
		return e.Timestamp.Compare(t)
	})
	var stopped time.Time
	for _, e := range events[i:] {
		if e.Timestamp.After(after.Add(tolerance)) {
			break
		}
		if e.EventType == 0 {
			if !stopped.IsZero() && e.Timestamp.After(stopped) && !e.Timestamp.Before(after.Add(-tolerance)) {
				return true
			}
			stopped = time.Time{}
		} else if !e.Timestamp.After(before.Add(tolerance)) {
			stopped = e.Timestamp
		}
	}
	return false
}
