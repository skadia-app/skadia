package bestefforts

import (
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// EffortResult holds the computed best effort for a single category.
type EffortResult struct {
	Category       string
	ElapsedTimeS   int
	ValueNumeric   float64
	StreamStartIdx int
	StreamEndIdx   int
	Suspicious     bool
}

// StuckRegion describes a contiguous segment of stream indices where power
// was identical (within 0.5 W) for longer than the minimum stuck duration.
type StuckRegion struct {
	StartIdx int
	EndIdx   int
}

// findStuckPowerRegions scans the entire stream for regions where power values
// are identical for >minDuration seconds AND value > threshold × medianPower.
// Uses timestamps (not sample count) for Smart Recording compatibility. Like
// the timeline, a region continues over dropouts and pauses of at most
// activityutil.SampleHold.
func findStuckPowerRegions[T model.BestEffortPoint](stream []T, medianPower float64, minDurationS float64, thresholdMultiplier float64) []StuckRegion {
	if len(stream) == 0 || medianPower <= 0 {
		return nil
	}
	var regions []StuckRegion
	var first, last activityutil.Sample
	flushRun := func() {
		if first.Value > medianPower*thresholdMultiplier && last.Time.Sub(first.Time).Seconds() >= minDurationS {
			regions = append(regions, StuckRegion{StartIdx: first.First, EndIdx: last.End - 1})
		}
	}
	for sample := range activityutil.Samples(stream, effortPower[T]) {
		if sample.Missing {
			continue
		}
		if sample.Value != first.Value || sample.Time.Sub(last.Time) > activityutil.SampleHold {
			flushRun()
			first = sample
		}
		last = sample
	}
	flushRun()
	return regions
}

// effortPower returns time and power of a point.
func effortPower[T model.BestEffortPoint](p *T) (time.Time, *int16) {
	return (*p).BETime(), (*p).BEPowerW()
}

// medianPowerFromStream computes the median non-zero power value across the
// stream. It should be called once per activity, not per category.
func medianPowerFromStream[T model.BestEffortPoint](stream []T) float64 {
	var vals []float64
	for sample := range activityutil.Samples(stream, effortPower[T]) {
		if sample.Value > 0 {
			vals = append(vals, sample.Value)
		}
	}
	if len(vals) == 0 {
		return 0
	}
	slices.Sort(vals)
	mid := len(vals) / 2
	if len(vals)%2 == 0 {
		return (vals[mid-1] + vals[mid]) / 2
	}
	return vals[mid]
}

// isInStuckRegion returns true when the window [start, end] overlaps with any
// of the provided stuck regions.
func isInStuckRegion(start, end int, regions []StuckRegion) bool {
	for _, r := range regions {
		if start <= r.EndIdx && end >= r.StartIdx {
			return true
		}
	}
	return false
}

// gpsJumpThresholdM is the maximum plausible per-point distance delta in metres.
// Jumps larger than this indicate a GPS glitch and trigger a window reset.
const gpsJumpThresholdM = 200.0

// ComputeDistanceBestEffort finds the fastest elapsed time to cover cat.DistanceM
// using a two-pointer scan over the cumulative distance stream.
// GPS jumps >200 m between consecutive points cause the left pointer to advance
// past the jump so the window never straddles a glitch.
// Nil DistanceM points are skipped (not counted toward the window).
// The way covered in a lift (assistedSteps) does not count, its time does.
// Returns nil when the stream is shorter than the target distance.
func ComputeDistanceBestEffort[T model.BestEffortPoint](stream []T, cat Category, assisted []bool) *EffortResult {
	target := cat.DistanceM
	n := len(stream)
	if n == 0 || target <= 0 {
		return nil
	}

	return fastestWindow(stream, distancePoints(stream, assisted), cat, target)
}

// windowPoint is a point of the stream with the amount reached there.
type windowPoint struct {
	orig    int // index in the stream
	amountM float64
	// jump marks an implausible step from the point before. No window
	// contains it.
	jump bool
}

// distancePoints returns the points with a usable distance. The way covered in
// lifts is left out.
func distancePoints[T model.BestEffortPoint](stream []T, assisted []bool) []windowPoint {
	points := make([]windowPoint, 0, len(stream))
	var lifted, previous float64
	inLift := false
	for i, p := range stream {
		inLift = inLift || (assisted != nil && assisted[i])
		d := p.BEDistanceM()
		if acc := p.BEGpsAccuracyM(); d == nil || acc != nil && *acc > 50 {
			continue
		}
		point := windowPoint{orig: i}
		switch {
		case len(points) == 0:
		case inLift:
			lifted += *d - previous
		default:
			point.jump = *d-previous > gpsJumpThresholdM
		}
		point.amountM = *d - lifted
		points = append(points, point)
		previous, inLift = *d, false
	}
	return points
}

// fastestWindow finds the shortest time between two points whose amounts differ
// by at least target. It returns nil if there are none.
func fastestWindow[T model.BestEffortPoint](stream []T, points []windowPoint, cat Category, target float64) *EffortResult {
	bestElapsed := math.MaxInt32
	var bestStart, bestEnd int

	left := 0
	for right := 1; right < len(points); right++ {
		if points[right].jump {
			left = right
			continue
		}
		for left < right && points[right].amountM-points[left].amountM >= target {
			start, end := points[left].orig, points[right].orig
			if elapsed := int(stream[end].BETime().Sub(stream[start].BETime()).Seconds()); elapsed < bestElapsed {
				bestElapsed, bestStart, bestEnd = elapsed, start, end
			}
			left++
		}
	}

	if bestElapsed == math.MaxInt32 {
		return nil
	}
	return &EffortResult{
		Category:       cat.Key,
		ElapsedTimeS:   bestElapsed,
		ValueNumeric:   target,
		StreamStartIdx: bestStart,
		StreamEndIdx:   bestEnd,
	}
}

// ComputeElevationBestEffort finds the fastest elapsed time to accumulate
// cat.ElevationM of positive elevation gain using a two-pointer scan.
// The ascent in a lift (assistedSteps) does not count, its time does. A single
// step beyond limit is a measurement error and does not count either.
// Returns nil when the stream never reaches the target gain.
func ComputeElevationBestEffort[T model.BestEffortPoint](stream []T, cat Category, assisted []bool, limit paceLimit) *EffortResult {
	target := cat.ElevationM
	n := len(stream)
	if n == 0 || target <= 0 {
		return nil
	}

	return fastestWindow(stream, elevationPoints(stream, assisted, limit), cat, target)
}

// elevationPoints accumulates usable positive elevation gain once per stream.
func elevationPoints[T model.BestEffortPoint](stream []T, assisted []bool, limit paceLimit) []windowPoint {
	points := make([]windowPoint, len(stream))
	for i := 1; i < len(stream); i++ {
		prev := stream[i-1].BEAltitudeM()
		curr := stream[i].BEAltitudeM()
		var delta float64
		accI := stream[i].BEGpsAccuracyM()
		accPrev := stream[i-1].BEGpsAccuracyM()
		gpsOK := (accI == nil || *accI <= 50) && (accPrev == nil || *accPrev <= 50)
		if prev != nil && curr != nil && gpsOK && (assisted == nil || !assisted[i]) {
			d := *curr - *prev
			if d > 0 && !limit.exceeded(d, stream[i].BETime().Sub(stream[i-1].BETime()).Seconds()) {
				delta = d
			}
		}
		points[i] = windowPoint{orig: i, amountM: points[i-1].amountM + delta}
	}

	return points
}

// PowerTimeline is the power of a recording over time. Build it once per
// activity and reuse it for every duration.
type PowerTimeline struct {
	segments activityutil.Timeline
	// work is the sum of watts x ms before each segment.
	work []float64
}

// NewPowerTimeline builds the timeline of a whole recording with filled power
// (activityutil.FillPower). In a record a gap counts as 0 W. The timeline is
// empty when the recording has no power measurement.
func NewPowerTimeline[T model.BestEffortPoint](stream []T) PowerTimeline {
	segments := activityutil.NewTimeline(stream, effortPower[T])
	work := make([]float64, len(segments))
	for i := 1; i < len(segments); i++ {
		before := segments[i-1]
		work[i] = work[i-1] + before.Value*float64(before.EndMs-before.StartMs)
	}
	return PowerTimeline{segments: segments, work: work}
}

// ComputePowerBestEffort finds the highest mean power over any stretch of
// exactly cat.DurationS seconds of the timeline.
//
// The mean of a sliding window over constant stretches is highest when the
// window starts or ends at a boundary between two of them, so only those
// positions are checked.
//
// stuckRegions must be computed once per activity via findStuckPowerRegions;
// pass nil if no stuck-region detection is needed.
// Returns nil when the recording is shorter than the duration or the best mean
// is 0 W.
func ComputePowerBestEffort(timeline PowerTimeline, cat Category, stuckRegions []StuckRegion) *EffortResult {
	segs := timeline.segments
	duration := int64(cat.DurationS) * 1000
	if len(segs) == 0 || duration <= 0 {
		return nil
	}
	first, last := segs[0].StartMs, segs[len(segs)-1].EndMs
	workUntil := func(i int, at int64) float64 {
		return timeline.work[i] + segs[i].Value*float64(at-segs[i].StartMs)
	}

	var best float64
	var bestStart, bestEnd int
	// from is the segment that contains the window start, to the one that
	// contains its last moment; both only move forward.
	from, to := 0, 0
	check := func(start int64) {
		end := start + duration
		if start < first || end > last {
			return
		}
		for segs[from].EndMs <= start {
			from++
		}
		for segs[to].EndMs < end {
			to++
		}
		if work := workUntil(to, end) - workUntil(from, start); work > best {
			best, bestStart, bestEnd = work, segs[from].Index, segs[to].Index
		}
	}
	for _, s := range segs {
		check(s.StartMs)
	}
	from, to = 0, 0
	for _, s := range segs {
		check(s.EndMs - duration)
	}
	if best == 0 {
		return nil
	}
	return &EffortResult{
		Category:       cat.Key,
		ElapsedTimeS:   cat.DurationS,
		ValueNumeric:   best / float64(duration),
		StreamStartIdx: bestStart,
		StreamEndIdx:   bestEnd,
		Suspicious:     isInStuckRegion(bestStart, bestEnd, stuckRegions),
	}
}

// ComputeSuperlative returns an EffortResult for a TypeValueSuperlative category
// by directly recording the provided summary value (e.g. total distance,
// total elevation gain, biggest climb, total duration).
// The caller is responsible for selecting the appropriate value for the category.
func ComputeSuperlative(cat Category, distanceM, elevGainM, biggestClimbM, durationS float64, biggestClimbSeconds int) *EffortResult {
	var value float64
	elapsed := int(durationS)
	switch cat.Key {
	case "sup_longest_distance":
		value = distanceM
	case "sup_most_elevation":
		value = elevGainM
	case "sup_biggest_climb":
		value = biggestClimbM
		if biggestClimbSeconds > 0 {
			elapsed = biggestClimbSeconds
		}
	case "sup_longest_duration":
		value = durationS
	default:
		// Generic fallback: use distanceM as the primary value.
		value = distanceM
	}
	if value <= 0 {
		return nil
	}
	return &EffortResult{
		Category:       cat.Key,
		ElapsedTimeS:   elapsed,
		ValueNumeric:   value,
		StreamStartIdx: 0,
		StreamEndIdx:   0,
	}
}
