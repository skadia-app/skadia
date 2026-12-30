package handler

import (
	"math"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// GeodataCatalogEntry is one region of the catalogue.
type GeodataCatalogEntry struct {
	ID string `json:"id"`
	// Label is the default label of an area of this region (the German
	// label of a former hand-written entry, else the upstream name).
	Label string `json:"label"`
	// Name is the upstream name.
	Name string `json:"name"`
	// Continent is the id of the top-level ancestor.
	Continent string `json:"continent"`
	// Parent is the id of the parent ("" at the top level).
	Parent string          `json:"parent"`
	Class  osm.RegionClass `json:"class"`
	ISO    []string        `json:"iso"`
	BBox   geodata.BBox    `json:"bbox"`
	SizeMB int             `json:"size_mb"` // 0 = unknown
	// Installed marks a region that is an area.
	Installed bool `json:"installed"`
	// SourceMissing marks a region that no longer exists upstream: it is
	// listed to name existing areas but cannot be added.
	SourceMissing bool `json:"source_missing"`
}

// installedRegionIDs maps the ids of the areas: a catalogue region is
// installed when an area has its id.
func installedRegionIDs(areas []geodata.Area) map[string]bool {
	installed := make(map[string]bool, len(areas))
	for _, a := range areas {
		installed[a.ID] = true
	}
	return installed
}

// catalogStrings preserves non-nil lists and represents missing values as JSON arrays.
func catalogStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// GeodataUserCatalogEntry is a catalogue region as signed-in users see it
// when they pick one to request: no download size and no source state.
type GeodataUserCatalogEntry struct {
	ID string `json:"id"`
	// Label is the default label of an area of this region.
	Label string `json:"label"`
	// Name is the upstream name.
	Name string `json:"name"`
	// Continent is the id of the top-level ancestor.
	Continent string `json:"continent"`
	// Parent is the id of the parent ("" at the top level).
	Parent string          `json:"parent"`
	Class  osm.RegionClass `json:"class"`
	ISO    []string        `json:"iso"`
	BBox   geodata.BBox    `json:"bbox"`
	// Installed marks a region that is an area already; users see this in
	// GET /geodata/areas as well.
	Installed bool `json:"installed"`
	// AreaFeatures are the features that area has or is being prepared
	// for (empty when the region is no area, or its area is being
	// removed): a request must ask for at least one other.
	AreaFeatures []string `json:"area_features"`
}

// geodataCatalogEntries projects catalogue metadata and remembered source sizes.
func geodataCatalogEntries(regions []osm.Region, areas []geodata.Area, sources []geodata.Source) []GeodataCatalogEntry {
	installed := installedRegionIDs(areas)
	sizes := make(map[string]int64, len(sources))
	for _, s := range sources {
		if s.SizeBytes != nil && *s.SizeBytes > 0 {
			sizes[s.ID] = *s.SizeBytes
		}
	}
	out := make([]GeodataCatalogEntry, 0, len(regions))
	for _, reg := range regions {
		e := GeodataCatalogEntry{
			ID: reg.ID, Label: reg.Label, Name: reg.Name, Continent: reg.Continent, Parent: reg.Parent,
			Class: reg.Class, ISO: catalogStrings(reg.ISO), BBox: geodata.RegionBBox(reg),
			SizeMB: reg.SizeMB, Installed: installed[reg.ID], SourceMissing: reg.SourceMissing,
		}
		if b, ok := sizes[reg.ID]; ok {
			e.SizeMB = int(math.Ceil(float64(b) / (1 << 20)))
		}
		out = append(out, e)
	}
	return out
}

// geodataUserCatalogEntries projects requestable regions and their area features.
func geodataUserCatalogEntries(regions []osm.Region, areas []geodata.Area) []GeodataUserCatalogEntry {
	installed := installedRegionIDs(areas)
	// Features of an area being removed do not count (as for a request).
	features := make(map[string][]string, len(areas))
	for _, a := range areas {
		if !a.HasOp(geodata.OpDelete) {
			features[a.ID] = geodata.FeatureStrings(geodata.SortFeatures(a.Features))
		}
	}
	out := make([]GeodataUserCatalogEntry, 0, len(regions))
	for _, reg := range regions {
		if reg.SourceMissing {
			continue
		}
		out = append(out, GeodataUserCatalogEntry{
			ID: reg.ID, Label: reg.Label, Name: reg.Name, Continent: reg.Continent, Parent: reg.Parent,
			Class: reg.Class, ISO: catalogStrings(reg.ISO), BBox: geodata.RegionBBox(reg), Installed: installed[reg.ID],
			AreaFeatures: catalogStrings(features[reg.ID]),
		})
	}
	return out
}

// ListRequestableRegions returns the catalogue regions a user can ask for:
// those that still exist upstream, marking the ones that are areas already
// with the features of that area.
// GET /api/v1/geodata/catalog
func (g *GeodataHandler) ListRequestableRegions(w http.ResponseWriter, r *http.Request) {
	if _, ok := httputil.RequireUserID(w, r); !ok || !g.ready(w) {
		return
	}
	areas, err := geodata.ListAreas(r.Context(), g.DB)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, geodataUserCatalogEntries(osm.Regions, areas))
}

// GetCatalog returns the catalogue regions, marking those that are areas
// and those that can no longer be added (source_missing). The size is the
// remembered size of the source file when one is known, else the
// catalogue's hint (0 = unknown).
// GET /api/v1/admin/geodata/catalog
func (g *GeodataHandler) GetCatalog(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	ctx := r.Context()
	areas, err := geodata.ListAreas(ctx, g.DB)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	sources, err := geodata.ListSources(ctx, g.DB, nil)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, geodataCatalogEntries(osm.Regions, areas, sources))
}
