package workshop

import (
	"time"
)

// RotationBaseline records the explicitly resolved group settings at takeover.
// The original cached member flags and counters stay in LegacyEvidence.
type RotationBaseline struct {
	At     time.Time       `json:"at"`
	Groups []RotationGroup `json:"groups"`
}
