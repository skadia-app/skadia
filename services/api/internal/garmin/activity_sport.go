package garmin

import (
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ListedSport maps Garmin Connect's activity type, also to a sport without
// details.
func ListedSport(rawActivityType string) (importer.SportSnapshot, bool) {
	normalized := strings.ToLower(strings.TrimSpace(rawActivityType))
	for _, raw := range []string{normalized, strings.TrimSuffix(normalized, "_v2")} {
		resolved, err := sport.ResolveSport(sport.ResolveInput{Source: sport.SourceGarminCourse, RawSport: raw})
		if err != nil || !resolved.Resolved {
			continue
		}
		modifiers := sport.ApplyModifierPatch(sport.ModifierValues{}, resolved.Patch)
		return importer.SportSnapshot{
			Sport:      resolved.Tuple.SportType,
			SubType:    resolved.Tuple.SubType,
			IsElectric: modifiers.IsElectric,
			IsIndoor:   modifiers.IsIndoor,
			IsVirtual:  modifiers.IsVirtual,
		}, true
	}
	return importer.SportSnapshot{}, false
}

// resolveGarminPlatformSport is ListedSport for types that name a specific
// sport.
func resolveGarminPlatformSport(rawActivityType string) (importer.SportSnapshot, bool) {
	platform, ok := ListedSport(rawActivityType)
	return platform, ok && platform.IsSpecific()
}

// reportedSport returns the sport Garmin Connect reports for a recording, nil
// if that names no specific sport. The recorded sport wins a contradiction.
func reportedSport(rawActivityType string) *importer.PlatformSport {
	platform, ok := resolveGarminPlatformSport(rawActivityType)
	if !ok {
		return nil
	}
	report := &importer.PlatformSport{Source: "garmin", Reported: platform}
	if strings.Contains(strings.ToLower(rawActivityType), "skiing_snowboarding") {
		report.AlsoCovers = "snowboarding"
	}
	return report
}
