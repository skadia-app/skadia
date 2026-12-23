package workshop

import (
	"cmp"
	"errors"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

var errLegacyRotationInterval = errors.New("ambiguous or invalid legacy rotation interval")

// LegacyInterval holds the interval columns of a legacy rotation. Older
// records use one of the two plain limits, newer ones a metric with a value.
type LegacyInterval struct {
	Metric Metric
	Value  *float64
	KM, HM *float64
}

// Decode returns the one interval the columns state, nil when they state
// none, and an error when they contradict each other or hold no usable limit.
// A limit recorded on elapsed time is measured on moving time.
func (l LegacyInterval) Decode() (*RotationInterval, error) {
	var interval RotationInterval
	switch {
	case l.Metric != "" && l.Value != nil:
		interval = RotationInterval{l.Metric, *l.Value}
	case l.Metric != "" || l.Value != nil:
		return nil, errLegacyRotationInterval
	case l.KM == nil && l.HM == nil:
		return nil, nil
	case l.HM == nil:
		interval = RotationInterval{DistanceM, *l.KM * 1000}
	case l.KM == nil:
		interval = RotationInterval{ElevationGainM, *l.HM}
	default:
		return nil, errLegacyRotationInterval
	}
	if interval.Validate() != nil {
		return nil, errLegacyRotationInterval
	}
	return movingInterval(&interval), nil
}

// Legacy states the interval in every column that can hold it.
func (i RotationInterval) Legacy() LegacyInterval {
	l := LegacyInterval{Metric: i.Metric, Value: new(i.Limit)}
	switch i.Metric {
	case DistanceM:
		l.KM = new(i.Limit / 1000)
	case ElevationGainM:
		l.HM = new(i.Limit)
	}
	return l
}

func (g LegacyRotation) interval() (*RotationInterval, error) {
	return LegacyInterval{Metric: g.Metric, Value: g.Interval, KM: g.IntervalKM, HM: g.IntervalHM}.Decode()
}

// legacyGroup is one recorded rotation with its members by position. The
// dating of the swaps and the takeover of the group read the same members
// and reach their own decisions on them.
type legacyGroup struct {
	LegacyRotation
	members []legacyGroupMember
}

type legacyGroupMember struct {
	LegacyMember
	// misplaced marks a position that does not follow the one before.
	misplaced bool
	// shared marks a part that more than one membership claims.
	shared bool
}

func (e LegacyEvidence) rotationGroups() []legacyGroup {
	claims := map[string]int{}
	members := map[string][]legacyGroupMember{}
	for _, m := range e.Members {
		claims[m.PartID]++
		members[m.GroupID] = append(members[m.GroupID], legacyGroupMember{LegacyMember: m})
	}
	groups := make([]legacyGroup, 0, len(e.Rotations))
	for _, g := range e.Rotations {
		list := members[g.ID]
		slices.SortFunc(list, func(a, b legacyGroupMember) int {
			return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
		})
		last := 0
		for i := range list {
			list[i].misplaced = list[i].Position <= last
			list[i].shared = claims[list[i].PartID] > 1
			last = list[i].Position
		}
		groups = append(groups, legacyGroup{LegacyRotation: g, members: list})
	}
	return groups
}

// ImportLegacyRotations accepts unambiguous membership and one drive
// position. Legacy active flags, last-swapped times and accumulated member
// counts are evidence only. They never establish a mount or turn balance.
func ImportLegacyRotations(report LegacyReport, registry catalog.Registry, definitions map[Target]AssemblyDefinition) (*RotationBaseline, []LegacyConflict, error) {
	baseline := &RotationBaseline{At: report.At, Groups: []RotationGroup{}}
	timeline, err := BuildTimeline(report.Baseline)
	if err != nil {
		return nil, nil, err
	}
	positions := make(map[string]map[string][]Span)
	for _, s := range timeline.Effective {
		byGear := positions[s.PartID]
		if byGear == nil {
			byGear = make(map[string][]Span)
			positions[s.PartID] = byGear
		}
		byGear[s.GearID] = append(byGear[s.GearID], s)
	}
	var conflicts []LegacyConflict
	conflict := func(target Target, ref LegacyReference, code string) {
		conflicts = append(conflicts, LegacyConflict{Target: target, Record: ref, Code: code, Source: ref.Kind})
	}
	got := make([]RotationGroup, 0, len(report.Evidence.Rotations))
	countAt := make(map[rotationPosition]int)
	for _, src := range report.Evidence.rotationGroups() {
		target := Target{GearTarget, src.GearID}
		ref := LegacyReference{legacyRotationGroup, src.ID}
		parent := definitions[target]
		position := takeOverRotationPosition(registry, parent, src.GearID, src.members, positions)
		if src.ID == "" || src.GearID == "" || position == "" {
			conflict(target, ref, "rotation_position_unresolved")
			continue
		}
		g := RotationGroup{ID: src.ID, GearID: src.GearID, Position: position, Name: src.Name, Legacy: true}
		g.Interval, err = src.interval()
		if err != nil {
			conflict(target, ref, "rotation_interval_unresolved")
		}
		slot, _ := rotationSlot(registry, parent, position)
		orderKnown := true
		for _, member := range src.members {
			memberRef := LegacyReference{legacyRotationMember, member.ID}
			part := definitions[Target{PartTarget, member.PartID}]
			if member.shared || !rotationType(registry, part) || !part.matches(registry, slot.ComponentType) {
				conflict(target, memberRef, "rotation_membership_unresolved")
				continue
			}
			if member.misplaced {
				orderKnown = false
				conflict(target, memberRef, "rotation_order_unresolved")
			}
			g.MemberIDs = append(g.MemberIDs, member.PartID)
		}
		if orderKnown {
			g.Order = slices.Clone(g.MemberIDs)
		}
		got = append(got, g)
		countAt[g.position()]++
	}
	for _, g := range got {
		if countAt[g.position()] != 1 {
			conflict(Target{GearTarget, g.GearID}, LegacyReference{legacyRotationGroup, g.ID}, "rotation_position_conflict")
			continue
		}
		baseline.Groups = append(baseline.Groups, g)
	}
	return baseline, conflicts, validateRotations(baseline.Groups)
}

func takeOverRotationPosition(registry catalog.Registry, parent AssemblyDefinition, gearID string, members []legacyGroupMember, positions map[string]map[string][]Span) string {
	candidates := rotationSlots(registry, parent)
	if len(candidates) == 1 {
		return candidates[0].Key
	}
	found := ""
	for _, member := range members {
		for _, span := range positions[member.PartID][gearID] {
			if !slices.ContainsFunc(candidates, func(s catalog.WorkshopSlot) bool { return s.Key == span.Position }) {
				continue
			}
			if found != "" && found != span.Position {
				return ""
			}
			found = span.Position
		}
	}
	return found
}
