package workshop

import (
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// RotationBaseline records the explicitly resolved group settings at takeover.
// The original cached member flags and counters stay in LegacyEvidence.
type RotationBaseline struct {
	At     time.Time       `json:"at"`
	Groups []RotationGroup `json:"groups"`
}

func (b *RotationBaseline) Validate(takeover time.Time) error {
	if b.At.IsZero() || !b.At.Equal(takeover) {
		return fmt.Errorf("invalid rotation takeover time")
	}
	for _, group := range b.Groups {
		if !group.Legacy {
			return fmt.Errorf("rotation %q lacks its legacy identity", group.ID)
		}
	}
	return validateRotations(b.Groups)
}

func (c *RotationChange) Validate(op Operation) error {
	if c == nil || op.Kind != "rotation" || op.Target.Kind != GearTarget || op.Target.ID == "" {
		return fmt.Errorf("invalid rotation command target or payload")
	}
	g := c.Group
	if (c.Kind == DismissRotation) != (c.Point != nil) {
		return fmt.Errorf("only a dismissal names a review point")
	}
	if !g.CreatedAt.IsZero() || g.GearID != "" && g.GearID != op.Target.ID {
		return fmt.Errorf("invalid rotation command gear or creation time")
	}
	switch c.Kind {
	case CreateRotation:
		if g.ID != "" || g.Legacy {
			return fmt.Errorf("rotation creation uses the original operation ID")
		}
		g.ID = op.ID
	case SetRotation:
	case DissolveRotation:
		if g.ID == "" || g.Position != "" || g.Name != "" || g.Interval != nil ||
			len(g.MemberIDs) != 0 || len(g.Order) != 0 || len(c.Approvals) != 0 {
			return fmt.Errorf("dissolution requires only the group identity")
		}
		return nil
	case DismissRotation:
		if g.ID != "" || g.Legacy || g.Position != "" || g.Name != "" || g.Interval != nil ||
			len(g.MemberIDs) != 0 || len(g.Order) != 0 || len(c.Approvals) != 0 {
			return fmt.Errorf("a dismissal requires only its review point")
		}
		if p := c.Point; p.ID == "" || p.Kind != legacyRotationGroup && p.Kind != legacyRotationMember ||
			LegacyPointOf(p.Code).Subject != LegacyRotationPoint {
			return fmt.Errorf("unknown rotation review point")
		}
		return nil
	default:
		return fmt.Errorf("unknown rotation action %q", c.Kind)
	}
	g.GearID = op.Target.ID
	if err := g.validate(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, approve := range c.Approvals {
		if approve.PartID == "" || approve.FromGroupID == "" || seen[approve.PartID] || !slices.Contains(g.MemberIDs, approve.PartID) {
			return fmt.Errorf("invalid rotation transfer approval")
		}
		seen[approve.PartID] = true
	}
	return nil
}

// RotationBoundary is the applied technical state and the place of every
// part at the instant of a proposed operation.
type RotationBoundary struct {
	At          time.Time
	Registry    catalog.Registry
	Definitions map[Target]AssemblyDefinition
	Lifecycle   Lifecycle
}
