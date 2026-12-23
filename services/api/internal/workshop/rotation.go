package workshop

import (
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

type RotationInterval struct {
	Metric Metric  `json:"metric"`
	Limit  float64 `json:"limit"`
}

// Validate accepts a positive limit in a metric rotations can use, including
// recorded limits on elapsed time. A group without a limit has no interval at
// all; no reader substitutes one.
func (i RotationInterval) Validate() error {
	if !gearmetrics.LimitMetric(i.Metric).Is(gearmetrics.Rotation) || !validBalance(i.Metric, i.Limit) || i.Limit == 0 {
		return fmt.Errorf("invalid rotation interval of %v in %q", i.Limit, i.Metric)
	}
	return nil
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

type RotationChangeKind string

const (
	CreateRotation   RotationChangeKind = "create"
	SetRotation      RotationChangeKind = "set"
	DissolveRotation RotationChangeKind = "dissolve"
	// DismissRotation leaves a review point of the takeover as it is.
	DismissRotation RotationChangeKind = "dismiss"
)

// A set replaces the group's settings and membership. Dissolve identifies
// the group by ID. Dismiss names a review point instead of a group. All of
// them leave mounts and other workshop history untouched.
type RotationChange struct {
	Kind      RotationChangeKind `json:"kind"`
	Group     RotationGroup      `json:"group"`
	Approvals []RotationApproval `json:"approvals,omitempty"`
	Point     *RotationPoint     `json:"point,omitempty"`
}

// RotationPoint is the review point a dismissal refers to: the older record
// of a rotation or of one of its members, and what was unclear about it.
type RotationPoint struct {
	LegacyReference
	Code string `json:"code"`
}

type RotationApproval struct {
	PartID      string `json:"partId"`
	FromGroupID string `json:"fromGroupId"`
	FromLegacy  bool   `json:"fromLegacy,omitempty"`
}

type rotationPosition struct{ gear, slot string }

func (g RotationGroup) position() rotationPosition { return rotationPosition{g.GearID, g.Position} }

func (g RotationGroup) validate() error {
	if g.ID == "" || g.GearID == "" || g.Position == "" {
		return fmt.Errorf("rotation requires an ID, gear and position")
	}
	if g.Interval != nil {
		if err := g.Interval.Validate(); err != nil {
			return fmt.Errorf("rotation %q: %w", g.ID, err)
		}
	}
	if !catalog.Unique(g.MemberIDs) {
		return fmt.Errorf("invalid rotation members for %q", g.ID)
	}
	if len(g.Order) > 0 {
		if len(g.Order) != len(g.MemberIDs) || !catalog.Unique(g.Order) {
			return fmt.Errorf("rotation order must list every member once for %q", g.ID)
		}
		for _, id := range g.Order {
			if !slices.Contains(g.MemberIDs, id) {
				return fmt.Errorf("rotation order includes part %q outside group %q", id, g.ID)
			}
		}
	}
	return nil
}

func validateRotations(groups []RotationGroup) error {
	ids := make(map[string]bool, len(groups))
	positions := make(map[rotationPosition]bool, len(groups))
	members := make(map[string]string)
	for _, g := range groups {
		if err := g.validate(); err != nil {
			return err
		}
		if ids[g.ID] || positions[g.position()] {
			return fmt.Errorf("duplicate rotation group or position for %q", g.ID)
		}
		ids[g.ID], positions[g.position()] = true, true
		for _, id := range g.MemberIDs {
			if prev := members[id]; prev != "" {
				return fmt.Errorf("part %q is in both rotation groups %q and %q", id, prev, g.ID)
			}
			members[id] = g.ID
		}
	}
	return nil
}
