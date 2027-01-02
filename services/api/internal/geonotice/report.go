package geonotice

import (
	"slices"
	"time"
)

// Report is what an avalanche report says besides its texts.
type Report struct {
	Published *time.Time `json:"published,omitempty"`
	Ratings   []Rating   `json:"ratings"`
	Problems  []Problem  `json:"problems"`
	// NoLevel is the reason why there is no danger level for the map.
	NoLevel NoLevel `json:"no_level,omitempty"`
	// UnknownRegions are regions of the report whose outline Skadia lacks.
	UnknownRegions []string `json:"unknown_regions,omitempty"`
}

// NoLevel says why a danger level is missing.
type NoLevel string

const (
	// The service gives no level: no report for the region, no rating, or no
	// snow.
	NoReport NoLevel = "no_report"
	NotRated NoLevel = "not_rated"
	NoSnow   NoLevel = "no_snow"
	// There may be a level that Skadia cannot show: the rating is unreadable,
	// or the service has changed its regions.
	Unreadable NoLevel = "unreadable"
	OldRegions NoLevel = "old_regions"
)

// Rating is a danger level and where and when it applies.
type Rating struct {
	Level   int     `json:"level"` // 1 to 5, 0 with NoLevel
	NoLevel NoLevel `json:"no_level,omitempty"`
	Step    string  `json:"step,omitempty"` // "-", "=" or "+" within the level
	Band
}

// Problem is a typical avalanche problem and where and when it exists.
type Problem struct {
	Type    string   `json:"type"`
	Aspects []string `json:"aspects"`
	Band
}

// Band limits a statement by altitude and time of day.
type Band struct {
	// Above and Below are meters or "treeline", "" without a limit.
	Above string `json:"above,omitempty"`
	Below string `json:"below,omitempty"`
	// Time is "all_day", "earlier" or "later". No report says when "later"
	// begins.
	Time string `json:"time,omitempty"`
	// Unclear: the report has a limit that Skadia cannot read. Without it the
	// statement would seem to apply everywhere and all day.
	Unclear bool `json:"unclear,omitempty"`
}

// level is the highest level that the report states anywhere and at any time
// of the day, 0 when there is none to show.
func (r *Report) level() int {
	if r == nil || r.NoLevel != "" {
		return 0
	}
	highest := 0
	for _, rating := range r.Ratings {
		highest = max(highest, rating.Level)
	}
	return highest
}

// setNoLevel records why the ratings give no level. One unreadable rating is
// enough: it can be the highest.
func (r *Report) setNoLevel() {
	has := func(n NoLevel) bool {
		return slices.ContainsFunc(r.Ratings, func(rating Rating) bool { return rating.NoLevel == n })
	}
	switch {
	case len(r.Ratings) == 0, has(Unreadable):
		r.NoLevel = Unreadable
	case r.level() > 0:
	case has(NotRated):
		r.NoLevel = NotRated
	default:
		r.NoLevel = NoSnow
	}
}
