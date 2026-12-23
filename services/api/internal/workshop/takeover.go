package workshop

import (
	"time"
)

// Takeover retains the original evidence and accepted starting points.
// Period results and current usage are always rebuilt from the activity rows.
type Takeover struct {
	Rotations *RotationBaseline `json:"rotations,omitempty"`
	Inventory []Identity        `json:"inventory,omitempty"`
	At        time.Time         `json:"at"`
	Evidence  LegacyEvidence    `json:"evidence"`
	Baseline  []Change          `json:"baseline"`
	Statuses  []LegacyStatus    `json:"statuses"`
	Openings  []LegacyOpening   `json:"openings"`
	Conflicts []LegacyConflict  `json:"conflicts"`
	// CostDefaults complete legacy amounts; Evidence keeps the source rows.
	CostDefaults []LegacyCostDefault `json:"costDefaults,omitempty"`
}
