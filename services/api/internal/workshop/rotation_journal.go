package workshop

import (
	"cmp"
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

func (c *RotationChange) Remap(resolve ReferenceMapper) error {
	r := remapper{resolve: resolve}
	if c.Point != nil {
		r.records(&c.Point.LegacyReference)
	}
	r.ref(GearTarget, &c.Group.GearID)
	if c.Group.Legacy {
		r.ref(legacyRotationGroup, &c.Group.ID)
	}
	r.refs(PartTarget, c.Group.MemberIDs)
	r.refs(PartTarget, c.Group.Order)
	for i := range c.Approvals {
		a := &c.Approvals[i]
		r.ref(PartTarget, &a.PartID)
		if a.FromLegacy {
			r.ref(legacyRotationGroup, &a.FromGroupID)
		}
	}
	return r.err
}

func (b *RotationBaseline) Remap(resolve ReferenceMapper) error {
	for i := range b.Groups {
		change := RotationChange{Kind: SetRotation, Group: b.Groups[i]}
		if err := change.Remap(resolve); err != nil {
			return err
		}
		b.Groups[i] = change.Group
	}
	return nil
}

type rotationVersion struct {
	groupID string
	change  RotationChange
}

func rotationVersions(j decodedJournal) (map[string]rotationVersion, error) {
	versions := make(map[string]rotationVersion)
	for _, op := range j.recorded {
		previous, found := versions[op.Supersedes]
		if op.Kind != "rotation" {
			if found && op.Kind != "cancel" {
				return nil, fmt.Errorf("rotation replaced by unrelated action")
			}
			continue
		}
		change := *j.effects[op.ID].Rotation
		change.Group.Interval = movingInterval(change.Group.Interval)
		id := cmp.Or(change.Group.ID, op.ID)
		if op.Supersedes != "" {
			if !found || previous.change.Kind != change.Kind ||
				previous.change.Group.Legacy != change.Group.Legacy ||
				change.Kind != CreateRotation && previous.groupID != id {
				return nil, fmt.Errorf("incompatible rotation correction")
			}
			id = previous.groupID
		}
		versions[op.ID] = rotationVersion{groupID: id, change: change}
	}
	return versions, nil
}

// PlanRotationOperation plans settings and the exact transfers from the state
// immediately before op. stableID is the root operation ID for a corrected
// creation. Changes to group settings cannot create or modify any mount.
func PlanRotationOperation(groups []RotationGroup, op Operation, change RotationChange, stableID string) (RotationChangePlan, []RotationApproval, error) {
	if err := change.Validate(op); err != nil {
		return RotationChangePlan{}, nil, err
	}
	if change.Kind == DismissRotation {
		return RotationChangePlan{Groups: groups}, nil, nil
	}
	create := change.Kind == CreateRotation
	g := &change.Group
	g.GearID = op.Target.ID
	if create {
		g.ID = cmp.Or(stableID, op.ID)
		g.CreatedAt = op.At
		change.Kind = SetRotation
	}
	old := slices.IndexFunc(groups, func(got RotationGroup) bool { return got.ID == g.ID })
	if create && old >= 0 || !create && (old < 0 || groups[old].GearID != g.GearID || groups[old].Legacy != g.Legacy) {
		return RotationChangePlan{}, nil, fmt.Errorf("rotation %q does not match the target", g.ID)
	}
	if old >= 0 {
		g.CreatedAt = groups[old].CreatedAt
	}
	plan, err := PlanRotationChange(groups, change)
	if err != nil {
		return plan, nil, err
	}
	legacy := make(map[string]bool, len(groups))
	for _, group := range groups {
		legacy[group.ID] = group.Legacy
	}
	needed := make([]RotationApproval, 0, len(plan.Transfers))
	for _, move := range plan.Transfers {
		needed = append(needed, RotationApproval{move.PartID, move.FromGroupID, legacy[move.FromGroupID]})
	}
	return plan, needed, nil
}

// RotationPreview reports the settings and transfers induced by a proposed
// operation at its effective boundary. A nil Group indicates dissolution.
type RotationPreview struct {
	Group     *RotationGroup     `json:"group,omitempty"`
	Approvals []RotationApproval `json:"approvals,omitempty"`
	// Issues concern the parts the operation adds to the group.
	Issues []RotationMemberIssue `json:"-"`
}

// RotationBoundary is the applied technical state and the place of every
// part at the instant of a proposed operation.
type RotationBoundary struct {
	At          time.Time
	Registry    catalog.Registry
	Definitions map[Target]AssemblyDefinition
	Lifecycle   Lifecycle
}

// previewRotations plans all proposed versions together against their
// chronological predecessors. The caller binds the returned approvals to
// preview decisions and persists them only when those decisions are accepted.
// boundary resolves the state the added parts are checked against.
func previewRotations(j decodedJournal, baseline *RotationBaseline, proposed map[string]bool,
	boundary func(Operation) RotationBoundary) ([]RotationGroup, map[string]RotationPreview, error) {
	previews := make(map[string]RotationPreview, len(proposed))
	groups, err := replayRotations(j, baseline, func(op Operation, v rotationVersion, before []RotationGroup, plan RotationChangePlan, approvals []RotationApproval) (bool, error) {
		if !proposed[op.ID] {
			return false, nil
		}
		preview := RotationPreview{Approvals: approvals}
		if v.change.Kind == CreateRotation || v.change.Kind == SetRotation {
			same := func(g RotationGroup) bool { return g.ID == v.groupID }
			g := plan.Groups[slices.IndexFunc(plan.Groups, same)]
			at := boundary(op)
			if err := ValidateRotationGroup(at.Registry, at.Definitions, g); err != nil {
				return false, err
			}
			joined := slices.Clone(g.MemberIDs)
			if i := slices.IndexFunc(before, same); i >= 0 {
				joined = slices.DeleteFunc(joined, func(id string) bool { return slices.Contains(before[i].MemberIDs, id) })
			}
			preview.Issues = checkRotationJoins(at, g, joined)
			preview.Group = &g
		}
		previews[op.ID] = preview
		return true, nil
	})
	return groups, previews, err
}

// replayRotations replays only the effective journal versions in boundary
// order. preview plans the transfers of a change that is not confirmed yet.
func replayRotations(j decodedJournal, baseline *RotationBaseline,
	preview func(Operation, rotationVersion, []RotationGroup, RotationChangePlan, []RotationApproval) (bool, error)) ([]RotationGroup, error) {
	versions, err := rotationVersions(j)
	if err != nil {
		return nil, err
	}
	var groups []RotationGroup
	if baseline != nil {
		if err := baseline.Validate(baseline.At); err != nil {
			return nil, err
		}
		for _, group := range baseline.Groups {
			groups = append(groups, group.copy())
		}
	}
	for _, op := range j.active {
		if op.Kind != "rotation" {
			continue
		}
		if baseline != nil && op.At.Before(baseline.At) {
			return nil, contradiction(fmt.Errorf("rotation change predates takeover"), op.entry())
		}
		v := versions[op.ID]
		plan, approvals, err := PlanRotationOperation(groups, op, v.change, v.groupID)
		if err != nil {
			return nil, contradiction(err, op.entry())
		}
		if preview != nil {
			pending, err := preview(op, v, groups, plan, approvals)
			if err != nil {
				return nil, err
			}
			if pending && len(v.change.Approvals) == 0 {
				groups = plan.Groups
				continue
			}
		}
		// An earlier change can alter the transfers this recorded operation
		// confirmed. Name it, so a preview shows it as a contradicting
		// follow-up event instead of failing the whole account.
		if len(approvals) != len(v.change.Approvals) {
			return nil, &DependentOperationError{OperationID: op.ID, Reason: "rotation transfers have incomplete or stale approval"}
		}
		for _, required := range approvals {
			if !slices.Contains(v.change.Approvals, required) {
				return nil, &DependentOperationError{OperationID: op.ID, Reason: fmt.Sprintf("rotation transfer for %q has no matching approval", required.PartID)}
			}
		}
		groups = plan.Groups
	}
	return groups, nil
}

func (p Projection) rotationBaseline() *RotationBaseline {
	if p.Legacy != nil {
		return p.Legacy.Rotations
	}
	return nil
}

// SetsRotation reports whether an entry changes a rotation. A dismissed
// review point leaves every one as it is.
func (p Projection) SetsRotation(op Operation) bool {
	c := p.journal.effects[op.ID].Rotation
	return op.Kind == "rotation" && (c == nil || c.Kind != DismissRotation)
}

// RotationPointDismissed reports whether the user left a review point as it
// is; without a code any point about the record counts.
func (p Projection) RotationPointDismissed(ref LegacyReference, code string) bool {
	return slices.ContainsFunc(p.Operations, func(op Operation) bool {
		c := p.journal.effects[op.ID].Rotation
		return c != nil && c.Point != nil && c.Point.LegacyReference == ref && (code == "" || c.Point.Code == code)
	})
}

func (p Projection) raises(gear Target, point RotationPoint) bool {
	return p.Legacy != nil && slices.ContainsFunc(p.Legacy.Conflicts, func(c LegacyConflict) bool {
		return p.holder(c.Target) == p.holder(gear) && c.Record == point.LegacyReference && c.Code == point.Code
	})
}

func (p Projection) hasRotations() bool {
	if b := p.rotationBaseline(); b != nil && len(b.Groups) > 0 {
		return true
	}
	return slices.ContainsFunc(p.journal.recorded, func(op Operation) bool { return op.Kind == "rotation" })
}

// PreviewRotationChanges is the only replay mode that allows unconfirmed
// transfers. Replaying a committed journal always requires exact approvals.
func PreviewRotationChanges(history []Operation, proposed map[string]bool, registry catalog.Registry) (Projection, map[string]RotationPreview, error) {
	p, err := replayInventoryAndCare(history)
	if err != nil {
		return p, nil, err
	}
	for _, op := range p.journal.active {
		if c := p.journal.effects[op.ID].Rotation; proposed[op.ID] && c != nil && c.Kind == DismissRotation && !p.raises(op.Target, *c.Point) {
			return p, nil, fmt.Errorf("no review point %q about %q", c.Point.Code, c.Point.ID)
		}
	}
	groups, plans, err := previewRotations(p.journal, p.rotationBaseline(), proposed, func(op Operation) RotationBoundary {
		defs := map[Target]AssemblyDefinition{}
		for t := range p.Identities {
			if i := p.IdentityAt(t, op.At); i != nil {
				defs[t] = i.Definition
			}
		}
		return RotationBoundary{At: op.At, Registry: registry, Definitions: defs, Lifecycle: p.Lifecycle}
	})
	p.Rotations = groups
	return p, plans, err
}
