package model

import (
	"encoding/json"
	"errors"
	"slices"
)

// Counting holds the recording's own choices. True means the area counts.
// Reads include every area. A partial update only touches the keys supplied.
type Counting map[string]bool

// Excluded reports an explicit exclusion. An absent choice in a partial
// snapshot must not turn into an exclusion.
func (c Counting) Excluded(area string) bool {
	counts, present := c[area]
	return present && !counts
}

// CountingAreas also defines the order of the stored flags and the editor.
// The old statistics switch covered only the first five areas.
var CountingAreas = [...]string{"totals", "load", "records", "segments", "places", "heatmap", "gear"}
var LegacyStatsAreas = CountingAreas[:5:5]

// CountingColumn accepts only known areas, including when input came from a rule.
func CountingColumn(area string) string {
	if !slices.Contains(CountingAreas[:], area) {
		return ""
	}
	return "exclude_from_" + area
}

func LegacyCounting(excludeStats, excludeHeatmap bool) Counting {
	counts := Counting{"heatmap": !excludeHeatmap, "gear": true}
	for _, area := range LegacyStatsAreas {
		counts[area] = !excludeStats
	}
	return counts
}

// Reject nulls: silently decoding them as false would exclude a recording.
func (c *Counting) UnmarshalJSON(data []byte) error {
	var raw map[string]*bool
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw == nil {
		return errors.New("expected a counting object")
	}
	counts := make(Counting, len(raw))
	for area, enabled := range raw {
		if CountingColumn(area) == "" || enabled == nil {
			return errors.New("invalid counting area or value")
		}
		counts[area] = *enabled
	}
	*c = counts
	return nil
}
