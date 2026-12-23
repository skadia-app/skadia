package workshop

import (
	"time"
)

// Opening covers all uses strictly before At for one target and metric.
// Source identifies the original record or method, even after an import.
type Opening struct {
	Target    Target    `json:"target"`
	At        time.Time `json:"at"`
	Value     float64   `json:"value"`
	Source    string    `json:"source"`
	Estimated bool      `json:"estimated"`
}
