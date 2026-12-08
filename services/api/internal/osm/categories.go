package osm

import "slices"

// categoryIDs lists every import category this version knows, in the order
// the admin UI shows them. A stored empty category list means all of them.
var categoryIDs = []string{
	"summits",
	"passes",
	"settlements",
	"gastronomy",
	"accommodation",
	"infrastructure",
	"transport",
	"viewpoints",
	"shops",
	"sport",
	"camping",
	"information",
	"landmarks",
	"religion",
	"ways",
	"waterways",
	"forests",
	"glaciers",
	"wetlands",
	"boundaries",
	"pistes",
	"lifts",
	"ferries",
	"climbing",
	"routes",
	"landuse",
	"railways",
	"wind_turbines",
}

// CategoryIDs returns a copy of the import categories this version knows.
func CategoryIDs() []string {
	return slices.Clone(categoryIDs)
}

// IsCategory reports whether id is an import category this version knows.
func IsCategory(id string) bool {
	return slices.Contains(categoryIDs, id)
}
