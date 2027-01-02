package routing

// ProfileForSport returns the name of the usual routing profile of a sport.
func ProfileForSport(sportType string, subType *string) string {
	if sportType != "cycling" {
		return "hiking"
	}
	if subType != nil {
		switch *subType {
		case "mountain", "downhill":
			return "mtb"
		case "gravel_cycling":
			return "gravel"
		case "road":
			return "road"
		}
	}
	return "trekking"
}
