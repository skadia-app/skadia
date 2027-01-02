package routing

// Indexed by the four-bit smoothness field. Unknown and good surfaces
// carry no surcharge. A rough road matters more on narrow tyres, while
// even a mountain bike should rarely take the last two rideable grades.
func smoothnessCosts(profile string) [16]float32 {
	// intermediate, bad, very_bad, horrible, very_horrible, impassable
	switch profile {
	case "mtb":
		return [16]float32{3: 0, .15, 1, 4, 10, costBlocked}
	case "gravel":
		return [16]float32{3: .05, .5, 2, 6, 12, costBlocked}
	case "trekking":
		return [16]float32{3: .1, 1, 3, 8, 15, costBlocked}
	case "road":
		return [16]float32{3: .5, 3, 8, 15, 20, costBlocked}
	default:
		return [16]float32{}
	}
}
