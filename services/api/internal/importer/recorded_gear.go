package importer

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// AssignRecordedGear gives each part of a recording the gear that the source
// names for the recording as a whole. Gear made for the sport of a single part
// is assigned to it if the source is certain about the gear. Gear that fits
// several parts stays a candidate of each for the account to decide, or with
// the recording if the account cannot be asked. Parts that already have gear
// keep it. rest is the gear that belongs to the recording as a whole, so its
// use is never counted twice. open reports whether gear stays unassigned
// without the account being asked.
func AssignRecordedGear(parts []*model.ActivityData, gears []model.Gear, certain, canAsk bool) (rest []string, open bool) {
	settled := make([]bool, len(parts))
	for i, part := range parts {
		settled[i] = len(part.ImportGearIDs) > 0
	}
	for _, item := range gears {
		if slices.ContainsFunc(parts, func(p *model.ActivityData) bool { return slices.Contains(p.ImportGearIDs, item.ID) }) {
			continue
		}
		fits := false
		var free []*model.ActivityData
		for i, part := range parts {
			if gear.MadeForSport(item.EffectiveSportPredicates, part.SportType, part.SubType) {
				fits = true
				if !settled[i] {
					free = append(free, part)
				}
			}
		}
		switch {
		case !fits, certain && !canAsk && len(free) > 1:
			rest = append(rest, item.ID)
		case certain && len(free) == 1:
			free[0].ImportGearIDs = append(free[0].ImportGearIDs, item.ID)
			free[0].ImportGearUnavailable = false
		default:
			for _, part := range free {
				ProposeRecordedGear(part, item.ID)
			}
			open = open || !canAsk || len(free) == 0
		}
	}
	return rest, open
}

// ProposeRecordedGear leaves the choice between the gear to the account.
func ProposeRecordedGear(part *model.ActivityData, gearIDs ...string) {
	if len(gearIDs) == 0 {
		return
	}
	part.ImportGearCandidates = append(part.ImportGearCandidates, gearIDs...)
	part.ImportGearUnavailable = len(part.ImportGearIDs) == 0
}
