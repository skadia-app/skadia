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
func WindowMetrics(points []model.StreamPoint, sportType, subType string) (WindowTotals, error) {
	if len(points) < 2 {
		return WindowTotals{}, ErrWindowTooFewPoints
	}
	t := WindowTotals{StreamMetrics: MetricsFromStreams(points)}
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
