package geonotice

import "time"

// Warning keeps the source's wording and rating separate from the map's
// shared display level.
type Warning struct {
	Level       int       `json:"level"`
	Severity    string    `json:"severity"`
	Advance     bool      `json:"advance"`
	Published   time.Time `json:"published"`
	Language    string    `json:"language"`
	Event       string    `json:"event"`
	Headline    string    `json:"headline"`
	Description string    `json:"description"`
	Instruction string    `json:"instruction"`
}

// Elevation is the range above sea level, in metres. An omitted bound
// means the service specifies no restriction on that side.
type Elevation struct {
	Above int `json:"above,omitempty"`
	Below int `json:"below,omitempty"`
}

func (n *Notice) level() int {
	if n.Weather != nil {
		return n.Weather.Level
	}
	return n.Report.level()
}
