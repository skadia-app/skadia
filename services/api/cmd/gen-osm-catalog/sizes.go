package main

import (
	"fmt"
	"slices"
	"strings"
)

// sizeHints is the size hint of a catalogue entry in MiB, by catalogue id:
// the size of its source file when the hint was last refreshed, rounded up.
// It is the only place the generator takes a size from. An entry that no
// longer exists upstream keeps its id here and with it its last hint.
var sizeHints = map[string]int{
	"afghanistan":          108,
	"albania":              53,
	"andorra":              4,
	"argentina":            421,
	"australia":            941,
	"austria":              782,
	"bangladesh":           340,
	"belarus":              338,
	"belgium":              670,
	"bolivia":              169,
	"bosnia-herzegovina":   157,
	"brazil":               2029,
	"bulgaria":             173,
	"canada":               6173,
	"central-america":      763,
	"central-asia":         600,
	"chile":                339,
	"china":                1603,
	"colombia":             322,
	"croatia":              194,
	"cyprus":               37,
	"czech-republic":       914,
	"denmark":              477,
	"east-africa":          700,
	"ecuador":              121,
	"egypt":                172,
	"estonia":              120,
	"ethiopia":             135,
	"europe":               34176,
	"faroe-islands":        8,
	"finland":              747,
	"france":               4906,
	"gcc-states":           248,
	"germany":              4686,
	"great-britain":        2120,
	"greece":               329,
	"hungary":              319,
	"iceland":              63,
	"india":                1647,
	"iran":                 221,
	"iraq":                 90,
	"ireland":              403,
	"isle-of-man":          6,
	"israel-and-palestine": 118,
	"italy":                2162,
	"japan":                2484,
	"jordan":               31,
	"kenya":                338,
	"kosovo":               30,
	"latvia":               136,
	"lebanon":              51,
	"liechtenstein":        4,
	"lithuania":            215,
	"luxembourg":           46,
	"malta":                9,
	"mexico":               622,
	"moldova":              98,
	"monaco":               1,
	"mongolia":             60,
	"montenegro":           34,
	"morocco":              235,
	"nepal":                397,
	"netherlands":          1354,
	"new-zealand":          391,
	"north-africa":         600,
	"north-macedonia":      29,
	"norway":               1319,
	"pakistan":             153,
	"peru":                 249,
	"philippines":          590,
	"poland":               2037,
	"portugal":             413,
	"romania":              322,
	"russia":               4051,
	"san-marino":           1,
	"serbia":               235,
	"slovakia":             335,
	"slovenia":             302,
	"south-africa":         528,
	"south-korea":          284,
	"southeast-asia":       3539,
	"spain":                1447,
	"sri-lanka":            139,
	"sweden":               1073,
	"switzerland":          529,
	"syria":                82,
	"taiwan":               325,
	"tanzania":             675,
	"turkey":               629,
	"ukraine":              849,
	"us-alaska":            138,
	"us-midwest":           2449,
	"us-northeast":         1738,
	"us-south":             3997,
	"us-west":              3298,
	"venezuela":            124,
	"yemen":                42,
}

// applySizes sets the size hint of every catalogue entry from sizes; an
// entry without one has none (0). It fails on a hint that is not positive
// and on a hint whose id the catalogue lacks, so a mistyped or outdated id
// does not stay unnoticed.
func applySizes(cat []catalogEntry, sizes map[string]int) error {
	used := make(map[string]bool, len(cat))
	for i := range cat {
		id := cat[i].ID
		cat[i].SizeMB = sizes[id]
		used[id] = true
	}
	var problems []string
	for id, mb := range sizes {
		switch {
		case !used[id]:
			problems = append(problems, fmt.Sprintf("%s: not in the catalogue", id))
		case mb <= 0:
			problems = append(problems, fmt.Sprintf("%s: size %d is not positive", id, mb))
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return fmt.Errorf("size hints (sizes.go):\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}
