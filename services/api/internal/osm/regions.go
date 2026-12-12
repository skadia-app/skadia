package osm

import (
	"encoding/json"
	"slices"
	"strings"
)

// RegionClass is the kind of a catalogue region.
type RegionClass string

const (
	// ClassCountry is an entry with ISO 3166-1 country codes.
	ClassCountry RegionClass = "country"
	// ClassTerritory is an entry without an ISO code that does not overlap a
	// country entry.
	ClassTerritory RegionClass = "territory"
	// ClassSubdivision is an entry with a country among its ancestors.
	ClassSubdivision RegionClass = "subdivision"
	// ClassCollection is a grouping that overlaps other entries.
	ClassCollection RegionClass = "collection"
	// ClassContinent is a top-level entry without ISO codes.
	ClassContinent RegionClass = "continent"
)

// Region is a downloadable OSM extract of the catalogue (internal/osm/catalog,
// generated from the upstream extract index by cmd/gen-osm-catalog).
type Region struct {
	ID string `json:"id"`
	// Label is the German label of a former hand-written entry, else the
	// upstream name. Localization happens at display time.
	Label string `json:"label"`
	// Continent is the id of the top-level ancestor (the region itself for a
	// top-level entry).
	Continent string `json:"continent"`
	URL       string `json:"url"`     // download URL of the source file
	SizeMB    int    `json:"size_mb"` // size hint in MiB; 0 = unknown
	// The bbox never crosses the antimeridian (MinLon < MaxLon) and may
	// leave out parts of the entry's polygon, so code that prefilters by the
	// bbox (the rectangle source choice) does not see an entry on a left-out
	// part, and a rectangle there finds no source in it:
	//   - An entry whose polygon crosses the antimeridian (american-oceania,
	//     fiji, kiribati, tuvalu, us, us-pacific, far-eastern-fed-district and
	//     the continents asia, australia-oceania, north-america) keeps the
	//     side with the larger area; a former hand-written entry (new-zealand,
	//     russia, us-alaska) keeps its bbox, which covers one side.
	//   - Every former hand-written entry keeps its bbox, which can leave out
	//     remote islands and the buffer margin of the polygon.
	// The polar cap antarctica is the one entry whose bbox spans all
	// longitudes (-180..180); every other bbox is at most 180° wide.
	MinLon float64 `json:"min_lon"` // bbox west
	MinLat float64 `json:"min_lat"` // bbox south
	MaxLon float64 `json:"max_lon"` // bbox east
	MaxLat float64 `json:"max_lat"` // bbox north

	// UpstreamID is the id in the upstream index ("" for a source-missing
	// entry). It differs from ID for "/" ids and renamed entries.
	UpstreamID string `json:"upstream_id,omitempty"`
	// Name is the upstream name.
	Name string `json:"name"`
	// Parent is the catalogue id of the parent ("" at the top level).
	Parent string      `json:"parent,omitempty"`
	Class  RegionClass `json:"class"`
	// ISO lists the ISO 3166-1 alpha-2 codes of the entry.
	ISO []string `json:"iso,omitempty"`
	// UpdatesURL is the replication base URL ("" for a source-missing entry).
	UpdatesURL string `json:"updates_url,omitempty"`
	// SourceMissing marks an entry that no longer exists upstream. It keeps
	// its former values, has no polygon and is not offered for adding.
	SourceMissing bool `json:"source_missing,omitempty"`
}

// IsDefaultLabel also recognizes the exact bilingual defaults saved before
// the catalogue replaced line breaks with spaces. Never normalize custom text.
func (r Region) IsDefaultLabel(label string) bool {
	return label == r.Label || ((r.Parent == "norway" || r.Parent == "poland") &&
		label == strings.Replace(r.Label, " (", "<br />(", 1))
}

// RegionByID returns the catalogue region with the given id. Renamed
// upstream entries resolve under their catalogue id only.
func RegionByID(id string) (Region, bool) {
	i, ok := catalog.index[id]
	if !ok {
		return Region{}, false
	}
	r := Regions[i]
	r.ISO = slices.Clone(r.ISO)
	return r, true
}

// RegionPolygon returns the simplified polygon of a region as a GeoJSON
// MultiPolygon geometry. It may extend outside the region's bbox (parts
// beyond the antimeridian). Source-missing regions have none.
func RegionPolygon(id string) (json.RawMessage, bool) {
	p, ok := catalog.polygons[id]
	return p, ok
}

// RegionISO returns the ISO 3166-1 alpha-2 code of a region that carries
// exactly one.
func RegionISO(id string) (string, bool) {
	r, ok := RegionByID(id)
	if !ok || len(r.ISO) != 1 {
		return "", false
	}
	return r.ISO[0], true
}
