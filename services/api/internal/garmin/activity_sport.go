package garmin

import (
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// resolveGarminPlatformSport maps Garmin Connect's activity type. Types that
// name no specific sport are not resolved.
func resolveGarminPlatformSport(rawActivityType string) (importer.SportSnapshot, bool) {
	normalized := strings.ToLower(strings.TrimSpace(rawActivityType))
	for _, raw := range []string{normalized, strings.TrimSuffix(normalized, "_v2")} {
		resolved, err := sport.ResolveSport(sport.ResolveInput{Source: sport.SourceGarminCourse, RawSport: raw})
		if err != nil || !resolved.Resolved {
			continue
		}
		modifiers := sport.ApplyModifierPatch(sport.ModifierValues{}, resolved.Patch)
		platform := importer.SportSnapshot{
			Sport:      resolved.Tuple.SportType,
			SubType:    resolved.Tuple.SubType,
			IsElectric: modifiers.IsElectric,
			IsIndoor:   modifiers.IsIndoor,
			IsVirtual:  modifiers.IsVirtual,
		}
		return platform, platform.IsSpecific()
	}
	return importer.SportSnapshot{}, false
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
