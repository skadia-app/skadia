package routing

import (
	"os"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// brouterProfileAliases are earlier profile names and the names used today.
var brouterProfileAliases = map[string]string{
	"cycling-gravel":   "gravel",
	"cycling-mountain": "mtb",
	"cycling-road":     "fastbike",
	"hiking-sac2":      "hiking-mountain",
	"running":          "hiking-mountain",
	"walking":          "hiking-mountain",
}

// CanonicalBRouterProfile returns the name used today for a shipped profile;
// false for any other name.
func CanonicalBRouterProfile(name string) (string, bool) {
	if _, ok := brouterProfileParamSurface[name]; ok {
		return name, true
	}
	alias, ok := brouterProfileAliases[name]
	return alias, ok
}

// IsSafeBRouterProfileName reports whether a name can be a profile file.
func IsSafeBRouterProfileName(name string) bool {
	if len(name) == 0 || len(name) > 50 {
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
			(c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// IsSelectableBRouterProfile reports whether an installed profile is offered:
// not under an earlier name and not one only the segment build reads.
func IsSelectableBRouterProfile(name string) bool {
	if _, ok := brouterProfileAliases[name]; ok {
		return false
	}
	return name != "all" && name != "softaccess" && IsSafeBRouterProfileName(name)
}

// InstalledBRouterProfiles returns the selectable profiles in dir, sorted. An
// error says that the installation is not known.
func InstalledBRouterProfiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".brf")
		if ok && !entry.IsDir() && IsSelectableBRouterProfile(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// BRouterProfilePredicates returns the sports of a shipped profile; none for a
// profile whose sports are not known.
func BRouterProfilePredicates(name string) []sport.Predicate {
	switch name {
	case "trekking", "mtb", "gravel":
		return DefaultPredicates(name)
	case "fastbike":
		return DefaultPredicates("road")
	case "hiking-mountain":
		return []sport.Predicate{{Sport: "hiking"}, {Sport: "mountaineering"}}
	default:
		return []sport.Predicate{}
	}
}
