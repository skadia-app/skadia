package garmin

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Export versions use ISO strings, epoch milliseconds, or calendar components.
// Keep optional fields raw until needed so an unfamiliar fallback never
// invalidates a record with an authoritative timestamp.
func exportTimeText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var text string
		_ = json.Unmarshal(raw, &text)
		return strings.TrimSpace(text)
	}
	if raw[0] == '[' {
		var c []int
		if json.Unmarshal(raw, &c) != nil {
			return ""
		}
		switch len(c) {
		case 3:
			return fmt.Sprintf("%04d-%02d-%02d", c[0], c[1], c[2])
		case 6, 7:
			ts := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d", c[0], c[1], c[2], c[3], c[4], c[5])
			if len(c) == 7 {
				ts += fmt.Sprintf(".%09d", c[6])
			}
			return ts
		}
		return ""
	}
	return string(raw)
}

func parseGarminTime(s string) (time.Time, error) {
	return parseExportInstant(s, time.UTC)
}

func parseExportInstant(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms > 0 {
		if len(s) == 10 {
			return time.Unix(ms, 0).UTC(), nil
		}
		if len(s) == 12 || len(s) == 13 {
			return time.UnixMilli(ms).UTC(), nil
		}
	}
	wall, err := time.Parse("2006-01-02T15:04:05", s)
	if err != nil {
		return time.Time{}, err
	}
	return localInstant(wall, loc), nil
}

// wall holds validated wall-clock fields in UTC. Using the pre-transition
// offset picks the earlier occurrence in a fold and shifts a missing time
// forward by the size of the gap. Explicit offsets bypass this conversion.
func localInstant(wall time.Time, loc *time.Location) time.Time {
	if loc == nil || loc == time.UTC {
		return wall
	}
	t := time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), loc)
	start, end := t.ZoneBounds()
	for _, change := range []time.Time{start, end} {
		if change.IsZero() {
			continue
		}
		_, before := change.Add(-time.Second).Zone()
		_, after := change.Zone()
		delta := wall.Unix() - change.Unix()
		if int64(min(before, after)) <= delta && delta < int64(max(before, after)) {
			return wall.Add(-time.Duration(before) * time.Second)
		}
	}
	return t.UTC()
}

// exportDay returns the day of a field that holds an instant or a date. An
// instant counts for its day in loc.
func exportDay(raw json.RawMessage, loc *time.Location) string {
	text := exportTimeText(raw)
	if d, err := time.Parse(time.DateOnly, text); err == nil {
		return d.Format(time.DateOnly)
	}
	if at, err := parseGarminTime(text); err == nil {
		return at.In(loc).Format(time.DateOnly)
	}
	return ""
}

// exportCalendarDay returns the day of a field that names a local day. A time
// in it is local already, so its offset does not move the day.
func exportCalendarDay(raw json.RawMessage) string {
	if at, err := time.Parse(time.RFC3339Nano, exportTimeText(raw)); err == nil {
		return at.Format(time.DateOnly)
	}
	return exportDay(raw, time.UTC)
}

func observationTime(absolute, local json.RawMessage, loc *time.Location) time.Time {
	if t, err := parseGarminTime(exportTimeText(absolute)); err == nil {
		return t
	}
	t, _ := parseExportInstant(exportTimeText(local), loc)
	return t
}

// exportMeasurement is when something was measured, and the key that recognizes
// it in another export. The legacy ones are those of earlier versions.
type exportMeasurement struct {
	instant   time.Time
	key       string
	legacy    time.Time
	legacyKey string
}

func instantKey(at time.Time) string { return "instant:" + at.Format(time.RFC3339Nano) }

// weightMeasurement places a weight that the platform names with this time in UTC,
// in an archive or its list. Exactly midnight means that only the day is known. It
// is placed at noon of the account, and each day is one measurement.
func weightMeasurement(at time.Time, loc *time.Location) exportMeasurement {
	if !at.Equal(at.Truncate(24 * time.Hour)) {
		return exportMeasurement{instant: at, key: instantKey(at)}
	}
	return exportMeasurement{instant: localInstant(at.Add(12*time.Hour), loc), key: "date:" + at.Format(time.DateOnly), legacy: at, legacyKey: instantKey(at)}
}

func (w *garminWeight) measurement(loc *time.Location) (exportMeasurement, error) {
	raw := cmp.Or(exportTimeText(w.TimestampGMT), exportTimeText(w.Date))
	at, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		if at, err = parseGarminTime(raw); err != nil {
			return exportMeasurement{}, err
		}
	}
	return weightMeasurement(at, loc), nil
}

func pressureMeasurement(timestamp, calendar json.RawMessage, loc *time.Location) (exportMeasurement, error) {
	raw := exportTimeText(calendar)
	wall, wallErr := time.Parse("2006-01-02T15:04:05", raw)
	if t, err := parseGarminTime(exportTimeText(timestamp)); err == nil {
		m := exportMeasurement{instant: t, key: instantKey(t)}
		if wallErr == nil {
			m.legacy = wall.Truncate(time.Second)
		}
		return m, nil
	}
	if wallErr != nil {
		return exportMeasurement{}, wallErr
	}
	instant := localInstant(wall, loc)
	return exportMeasurement{instant: instant, key: "wall:" + wall.Format(time.RFC3339Nano), legacy: wall.Truncate(time.Second)}, nil
}
