package editor

import (
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Timing holds the original evidence needed to cut a recording. TCX
// summaries can identify the timer of a retained lap even without events.
type Timing struct {
	Window  activitytime.Window
	Events  []model.EventRecord
	TCXLaps []model.LapRecord
}

// ParsedTiming must be captured before narrowing the parsed window.
func ParsedTiming(data *model.ActivityData) Timing {
	t := Timing{
		Window: activitytime.Window{Start: data.StartedAt, End: data.EndedAt, Timer: data.TimerTimeS},
		Events: data.Events,
	}
	if data.FileFormat == "tcx" {
		t.TCXLaps = data.Laps
	}
	return t
}

// ClipTimer only partitions an ambiguous TCX timer if the individual lap
// summaries account for all of it. A lap with unlocated pauses cannot be
// split in proportion to its duration.
func (t Timing) ClipTimer(start, end time.Time) *int {
	if start.Before(t.Window.Start) || end.After(t.Window.End) {
		return nil
	}
	if clipped := t.Window.Clip(start, end, t.Events); clipped.Timer != nil {
		return clipped.Timer
	}
	// Laps can be too short to round one by one, and their starts often count
	// whole seconds.
	var total, kept float64
	matched := false
	last := t.Window.Start
	for _, lap := range t.TCXLaps {
		seconds := int(math.Round(lap.TotalTimerTimeS))
		part := activitytime.Window{Start: lap.StartTime, End: lap.EndTime, Timer: &seconds}
		if part.Start.Add(time.Second).Before(last) || part.End.Before(part.Start) || part.End.After(t.Window.End) || seconds < 0 || seconds > part.Elapsed() {
			return nil
		}
		total += lap.TotalTimerTimeS
		last = part.End
		if !part.Start.Before(end) || !part.End.After(start) {
			continue
		}
		if !lap.HasTimer {
			return nil
		}
		matched = true
		from, to := part.Start, part.End
		if from.Before(start) {
			from = start
		}
		if to.After(end) {
			to = end
		}
		if from.Equal(part.Start) && to.Equal(part.End) {
			kept += lap.TotalTimerTimeS
			continue
		}
		clipped := part.Clip(from, to, nil)
		if clipped.Timer == nil {
			return nil
		}
		kept += float64(*clipped.Timer)
	}
	if !matched || (t.Window.Timer != nil && math.Abs(total-float64(*t.Window.Timer)) > 1) {
		return nil
	}
	timer, elapsed := int(math.Round(kept)), (activitytime.Window{Start: start, End: end}).Elapsed()
	if timer > elapsed+1 {
		return nil
	}
	timer = min(timer, elapsed)
	return &timer
}

// Within excludes detached samples without dropping a pause at either edge.
func (w Window) Within(bounds activitytime.Window) Window {
	if bounds.Start.IsZero() || !bounds.End.After(bounds.Start) {
		return w
	}
	if w.From == nil || w.From.Before(bounds.Start) {
		w.From = &bounds.Start
	}
	if w.To == nil || w.To.After(bounds.End) {
		w.To = &bounds.End
	}
	return w
}
