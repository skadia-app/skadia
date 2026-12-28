package catalog

// Bike positions have independent capacity even when several component
// types use the same seat or a custom layout chooses different local names.
const (
	BikeLeft    = "shift_lever_left"
	BikeRight   = "shift_lever_right"
	BikeCrank   = "crank_arms"
	BikeBracket = "bottom_bracket"
	BikeShifter = "shift_lever"
)

// BikeFamilies is shared with the generated editor catalog. The first
// matching type in the component's ancestry determines the family.
func BikeFamilies() map[string]string {
	return map[string]string{
		"bike.shift_lever":       BikeShifter,
		"bike.trigger":           BikeShifter,
		"bike.shift_brake_lever": BikeShifter,
		"bike.crank_arms":        BikeCrank,
		"bike.bottom_bracket":    BikeBracket,
	}
}
