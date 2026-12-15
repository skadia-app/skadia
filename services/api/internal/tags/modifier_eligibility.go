package tags

// ModifierActivityState captures the minimal activity state required to decide
// whether a system modifier tag action is valid for an activity.
type ModifierActivityState struct {
	SportType string
	IsVirtual bool
}

// ModifierTagActionAllowed evaluates whether adding or removing a tag with
// (isSystem, systemCode) is valid for the given activity state.
//
// When allowed is false, reason is a stable machine-readable code shared by
// rule execution guards and dry-run previews:
//   - "ineligible_sport": modifier tag is restricted to a different sport_type
//     (e.g. is_electric requires cycling)
//   - "protected_modifier": modifier tag cannot be removed via tag removal
//     (e.g. is_virtual on virtual activities)
func ModifierTagActionAllowed(action string, isSystem bool, systemCode string, state ModifierActivityState) (allowed bool, reason string) {
	if !isSystem || systemCode == "" {
		return true, ""
	}
	sync, ok := SystemTagSyncByModifierKey(systemCode)
	if !ok {
		return true, ""
	}
	switch action {
	case "add_tag":
		if sync.OnlySportType != "" && state.SportType != sync.OnlySportType {
			return false, "ineligible_sport"
		}
	case "remove_tag", "remove_tag_retract":
		if sync.ModifierKey == "is_virtual" && state.IsVirtual {
			return false, "protected_modifier"
		}
	}
	return true, ""
}
