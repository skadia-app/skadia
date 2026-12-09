package editor

import (
	"errors"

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
	// Start and end position: the first and last window point with a
	// position, nil when no window point has one.
	StartLat, StartLng *float64
	EndLat, EndLng     *float64
}

// WindowMetrics derives the activity values of an edit window from the
// stream points inside it (in time order). The trim and split operations and
// a reprocess of an edited activity all use it, so a reprocess reproduces
// what the edit wrote.
//
// Moving time follows the stream rule for the activity's sport tuple
// (activityutil.StreamMovingTime, with the window's elapsed time when the
// points carry neither speed nor positions). A device timer covers the whole
// recording, not the window, so it does not bound a window's moving time.
// Distance and average speed follow WindowStreamMetrics.
func WindowMetrics(points []model.StreamPoint, sportType, subType string) (WindowTotals, error) {
	if len(points) < 2 {
		return WindowTotals{}, ErrWindowTooFewPoints
	}
	t := WindowTotals{StreamMetrics: WindowStreamMetrics(points)}
	t.MovingS = min(activityutil.StreamMovingTime(points, sportType, subType, t.ElapsedS), t.ElapsedS)
	for i := range points {
		if p := points[i]; p.Lat != nil && p.Lng != nil {
			t.StartLat, t.StartLng = p.Lat, p.Lng
			break
		}
	}
	for i := len(points) - 1; i >= 0; i-- {
		if p := points[i]; p.Lat != nil && p.Lng != nil {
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
// window's elapsed time. Only a window without any cumulative distance has
// none. Every path that derives values from an edit window (trim, split, the
// reprocess of an edited activity, the recalculation after stream edits)
// uses it, so they agree.
func WindowStreamMetrics(points []model.StreamPoint) StreamMetrics {
	m := MetricsFromStreams(points)
	if d, ok := windowDistance(points); ok && m.ElapsedS > 0 {
		m.DistanceM = d
		m.AvgSpeedMS = d / float64(m.ElapsedS)
	}
	return m
}

// windowDistance returns the cumulative distance between the first and the
// last point that carry one; ok is false when no point carries one.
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
	return *points[last].DistanceM - *points[first].DistanceM, true
}
