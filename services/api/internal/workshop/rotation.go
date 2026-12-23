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

type RotationTransfer struct {
	PartID      string `json:"partId"`
	FromGroupID string `json:"fromGroupId"`
	ToGroupID   string `json:"toGroupId"`
}

type RotationChangePlan struct {
	Groups    []RotationGroup    `json:"groups"`
	Transfers []RotationTransfer `json:"transfers"`
}

type rotationPosition struct{ gear, slot string }

func (g RotationGroup) position() rotationPosition { return rotationPosition{g.GearID, g.Position} }

func (g RotationGroup) copy() RotationGroup {
	g.MemberIDs = append([]string{}, g.MemberIDs...)
	g.Order = slices.Clone(g.Order)
	g.Interval = movingInterval(g.Interval)
	return g
}

// ValidateRotationGroup checks the settings of a group and its position
// against the applied catalog. The parts that join it are checked by
// checkRotationJoins; mounting still requires a separate compatibility and
// availability check at its boundary.
func ValidateRotationGroup(registry catalog.Registry, definitions map[Target]AssemblyDefinition, g RotationGroup) error {
	if err := g.validate(); err != nil {
		return err
	}
	parent := definitions[Target{GearTarget, g.GearID}].withCatalogLayout(registry)
	slot, ok := rotationSlot(registry, parent, g.Position)
	if !ok || slot.Availability(parent.Options) == "excluded" {
		return fmt.Errorf("position %q does not support rotation", g.Position)
	}
	return nil
}

// RotationMemberIssue explains why a part cannot join a group, or what is
// still open about a part that can.
type RotationMemberIssue struct {
	PartID   string
	Code     string
	Blocking bool
	// Speeds is the number the part has and DriveSpeeds the one the group's
	// drive runs, for a mismatch between them.
	Speeds, DriveSpeeds float64
}

// checkRotationJoins checks the parts a change adds to a group. Only a
// confirmed part of the right type that is in stock or at the group's gear
// may join. The numbers of speeds decide by themselves whether it fits; a
// part without one can join and names what is missing. Members the group
// already had are not asked again, so its settings stay editable.
func checkRotationJoins(at RotationBoundary, g RotationGroup, joined []string) []RotationMemberIssue {
	parent := at.Definitions[Target{GearTarget, g.GearID}].resolve(at.Registry).withCatalogLayout(at.Registry)
	slot, _ := rotationSlot(at.Registry, parent, g.Position)
	part := func(id string) AssemblyDefinition { return at.Definitions[Target{PartTarget, id}].resolve(at.Registry) }
	place := func(id string) Availability { return at.Lifecycle.At(Target{PartTarget, id}, at.At) }
	var mounted, members []AssemblyDefinition
	for _, id := range g.MemberIDs {
		if slices.Contains(joined, id) {
			continue
		}
		members = append(members, part(id))
		if place(id).GearID == g.GearID {
			mounted = append(mounted, part(id))
		}
	}
	drive := rotationSpeed(slot, parent, mounted, members)
	var issues []RotationMemberIssue
	for _, id := range joined {
		d, a := part(id), place(id)
		add := func(code string, blocking bool) {
			issues = append(issues, RotationMemberIssue{PartID: id, Code: code, Blocking: blocking, Speeds: d.speeds(), DriveSpeeds: drive})
		}
		switch {
		case d.TypeKey == "":
			add("rotationUnconfirmed", true)
			continue
		case !rotationType(at.Registry, d) || !d.matches(at.Registry, slot.ComponentType):
			add("incompatibleType", true)
			continue
		}
		switch {
		case a.State == StatusRetired || a.State == StatusConsumed:
			add("rotationRetired", true)
		case a.ParentID != "":
			add("rotationInAssembly", true)
		case a.GearID != "" && a.GearID != g.GearID || a.PresumedGearID != "" && a.PresumedGearID != g.GearID:
			add("rotationMountedElsewhere", true)
		case a.GearID == "" && a.PresumedGearID == "" && !a.Free:
			add("rotationPlaceUnknown", true)
		}
		if slot.SpeedAttribute == "" {
			continue
		}
		switch speeds := d.speeds(); {
		case speeds == 0:
			add("unknownSpeed", false)
		case !positiveInteger(speeds):
			add("invalidSpeed", true)
		case drive == 0:
			drive = speeds
		case speeds != drive:
			add("incompatibleSpeed", true)
		}
	}
	return issues
}

// speeds is the number of speeds a part records, or 0 without one.
func (d AssemblyDefinition) speeds() float64 {
	if d.Defaults == nil {
		return 0
	}
	return d.Numbers[d.Defaults.SpeedAttribute]
}

// rotationSpeed is the number of speeds a rotation's drive runs: the one of
// the gear, else that of the mounted member, else the one that all members
// with a number share. It is 0 while none of them decides it.
func rotationSpeed(slot catalog.WorkshopSlot, parent AssemblyDefinition, mounted, members []AssemblyDefinition) float64 {
	if slot.SpeedAttribute == "" {
		return 0
	}
	if v, configured := parent.Numbers[slot.SpeedAttribute]; configured {
		return v
	}
	for _, group := range [][]AssemblyDefinition{mounted, members} {
		shared, agreed := 0., true
		for _, d := range group {
			v := d.speeds()
			if !positiveInteger(v) {
				continue
			}
			agreed = agreed && (shared == 0 || shared == v)
			shared = v
		}
		if agreed && shared != 0 {
			return shared
		}
	}
	return 0
}

// RotationSettlesSpeed reports whether an open number of speeds at a mount is
// answered by the rotation there. Gear without one runs what the members of
// its group share; joining the group confirmed it, so a swap between them has
// nothing left to ask.
func (p Projection) RotationSettlesSpeed(issue AssemblyIssue) bool {
	if issue.Code != "unknownSpeed" || issue.Parent.Kind != GearTarget {
		return false
	}
	i := slices.IndexFunc(p.Rotations, func(g RotationGroup) bool {
		return g.GearID == issue.Parent.ID && g.Position == issue.Slot && slices.Contains(g.MemberIDs, issue.PartID)
	})
	if i < 0 {
		return false
	}
	parent := p.Definitions[issue.Parent]
	slot, known := parent.slot(issue.Slot)
	var members []AssemblyDefinition
	for _, id := range p.Rotations[i].MemberIDs {
		members = append(members, p.Definitions[Target{PartTarget, id}])
	}
	speeds := p.Definitions[Target{PartTarget, issue.PartID}].speeds()
	return known && speeds != 0 && speeds == rotationSpeed(slot, parent, nil, members)
}

func rotationSlot(registry catalog.Registry, parent AssemblyDefinition, position string) (catalog.WorkshopSlot, bool) {
	slot, ok := parent.slot(position)
	return slot, ok && !slot.Multiple && rotationType(registry, AssemblyDefinition{
		Target: Target{Kind: PartTarget}, TypeKey: slot.ComponentType,
	})
}

// rotationSlots lists the positions of the parent's layout that can hold a
// rotation in its current configuration.
func rotationSlots(registry catalog.Registry, parent AssemblyDefinition) []catalog.WorkshopSlot {
	if parent.Template == nil {
		return nil
	}
	var slots []catalog.WorkshopSlot
	for _, s := range parent.Template.Slots {
		if slot, ok := rotationSlot(registry, parent, s.Key); ok && slot.Availability(parent.Options) != "excluded" {
			slots = append(slots, slot)
		}
	}
	return slots
}

// RotationPositions names the positions of gear that can hold a rotation, by
// its own layout or, without one, by the catalog's.
func RotationPositions(registry catalog.Registry, gear AssemblyDefinition) []string {
	var keys []string
	for _, slot := range rotationSlots(registry, gear.withCatalogLayout(registry)) {
		keys = append(keys, slot.Key)
	}
	return keys
}

func rotationType(registry catalog.Registry, part AssemblyDefinition) bool {
	part = part.resolve(registry)
	return part.Target.Kind == PartTarget && part.Defaults != nil &&
		part.Defaults.Behavior == catalog.BehaviorReusable && part.Defaults.RotationMeasurement != ""
}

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

// PlanRotationChange projects the result and identifies each membership
// transfer for confirmation. The caller validates account ownership and
// binds approval to the same snapshot used for the rest of the preview.
func PlanRotationChange(groups []RotationGroup, change RotationChange) (RotationChangePlan, error) {
	if err := validateRotations(groups); err != nil {
		return RotationChangePlan{}, err
	}
	g := change.Group.copy()
	plan := RotationChangePlan{
		Groups:    make([]RotationGroup, 0, len(groups)),
		Transfers: make([]RotationTransfer, 0),
	}
	if change.Kind == DissolveRotation {
		for _, old := range groups {
			if old.ID != g.ID {
				plan.Groups = append(plan.Groups, old.copy())
			}
		}
		if len(plan.Groups) == len(groups) {
			return RotationChangePlan{}, fmt.Errorf("unknown rotation group %q", g.ID)
		}
		return plan, nil
	}
	if change.Kind != SetRotation {
		return RotationChangePlan{}, fmt.Errorf("unknown rotation change %q", change.Kind)
	}
	if err := g.validate(); err != nil {
		return RotationChangePlan{}, err
	}
	incoming := make(map[string]bool, len(g.MemberIDs))
	for _, id := range g.MemberIDs {
		incoming[id] = true
	}
	replaced := false
	for _, old := range groups {
		switch {
		case old.ID == g.ID:
			if old.position() != g.position() {
				return RotationChangePlan{}, fmt.Errorf("cannot change the position of rotation %q", g.ID)
			}
			plan.Groups = append(plan.Groups, g)
			replaced = true
			continue
		case old.position() == g.position():
			return RotationChangePlan{}, fmt.Errorf("position %q already has rotation %q", g.Position, old.ID)
		}

		removed := func(id string) bool { return incoming[id] }
		for _, id := range old.MemberIDs {
			if removed(id) {
				plan.Transfers = append(plan.Transfers, RotationTransfer{id, old.ID, g.ID})
			}
		}
		old = old.copy()
		old.MemberIDs = slices.DeleteFunc(old.MemberIDs, removed)
		old.Order = slices.DeleteFunc(old.Order, removed)
		plan.Groups = append(plan.Groups, old)
	}
	if !replaced {
		plan.Groups = append(plan.Groups, g)
	}
	return plan, nil
}
