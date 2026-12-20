package activitytime

import "time"

// StoredEndSQL is the SQL form of Stored's end for activities a.
const StoredEndSQL = `CASE WHEN a.ended_at > a.started_at THEN a.ended_at
	WHEN a.elapsed_time_s > 0 THEN a.started_at + a.elapsed_time_s * interval '1 second'
	ELSE a.started_at END`

// RecordedUntilSQL bounds the samples and events of activities a. A row that
// stores neither an end nor a duration has no bound.
const RecordedUntilSQL = `CASE WHEN a.ended_at IS NULL AND COALESCE(a.elapsed_time_s, 0) <= 0
	THEN 'infinity'::timestamptz ELSE ` + StoredEndSQL + ` END`

// Stored returns the window of an activity row. Old rows can lack the end or
// repeat the start as end although they carry a duration; the duration then
// supplies the end. known is false when the row stores neither.
func Stored(start time.Time, end *time.Time, elapsed, timer *int) (w Window, known bool) {
	w = Window{Start: start, End: start, Timer: timer}
	switch {
	case end != nil && end.After(start):
		w.End = *end
	case elapsed != nil && *elapsed > 0:
		w.End = start.Add(time.Duration(*elapsed) * time.Second)
	default:
		return w, end != nil || elapsed != nil && *elapsed == 0
	}
	return w, true
}
