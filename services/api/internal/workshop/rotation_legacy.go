package workshop

import (
	"cmp"
	"slices"
)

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
