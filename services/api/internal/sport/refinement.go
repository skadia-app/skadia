package sport

import "slices"

// IsRefinement reports whether specific is a more specific sport of the same
// family as the catch-all or family entry broad, such as kayaking for paddling.
// General training covers every sport without a segment group, gym machines
// included: services file what they do not know under it, but not a run or a
// ride.
func IsRefinement(broad, specific string) bool {
	if broad == specific {
		return false
	}
	if IsUnspecified(broad) || IsUnspecified(specific) {
		return false
	}
	broadDef, broadOK := GetSportDef(broad)
	specificDef, specificOK := GetSportDef(specific)
	if !broadOK || !specificOK {
		return false
	}
	if broadDef.Traits.ActivityForm != "fallback" && broadDef.Traits.ActivityForm != "family" {
		return false
	}
	if broad == "training" && specificDef.SegmentGroup == "generic" {
		return true
	}
	if specificDef.Traits.ActivityForm == "fallback" || specificDef.Traits.ActivityForm == "family" {
		return false
	}
	if broadDef.CategoryKey != specificDef.CategoryKey {
		return false
	}
	return traitsOverlap(broadDef.Traits.Environments, specificDef.Traits.Environments) ||
		traitsOverlap(broadDef.Traits.MovementFamilies, specificDef.Traits.MovementFamilies) ||
		traitsOverlap(broadDef.Traits.EquipmentFamilies, specificDef.Traits.EquipmentFamilies)
}

// IsSubTypeRefinement reports whether specific is a more specific form of the
// subtype broad of the same sport.
func IsSubTypeRefinement(sportType, broad, specific string) bool {
	return sportType == "cycling" && broad == "mountain" && specific == "downhill"
}

// HasIndoorForm reports whether a sport has a kind that is done indoors, such as
// running on a treadmill.
func HasIndoorForm(sportType string) bool {
	def, ok := GetSportDef(sportType)
	if !ok {
		return false
	}
	for subType := range def.SubTypes {
		if IsIndoor(sportType, subType) {
			return true
		}
	}
	return false
}

func traitsOverlap(a, b []string) bool {
	for _, left := range a {
		if left == "" || left == "generic" {
			continue
		}
		if slices.Contains(b, left) {
			return true
		}
	}
	return false
}
