package dataimport

import (
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// healthProvenance checks the recorded sources (metric_meta) of an imported
// health row. A field without a valid entry counts as a value of unknown
// origin, so a damaged or edited export can neither break later imports nor
// outrank them. It returns nil if nothing valid remains.
func healthProvenance(row map[string]any, now time.Time) any {
	meta, ok := row["metric_meta"].(map[string]any)
	if !ok {
		return nil
	}
	limit := now.Add(24 * time.Hour)
	out := map[string]any{}
	for key, value := range meta {
		valid := false
		switch key {
		case "fit_offset":
			seconds, ok := value.(float64)
			valid = ok && seconds == math.Trunc(seconds) && math.Abs(seconds) <= 14*3600
		case "date_only":
			_, valid = value.(bool)
		case "key":
			_, valid = value.(string)
		default:
			_, column := row[key]
			entry, ok := value.(map[string]any)
			valid = column && ok && validHealthReading(entry, limit)
		}
		if valid {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// validHealthReading reports whether merge_health_metrics can compare entry.
func validHealthReading(entry map[string]any, limit time.Time) bool {
	if source, _ := entry["source"].(string); source == "" {
		return false
	}
	for part, value := range entry {
		ok := false
		switch part {
		case "source":
			ok = true
		case "at":
			var micros float64
			micros, ok = value.(float64)
			ok = ok && micros == math.Trunc(micros) && micros <= float64(limit.UnixMicro())
		case "export":
			state, _ := value.(string)
			at, valid := model.ValidExportState(state)
			ok = valid && !at.After(limit)
		case "pos":
			pos, isList := value.([]any)
			if isList && len(pos) == 2 {
				_, name := pos[0].(string)
				_, record := pos[1].(float64)
				ok = name && record
			}
		case "provisional", "legacy", "placeholder":
			ok = value == true
		}
		if !ok {
			return false
		}
	}
	return true
}
