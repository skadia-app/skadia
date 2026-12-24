package editor

import (
	"errors"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrWindowTooFewPoints reports an edit window that holds fewer than two
// stream points: it has no duration to derive totals from.
var ErrWindowTooFewPoints = errors.New("edit window holds fewer than two points of the recording")

// WindowTotals are the activity values an edit window derives from the
// stream points inside it.
type WindowTotals struct {
	StreamMetrics
	TimerS *int
	// movingFromTime: the points carry neither speed nor positions, so
	// MovingS is recording time, not measured movement.
	movingFromTime bool
	// Start and end position: the first and last window point with a
	// position, nil when no window point has one.
	StartLat, StartLng *float64
	EndLat, EndLng     *float64
	// AerobicDecoupling and NormalizedPW are nil unless the caller sets them.
	AerobicDecoupling *float64
	NormalizedPW      *float64
}

// WindowMetrics derives the activity values of an edit window from the
// stream points inside it (in time order). The trim and split operations and
// a reprocess of an edited activity all use it, so a reprocess reproduces
// what the edit wrote.
//
// Moving time follows the stream rule for the activity's sport tuple
// (activityutil.StreamMovingTime). Points without speed and positions cannot
// tell movement from rest: the recorded time without long gaps stands in, or
// the device timer of the window when ApplyTiming knows it. A device timer
// otherwise covers the whole recording and does not bound a window.
// Distance and average speed follow WindowStreamMetrics, which also reads
// recording, the stored points of the whole recording. The points carry
// filled power (activityutil.FillPower).
func WindowMetrics(recording, points []model.StreamPoint, sportType, subType string) (WindowTotals, error) {
	if len(points) < 2 {
		return WindowTotals{}, ErrWindowTooFewPoints
	}
	t := WindowTotals{StreamMetrics: WindowStreamMetrics(recording, points)}
	t.movingFromTime = !activityutil.HasGPSData(points) && !activityutil.HasSpeedData(points)
	t.MovingS = min(activityutil.StreamMovingTime(points, sportType, subType, activityutil.CalcRecordingTime(points)), t.ElapsedS)
	for i := range points {
		if p := points[i]; p.Lat != nil && p.Lng != nil {
			t.StartLat, t.StartLng = p.Lat, p.Lng
			break
		}
	}
	for _, p := range slices.Backward(points) {
		if p.Lat != nil && p.Lng != nil {
			t.EndLat, t.EndLng = p.Lat, p.Lng
			break
		}
	}
	return t, nil
}

// WindowStreamMetrics is MetricsFromStreams over the stream points of an
// edit window (in time order) with the window distance rule: the distance is
// the difference of the cumulative distance between the first and the last
// window point that carry one, so a window whose edge points have none (a
// recording that starts or ends without a position fix) still gets the
// distance covered inside it; the average speed is that distance over the
// window's elapsed time.
//
// A window without movement covers 0 m, which is a value like any other. Its
// distance is unknown (nil) when fewer than two of its points carry one, when
// the values run backwards, and when recording, the stored points of the whole
// recording, never counts any distance: a recording of strength training that
// carries 0 throughout measures none.
//
// Every path that derives values from an edit window (trim, split, the
// reprocess of an edited activity, the recalculation after stream edits)
// uses it, so they agree.
func WindowStreamMetrics(recording, points []model.StreamPoint) StreamMetrics {
	m := MetricsFromStreams(points)
	if d, ok := windowDistance(points); ok && m.ElapsedS > 0 && (d > 0 || measuresDistance(recording)) {
		m.DistanceM = &d
		m.AvgSpeedMS = d / float64(m.ElapsedS)
	}
	return m
}

// measuresDistance reports whether the points count any distance.
func measuresDistance(points []model.StreamPoint) bool {
	return slices.ContainsFunc(points, func(p model.StreamPoint) bool { return p.DistanceM != nil && *p.DistanceM > 0 })
}

// windowDistance returns the cumulative distance between the first and the
// last point that carry one; ok is false when fewer than two points carry one
// or the distance decreases.
func windowDistance(points []model.StreamPoint) (float64, bool) {
	first := -1
	for i := range points {
		if points[i].DistanceM != nil {
			first = i
			break
		}
	}
	if first < 0 {
		return 0, false
	}
	last := first
	for i := len(points) - 1; i > first; i-- {
		if points[i].DistanceM != nil {
			last = i
			break
		}
	}
	d := *points[last].DistanceM - *points[first].DistanceM
	return d, last > first && d >= 0
}

// ApplyTiming keeps the selected wall-clock edges, even between samples
// or on a summary-only lap. Only a verifiable part of a device timer can
// survive the cut. Movement still follows the sampled points.
func (m *WindowTotals) ApplyTiming(window Window, timing Timing) {
	source := timing.Window
	start, end := source.Start, source.End
	if start.IsZero() || !end.After(start) {
		start, end = m.StartedAt, m.EndedAt
	}
	if window.From != nil && window.From.After(start) {
		start = *window.From
	}
	if window.To != nil && window.To.Before(end) {
		end = *window.To
	}
	// A replacement trim may restore points outside the current stored
	// interval. Without the original this cannot restore a partial timer.
	if m.StartedAt.Before(start) {
		start = m.StartedAt
	}
	if m.EndedAt.After(end) {
		end = m.EndedAt
	}
	m.StartedAt, m.EndedAt = start, end
	m.ElapsedS = (activitytime.Window{Start: start, End: end}).Elapsed()
	m.TimerS = timing.ClipTimer(start, end)
	if m.movingFromTime && m.TimerS != nil {
		m.MovingS = *m.TimerS
	}
	m.MovingS = min(m.MovingS, m.ElapsedS)
	if m.ElapsedS > 0 && m.DistanceM != nil {
		m.AvgSpeedMS = *m.DistanceM / float64(m.ElapsedS)
	}
}
