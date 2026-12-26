// Package osmtables describes the public tables populated by a region import.
package osmtables

// Region describes how a row belongs to an imported region.
type Region int

const (
	SourceRegion Region = iota + 1 // source_region on the row
	ViaJunction                    // ways and routes can belong to several regions
	Junction                       // region_id links a way or route to a region
	ViaRoute                       // members belong to their route
)

type Table struct {
	Name         string
	Region       Region
	ValidateArea bool
	TileServer   bool
	SQLAgent     bool
}

// All returns a fresh list in maintenance order. The source_region entries
// also determine the order in which the merge deletes and inserts rows.
func All() []Table {
	return []Table{
		{Name: "osm_ways", Region: ViaJunction, SQLAgent: true},
		{Name: "osm_pois", Region: SourceRegion, TileServer: true, SQLAgent: true},
		{Name: "osm_forests", Region: SourceRegion, ValidateArea: true},
		{Name: "osm_boundaries", Region: SourceRegion, ValidateArea: true},
		{Name: "osm_landuse", Region: SourceRegion, ValidateArea: true},
		{Name: "osm_railways", Region: SourceRegion},
		{Name: "osm_waterways", Region: SourceRegion},
		{Name: "osm_waters", Region: SourceRegion, ValidateArea: true},
		{Name: "osm_glaciers", Region: SourceRegion, ValidateArea: true, SQLAgent: true},
		{Name: "osm_wetlands", Region: SourceRegion, ValidateArea: true, SQLAgent: true},
		{Name: "osm_pistes", Region: SourceRegion, SQLAgent: true},
		{Name: "osm_piste_areas", Region: SourceRegion, ValidateArea: true},
		{Name: "osm_lifts", Region: SourceRegion},
		{Name: "osm_routes", Region: ViaJunction, SQLAgent: true},
		{Name: "osm_way_regions", Region: Junction},
		{Name: "osm_route_regions", Region: Junction},
		{Name: "osm_route_way_members", Region: ViaRoute},
	}
}

// Names returns the tables with the given region assignment.
func Names(region Region) []string {
	var names []string
	for _, table := range All() {
		if table.Region == region {
			names = append(names, table.Name)
		}
	}
	return names
}
