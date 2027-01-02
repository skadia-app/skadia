package graph

import "strings"

// surfaceAliases are spellings of the surface tag without an enum value of
// their own. They take the value whose cost fits them in every profile. The
// general "unpaved" stands for loose ground, so that a road bike avoids it.
var surfaceAliases = map[string]uint8{
	"paved":     surfaceEnum["asphalt"],
	"tarmac":    surfaceEnum["asphalt"],
	"cement":    surfaceEnum["concrete"],
	"unpaved":   surfaceEnum["gravel"],
	"soil":      surfaceEnum["earth"],
	"bare_rock": surfaceEnum["rock"],
	"scree":     surfaceEnum["stone"],
}

// surfacesBestToWorst orders every surface by how badly it suits wheels. It
// only decides which part of a list ("asphalt;gravel") describes the way. All
// paved surfaces come first, so that no list with an unpaved part counts as
// paved.
var surfacesBestToWorst = [...]string{
	"asphalt", "chipseal", "concrete", "concrete_plates",
	"paving_stones", "brick", "concrete_lanes", "metal", "wood", "metal_grid",
	"sett", "cobblestone",
	"rubber", "tartan", "acrylic", "decoturf", "carpet", "artificial_turf",
	"compacted", "fine_gravel", "grass_paver", "unhewn_cobblestone", "gravel", "pebblestone",
	"ground", "earth", "clay", "dirt", "woodchips", "grass",
	"stepping_stones", "stone", "rock", "sand", "mud", "snow", "ice",
}

// surfaceBadness holds the position of each enum value in surfacesBestToWorst.
var surfaceBadness = func() map[uint8]int {
	m := make(map[uint8]int, len(surfacesBestToWorst))
	for i, name := range surfacesBestToWorst {
		m[surfaceEnum[name]] = i + 1
	}
	return m
}()

// ParseSurface converts an OSM surface value into its enum, or 0 for unknown.
// It is the only place that interprets the tag for the routing tiles.
//
//	"gravel"           → gravel
//	"paved", "unpaved" → asphalt, gravel (see surfaceAliases)
//	"concrete:plates"  → concrete (a detail after ":" counts as its base)
//	"asphalt;gravel"   → gravel (a list counts as its worst known part)
func ParseSurface(s string) uint8 {
	if v, ok := surfaceEnum[s]; ok || s == "" {
		return v
	}
	var worst uint8
	for part := range strings.FieldsFuncSeq(strings.ToLower(s), isListSeparator) {
		if v := parseOneSurface(strings.TrimSpace(part)); surfaceBadness[v] > surfaceBadness[worst] {
			worst = v
		}
	}
	return worst
}

func parseOneSurface(s string) uint8 {
	if v, ok := surfaceEnum[s]; ok {
		return v
	}
	if v, ok := surfaceAliases[s]; ok {
		return v
	}
	if base, _, ok := strings.Cut(s, ":"); ok {
		return parseOneSurface(base)
	}
	return 0
}

// isListSeparator reports the characters that separate several values of one tag.
func isListSeparator(r rune) bool { return r == ';' || r == ',' || r == '/' }
