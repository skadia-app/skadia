package editor

import (
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// DraftTrim returns the trim an edit draft asks for: its trim_start,
// trim_end and crop entries, applied in order as ApplyEdits does, snapped to
// the stream points they were picked from. ok is false when the draft holds
// no trim. A nil bound is not trimmed.
//
// The editor shows the whole stored recording and stores a trim bound as the
// timestamp of the picked point, cut to whole milliseconds. A start bound
// snaps to the first point at or after it, an end bound to the last point
// before the next millisecond, so the trim keeps the points' full precision.
// A bound beyond every point is kept as written.
func DraftTrim(edits []Edit, points []model.StreamPoint) (start, end *time.Time, ok bool, err error) {
	parse := func(field string, v *string) (*time.Time, error) {
		if v == nil {
			return nil, nil
		}
		t, err := time.Parse(time.RFC3339Nano, *v)
		if err != nil {
			return nil, fmt.Errorf("draft %s %q: %w", field, *v, err)
		}
		return &t, nil
	}
	for _, e := range edits {
		switch e.Type {
		case "trim_start":
			t, err := parse("trim_start", e.Timestamp)
			if err != nil {
				return nil, nil, false, err
			}
			if t != nil {
				start, ok = snapStart(*t, points), true
			}
		case "trim_end":
			t, err := parse("trim_end", e.Timestamp)
			if err != nil {
				return nil, nil, false, err
			}
			if t != nil {
				end, ok = snapEnd(*t, points), true
			}
		case "crop":
			from, err := parse("crop from_utc", e.FromUTC)
			if err != nil {
				return nil, nil, false, err
			}
			to, err := parse("crop to_utc", e.ToUTC)
			if err != nil {
				return nil, nil, false, err
			}
			if from == nil || to == nil {
				continue
			}
			if s := snapStart(*from, points); start == nil || s.After(*start) {
				start = s
			}
			if t := snapEnd(*to, points); end == nil || t.Before(*end) {
				end = t
			}
			ok = true
		}
	}
	return start, end, ok, nil
}

// RecordedTrimDraft returns the draft entries that select the part an activity
// covers after its recorded edits, nil if none of them is a trim.
func RecordedTrimDraft(recorded []AuditEdit) ([]Edit, error) {
	if !slices.ContainsFunc(recorded, func(e AuditEdit) bool { return e.Type == AuditEditTrim }) {
		return nil, nil
	}
	w, _, err := ResolveWindow(recorded)
	if err != nil {
		return nil, err
	}
	from, to := w.From.UTC().Format(time.RFC3339Nano), w.To.UTC().Format(time.RFC3339Nano)
	return []Edit{{Type: "trim_start", Timestamp: &from}, {Type: "trim_end", Timestamp: &to}}, nil
}

func snapStart(t time.Time, points []model.StreamPoint) *time.Time {
	for _, p := range points {
		if !p.Time.Before(t) {
			v := p.Time
			return &v
		}
	}
	return &t
}

func snapEnd(t time.Time, points []model.StreamPoint) *time.Time {
	limit := t.Truncate(time.Millisecond).Add(time.Millisecond)
	for _, point := range slices.Backward(points) {
		if point.Time.Before(limit) {
			v := point.Time
			return &v
		}
	}
	return &t
}
