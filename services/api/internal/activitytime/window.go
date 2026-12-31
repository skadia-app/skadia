// Package activitytime resolves recording windows independently of sample
// density. A summary supplies the timer amount. Transitions can locate it.
package activitytime

import (
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type Window struct {
	Start, End time.Time
	Timer      *int
}

type Source struct {
	Window
	Events []model.EventRecord
	// Exact is the timer before rounding. It refines the amount, not the
	// recording boundaries.
	Exact *time.Duration
}

func (w Window) Elapsed() int {
	if w.Start.IsZero() || w.End.Before(w.Start) {
		return 0
	}
	return seconds(w.End.Sub(w.Start))
}

func seconds(d time.Duration) int { return int(math.Round(d.Seconds())) }

// Known reports whether the window carries a valid device timer.
func (w Window) Known() bool {
	return w.Timer != nil && *w.Timer >= 0 && *w.Timer <= w.Elapsed()
}

func (w Window) Apply(data *model.ActivityData) {
	data.StartedAt, data.EndedAt = w.Start, w.End
	data.ElapsedTimeS = w.Elapsed()
	data.TimerTimeS = nil
	if w.Known() {
		data.TimerTimeS = w.Timer
	}
}

// Clip cannot prorate an unlocated timer. Only a summary consistent with
// the complete transition history can justify a partial reading.
func (w Window) Clip(start, end time.Time, events []model.EventRecord) Window {
	out := Window{Start: start, End: end}
	if !w.Known() || start.Before(w.Start) || end.After(w.End) || end.Before(start) {
		return out
	}
	if start.Equal(w.Start) && end.Equal(w.End) {
		return w
	}
	active, ok := w.active(events)
	if !ok {
		return out
	}
	var d time.Duration
	for _, a := range active {
		if a.Start.Before(start) {
			a.Start = start
		}
		if a.End.After(end) {
			a.End = end
		}
		if a.End.After(a.Start) {
			d += a.End.Sub(a.Start)
		}
	}
	out.Timer = new(seconds(d))
	return out
}

type span struct{ Start, End time.Time }

func (w Window) active(events []model.EventRecord) ([]span, bool) {
	if !w.Known() {
		return nil, false
	}
	if *w.Timer == 0 {
		return nil, true
	}
	if w.Elapsed() == *w.Timer {
		return []span{{w.Start, w.End}}, true
	}
	return w.activeTransitions(Transitions(events))
}

// TimerHistory returns ordered transitions and the state before the first
// one. Without transitions or a usable summary, the recording supplies the
// initial movement evidence. A contradictory partial summary cannot prove
// movement before the first transition.
func (w Window) TimerHistory(events []model.EventRecord) (transitions []model.EventRecord, stopped bool) {
	transitions = Transitions(events)
	if len(transitions) == 0 || !w.Known() {
		return transitions, false
	}
	if *w.Timer == 0 || *w.Timer == w.Elapsed() {
		return transitions, *w.Timer == 0
	}
	spans, ok := w.activeTransitions(transitions)
	return transitions, !ok || !spans[0].Start.Equal(w.Start)
}

func (w Window) activeTransitions(transitions []model.EventRecord) ([]span, bool) {
	if len(transitions) == 0 {
		return nil, false
	}
	// The first transition does not say whether the timer already ran before
	// it: a start can repeat a running timer or begin it. The summary decides.
	length := w.End.Sub(w.Start)
	for _, running := range []bool{true, false} {
		// The summary and transitions round separately. Even with that
		// tolerance, a partial timer needs both running and stopped time.
		if spans, d := w.spans(transitions, running); d > 0 && d < length && max(seconds(d)-*w.Timer, *w.Timer-seconds(d)) <= 1 {
			return spans, true
		}
	}
	return nil, false
}

// spans uses ordered timer transitions to locate activity, assuming the timer
// did or did not run at the start unless a transition before it tells.
func (w Window) spans(transitions []model.EventRecord, running bool) ([]span, time.Duration) {
	var spans []span
	var d time.Duration
	var since time.Time
	if running {
		since = w.Start
	}
	add := func(t time.Time) {
		if !since.IsZero() && t.After(since) {
			spans = append(spans, span{since, t})
			d += t.Sub(since)
		}
	}
	for _, e := range transitions {
		if e.Timestamp.Before(w.Start) {
			since = time.Time{}
			if e.EventType == 0 {
				since = w.Start
			}
			continue
		}
		if e.Timestamp.After(w.End) {
			break
		}
		if e.EventType == 0 {
			if since.IsZero() {
				since = e.Timestamp
			}
		} else {
			add(e.Timestamp)
			since = time.Time{}
		}
	}
	add(w.End)
	return spans, d
}

func Union(windows []Window) Window {
	inputs := make([]Source, len(windows))
	for i, w := range windows {
		inputs[i].Window = w
	}
	w, _ := Combine(inputs)
	return w
}

// Combine sums isolated summaries and unions simultaneous active intervals.
// Only a fully located result can supply transitions for a subsequent edit.
func Combine(sources []Source) (Window, []model.EventRecord) {
	return combine(sources, false)
}

// CombineRoundedLaps is for successive laps whose start clock can omit the
// fractional seconds present in their durations. Only boundaries consistent
// with that rounding can be reconciled. Use Combine for measured bounds.
func CombineRoundedLaps(laps []Source) (Window, []model.EventRecord) {
	return combine(laps, true)
}

func combine(sources []Source, roundedLaps bool) (Window, []model.EventRecord) {
	if len(sources) == 0 {
		return Window{}, nil
	}
	ordered := slices.Clone(sources)
	slices.SortFunc(ordered, func(a, b Source) int { return a.Start.Compare(b.Start) })
	var out Window
	known := true
	for _, s := range ordered {
		if s.Start.IsZero() || s.End.Before(s.Start) {
			known = false
			continue
		}
		if out.Start.IsZero() {
			out.Start = s.Start
		}
		if s.End.After(out.End) {
			out.End = s.End
		}
		known = known && s.Known()
	}
	if !known {
		return out, nil
	}
	var exact time.Duration
	var consecutive bool
	if roundedLaps {
		exact, consecutive = consecutiveTimer(ordered)
		if consecutive {
			joinConsecutive(ordered)
		}
	}
	var active, overlapping []span
	var isolated time.Duration
	located := true
	var latest time.Time
	for i, s := range ordered {
		overlaps := s.Start.Before(latest) || i+1 < len(ordered) && ordered[i+1].Start.Before(s.End)
		intervals, ok := s.active(s.Events)
		if !ok {
			if !consecutive && overlaps {
				return out, nil
			}
			located = false
		}
		if !consecutive {
			if overlaps {
				overlapping = append(overlapping, intervals...)
			} else if s.Exact != nil {
				isolated += *s.Exact
			} else {
				// No other recording can duplicate this timer. Keep the
				// reported amount, not the rounded transition estimate.
				isolated += time.Duration(*s.Timer) * time.Second
			}
		}
		if s.End.After(latest) {
			latest = s.End
		}
		active = append(active, intervals...)
	}
	merged, d := merge(active)
	if consecutive {
		out.Timer = new(min(out.Elapsed(), seconds(exact)))
	} else {
		_, overlapTimer := merge(overlapping)
		out.Timer = new(min(out.Elapsed(), seconds(isolated+overlapTimer)))
	}
	// Transitions that do not add up to the timer cannot locate it.
	if !located || max(seconds(d)-*out.Timer, *out.Timer-seconds(d)) > 1 {
		return out, nil
	}
	var transitions []model.EventRecord
	if len(merged) == 0 || merged[0].Start.After(out.Start) {
		transitions = append(transitions, model.EventRecord{Timestamp: out.Start, EventType: 4})
	}
	for _, a := range merged {
		transitions = append(transitions, model.EventRecord{Timestamp: a.Start}, model.EventRecord{Timestamp: a.End, EventType: 4})
	}
	return out, transitions
}

// consecutiveTimer sums exact timers when neighbouring laps do not overlap
// beyond the precision of their start clock.
func consecutiveTimer(ordered []Source) (time.Duration, bool) {
	var sum time.Duration
	var latest time.Time
	var latestContinuous bool
	for _, s := range ordered {
		if s.Exact == nil {
			return 0, false
		}
		continuous := s.Known() && s.Elapsed() == *s.Timer
		// Rounding can explain neighbouring continuous intervals. It cannot
		// establish whether an unlocated pause covers their overlap.
		if s.Start.Before(latest) && (!latestContinuous || !continuous || !roundedLapBoundary(s.Start, latest)) {
			return 0, false
		}
		sum += *s.Exact
		if s.End.After(latest) {
			latest, latestContinuous = s.End, continuous
		}
	}
	return sum, true
}

// roundedLapBoundary distinguishes a rounded start beside a fractional lap
// end from two distinct measured timestamps.
func roundedLapBoundary(start, end time.Time) bool {
	return start.Nanosecond() == 0 && end.Nanosecond() != 0 && start.Sub(end).Abs() < time.Second
}

// joinConsecutive reconciles rounded starts with fractional lap ends.
func joinConsecutive(ordered []Source) {
	var previous time.Time
	for i := range ordered {
		s := &ordered[i]
		length := s.End.Sub(s.Start)
		if s.Start.Nanosecond() == 0 && *s.Exact%time.Second != 0 && s.Elapsed() == *s.Timer && (length-*s.Exact).Abs() < time.Second {
			length = *s.Exact
		}
		if roundedLapBoundary(s.Start, previous) {
			s.Start = previous
		}
		s.End = s.Start.Add(length)
		previous = s.End
	}
}

func merge(spans []span) ([]span, time.Duration) {
	slices.SortFunc(spans, func(a, b span) int { return a.Start.Compare(b.Start) })
	merged := spans[:0]
	var d time.Duration
	for _, s := range spans {
		n := len(merged)
		if n == 0 || s.Start.After(merged[n-1].End) {
			d += s.End.Sub(s.Start)
			merged = append(merged, s)
		} else if s.End.After(merged[n-1].End) {
			d += s.End.Sub(merged[n-1].End)
			merged[n-1].End = s.End
		}
	}
	return merged, d
}

type Movement struct {
	Start, End time.Time
	Seconds    int
}

// Moving sums known movement, bounded by the covered time of each
// overlapping group. Gaps between groups cannot absorb duplicate hours.
func Moving(sources []Movement) int {
	ordered := slices.Clone(sources)
	slices.SortFunc(ordered, func(a, b Movement) int { return a.Start.Compare(b.Start) })
	var first time.Time
	var group Window
	var total, moving int
	for _, s := range ordered {
		if s.Start.IsZero() || !s.End.After(s.Start) {
			continue
		}
		if first.IsZero() {
			first = s.Start
		}
		if !s.Start.Before(group.End) {
			total += min(group.Elapsed(), moving)
			group, moving = Window{Start: s.Start, End: s.End}, 0
		}
		if s.End.After(group.End) {
			group.End = s.End
		}
		moving += min(seconds(s.End.Sub(s.Start)), max(0, s.Seconds))
	}
	// Adjacent subsecond groups can round up independently.
	return min((Window{Start: first, End: group.End}).Elapsed(), total+min(group.Elapsed(), moving))
}
