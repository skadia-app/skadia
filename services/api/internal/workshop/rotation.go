package workshop

import (
	"time"
)

type RotationInterval struct {
	Metric Metric  `json:"metric"`
	Limit  float64 `json:"limit"`
}

type RotationGroup struct {
	ID        string            `json:"id"`
	GearID    string            `json:"gearId"`
	Position  string            `json:"position"`
	Name      string            `json:"name,omitempty"`
	Legacy    bool              `json:"legacy,omitempty"`
	CreatedAt time.Time         `json:"createdAt,omitzero"`
	MemberIDs []string          `json:"memberIds"`
	Order     []string          `json:"order,omitempty"`
	Interval  *RotationInterval `json:"interval,omitempty"`
}
