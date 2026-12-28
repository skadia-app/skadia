package tasks

import (
	"errors"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// Schedule kinds.
const (
	KindInterval = "interval"
	KindCalendar = "calendar"
	KindOnce     = "once"
	KindEvent    = "event"
	// KindManual has no timing of its own: its next_run_at is set only by
	// a request (run-now, or a rule action that starts the schedule).
	KindManual = "manual"
)

// Calendar frequencies.
const (
	FreqDaily   = "daily"
	FreqWeekly  = "weekly"
	FreqMonthly = "monthly"
)

// MinIntervalSeconds is the smallest interval a schedule may have.
const MinIntervalSeconds = 60

const anchorLayout = "2006-01-02"

// Timing is the API shape of a schedule's timing (§4.10).
type Timing struct {
	Kind            string     `json:"kind"`
	IntervalSeconds int        `json:"interval_seconds,omitempty"`
	Frequency       string     `json:"frequency,omitempty"`
	Every           int        `json:"every,omitempty"`  // default 1
	Anchor          string     `json:"anchor,omitempty"` // YYYY-MM-DD
	Weekday         int        `json:"weekday,omitempty"`
	Day             int        `json:"day,omitempty"`
	Time            string     `json:"time,omitempty"` // HH:MM
	Timezone        string     `json:"timezone,omitempty"`
	RunAt           *time.Time `json:"run_at,omitempty"`
	EventKey        string     `json:"event_key,omitempty"`
}

// ErrInvalidTiming wraps every timing validation error.
var ErrInvalidTiming = errors.New("invalid timing")

func timingErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidTiming, fmt.Sprintf(format, args...))
}

// Normalize clears fields that do not belong to the kind and fills defaults:
// every = 1, the zone (defaultZone) for calendar timings without one, and the
// anchor (the day of now in the timing's zone) for rhythms with every > 1.
func (t Timing) Normalize(defaultZone string, now time.Time) Timing {
	out := Timing{Kind: t.Kind}
	switch t.Kind {
	case KindInterval:
		out.IntervalSeconds = t.IntervalSeconds
	case KindCalendar:
		out.Frequency = t.Frequency
		out.Every = max(t.Every, 1)
		out.Anchor = t.Anchor
		out.Time = t.Time
		out.Timezone = t.Timezone
		if out.Timezone == "" {
			out.Timezone = defaultZone
		}
		if out.Timezone == "" {
			out.Timezone = "UTC"
		}
		switch t.Frequency {
		case FreqWeekly:
			out.Weekday = t.Weekday
		case FreqMonthly:
			out.Day = t.Day
		}
		if out.Every > 1 && out.Anchor == "" {
			if loc, err := timezone.Load(out.Timezone); err == nil {
				out.Anchor = now.In(loc).Format(anchorLayout)
			}
		}
	case KindOnce:
		out.RunAt = t.RunAt
		out.Timezone = t.Timezone
	case KindEvent:
		out.EventKey = t.EventKey
	case KindManual:
		// No timing fields.
	}
	return out
}

// Validate checks a normalized timing. Errors wrap ErrInvalidTiming.
func (t Timing) Validate() error {
	switch t.Kind {
	case KindInterval:
		if t.IntervalSeconds < MinIntervalSeconds {
			return timingErr("interval_seconds must be at least %d", MinIntervalSeconds)
		}
		if t.IntervalSeconds > 366*24*3600 {
			return timingErr("interval_seconds must be at most one year")
		}
	case KindCalendar:
		switch t.Frequency {
		case FreqDaily:
		case FreqWeekly:
			if t.Weekday < 1 || t.Weekday > 7 {
				return timingErr("weekday must be 1-7")
			}
		case FreqMonthly:
			if t.Day < 1 || t.Day > 31 {
				return timingErr("day must be 1-31")
			}
		default:
			return timingErr("frequency must be daily, weekly or monthly")
		}
		if t.Every < 0 || t.Every > 99 {
			return timingErr("every must be 1-99")
		}
		if _, _, err := parseClock(t.Time); err != nil {
			return timingErr("time: %v", err)
		}
		if t.Timezone == "" {
			return timingErr("timezone is required")
		}
		if _, err := timezone.Load(t.Timezone); err != nil {
			return timingErr("unknown timezone %q", t.Timezone)
		}
		if t.Anchor != "" {
			if _, err := time.Parse(anchorLayout, t.Anchor); err != nil {
				return timingErr("anchor must be YYYY-MM-DD")
			}
		} else if t.Every > 1 {
			return timingErr("anchor is required when every > 1")
		}
	case KindOnce:
		if t.RunAt == nil || t.RunAt.IsZero() {
			return timingErr("run_at is required")
		}
		if t.Timezone != "" {
			if _, err := timezone.Load(t.Timezone); err != nil {
				return timingErr("unknown timezone %q", t.Timezone)
			}
		}
	case KindEvent:
		if t.EventKey == "" {
			return timingErr("event_key is required")
		}
	case KindManual:
	default:
		return timingErr("kind must be interval, calendar, once, event or manual")
	}
	return nil
}

// parseClock parses "HH:MM" (also accepts "HH:MM:SS" as stored by PostgreSQL).
func parseClock(s string) (hour, minute int, err error) {
	for _, layout := range []string{"15:04", "15:04:05"} {
		if tm, perr := time.Parse(layout, s); perr == nil {
			return tm.Hour(), tm.Minute(), nil
		}
	}
	return 0, 0, fmt.Errorf("%q is not HH:MM", s)
}

// NextRun returns the first run time of spec strictly after after. The zero
// time means "no next run" (once already past, event and manual schedules).
// spec must be valid (Validate).
//
// Calendar rules work by local calendar date: each candidate date yields one
// instant; a local time skipped by a DST change moves to the first valid
// instant after the gap, an ambiguous one takes its first occurrence.
func NextRun(spec Timing, after time.Time) (time.Time, error) {
	switch spec.Kind {
	case KindInterval:
		if spec.IntervalSeconds <= 0 {
			return time.Time{}, timingErr("interval_seconds missing")
		}
		return after.Add(time.Duration(spec.IntervalSeconds) * time.Second), nil
	case KindOnce:
		if spec.RunAt != nil && spec.RunAt.After(after) {
			return *spec.RunAt, nil
		}
		return time.Time{}, nil
	case KindEvent, KindManual:
		return time.Time{}, nil
	case KindCalendar:
		return nextCalendar(spec, after)
	}
	return time.Time{}, timingErr("unknown kind %q", spec.Kind)
}

// NextRuns returns up to n successive run times after after.
func NextRuns(spec Timing, after time.Time, n int) ([]time.Time, error) {
	out := make([]time.Time, 0, n)
	cur := after
	for range n {
		next, err := NextRun(spec, cur)
		if err != nil {
			return nil, err
		}
		if next.IsZero() {
			break
		}
		out = append(out, next)
		cur = next
	}
	return out, nil
}

// civil is a calendar date without zone.
type civil struct {
	y int
	m time.Month
	d int
}

func civilOf(t time.Time) civil { return civil{t.Year(), t.Month(), t.Day()} }

func (c civil) utc() time.Time            { return time.Date(c.y, c.m, c.d, 0, 0, 0, 0, time.UTC) }
func (c civil) addDays(n int) civil       { return civilOf(c.utc().AddDate(0, 0, n)) }
func (c civil) before(o civil) bool       { return c.utc().Before(o.utc()) }
func daysBetween(a, b civil) int          { return int(b.utc().Sub(a.utc()).Hours() / 24) }
func isoWeekday(c civil) int              { return (int(c.utc().Weekday())+6)%7 + 1 }
func monthIndex(c civil) int              { return c.y*12 + int(c.m) - 1 }
func daysInMonth(y int, m time.Month) int { return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day() }
func civilFromMonthIndex(idx, day int) civil {
	y, m := idx/12, time.Month(idx%12+1)
	return civil{y, m, min(day, daysInMonth(y, m))}
}
func maxCivil(a, b civil) civil {
	if a.before(b) {
		return b
	}
	return a
}

func nextCalendar(spec Timing, after time.Time) (time.Time, error) {
	// Validate rejects an unknown zone; a stored one must not stop the schedule.
	_, loc := timezone.Resolve(spec.Timezone)
	hour, minute, err := parseClock(spec.Time)
	if err != nil {
		return time.Time{}, timingErr("time: %v", err)
	}
	every := max(spec.Every, 1)
	var anchor *civil
	if spec.Anchor != "" {
		a, perr := time.Parse(anchorLayout, spec.Anchor)
		if perr != nil {
			return time.Time{}, timingErr("anchor must be YYYY-MM-DD")
		}
		c := civilOf(a)
		anchor = &c
	}
	// One day of slack before the local date of after: an instant built for
	// the previous date can still lie after `after` around a DST shift.
	start := civilOf(after.In(loc)).addDays(-1)
	if anchor != nil {
		start = maxCivil(start, *anchor)
	}

	next := candidateGenerator(spec, every, anchor, start)
	// Bounded: 99 months of rhythm is at most ~3000 days; a few hundred
	// candidates are enough for any valid spec.
	for range 1000 {
		date := next()
		inst := localInstant(date, hour, minute, loc)
		if inst.After(after) {
			return inst, nil
		}
	}
	return time.Time{}, timingErr("no run time found")
}

// candidateGenerator yields candidate dates >= start in ascending order.
func candidateGenerator(spec Timing, every int, anchor *civil, start civil) func() civil {
	switch spec.Frequency {
	case FreqDaily:
		cur := start
		if anchor != nil && every > 1 {
			k := 0
			if d := daysBetween(*anchor, start); d > 0 {
				k = (d + every - 1) / every
			}
			cur = anchor.addDays(k * every)
		}
		step := 1
		if anchor != nil {
			step = every
		}
		return func() civil {
			c := cur
			cur = cur.addDays(step)
			return c
		}
	case FreqWeekly:
		// Monday of the week containing the reference date.
		ref := start
		if anchor != nil {
			ref = *anchor
		}
		refMonday := ref.addDays(-(isoWeekday(ref) - 1))
		step := 1
		if anchor != nil {
			step = every
		}
		k := 0
		if d := daysBetween(refMonday, start); d > 0 {
			k = d / 7 / step
		}
		return func() civil {
			for {
				c := refMonday.addDays(k*step*7 + spec.Weekday - 1)
				k++
				if c.before(start) {
					continue
				}
				return c
			}
		}
	default: // monthly
		ref := start
		if anchor != nil {
			ref = *anchor
		}
		refIdx := monthIndex(ref)
		step := 1
		if anchor != nil {
			step = every
		}
		k := 0
		if d := monthIndex(start) - refIdx; d > 0 {
			k = d / step
		}
		return func() civil {
			for {
				c := civilFromMonthIndex(refIdx+k*step, spec.Day)
				k++
				if c.before(start) {
					continue
				}
				return c
			}
		}
	}
}

// localInstant builds the instant of wall time hour:minute on date in loc.
// A skipped wall time resolves to the end of the gap; an ambiguous one to its
// first occurrence.
func localInstant(date civil, hour, minute int, loc *time.Location) time.Time {
	wall := time.Date(date.y, date.m, date.d, hour, minute, 0, 0, time.UTC)
	// Date chooses one of the two zones around a skipped or repeated wall
	// time. Inspect the actual adjacent transitions, not a UTC-centered
	// sample that may miss the transition in a far-offset zone.
	guess := time.Date(date.y, date.m, date.d, hour, minute, 0, 0, loc)
	start, end := guess.ZoneBounds()
	for _, transition := range []time.Time{start, end} {
		if transition.IsZero() {
			continue
		}
		_, before := transition.Add(-time.Nanosecond).Zone()
		_, after := transition.Zone()
		beforeWall := transition.UTC().Add(time.Duration(before) * time.Second)
		afterWall := transition.UTC().Add(time.Duration(after) * time.Second)
		if !wall.Before(beforeWall) && wall.Before(afterWall) {
			// Forward jump: the first valid instant follows the gap.
			return transition.UTC()
		}
		if !wall.Before(afterWall) && wall.Before(beforeWall) {
			// Backward jump: choose the occurrence before the transition.
			return wall.Add(-time.Duration(before) * time.Second)
		}
	}
	return guess.UTC()
}
