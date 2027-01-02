// Package osmtables describes the public tables populated by a region import.
package osmtables

// Region describes how a row belongs to an imported region.
type Region int

const (
	SourceRegion Region = iota + 1 // source_region on the row
	ViaJunction                    // ways can belong to several regions
	Junction                       // region_id links a way or route to a region
)

type Table struct {
	Name         string
	Region       Region
	RouteID      string // relation key on rows supplied by a route owner
	Owned        string // table whose objects a Junction assigns to regions
	ValidateArea bool
	TileServer   bool
	SQLAgent     bool
	// RepairReadonly is the existing fallback for the general reader when
	// repair cannot retrieve the original grants. It is not a migration grant.
	RepairReadonly bool
}

// All returns a fresh list in maintenance order. The source_region entries
// also determine the order in which the merge deletes and inserts rows.
func All() []Table {
	return []Table{
		{Name: "osm_ways", RepairReadonly: true, Region: ViaJunction, SQLAgent: true},
		// Older tile configurations still need SELECT on osm_pois even
		// though the current configuration publishes it through pois_mvt.
		{Name: "osm_pois", RepairReadonly: true, Region: SourceRegion, TileServer: true, SQLAgent: true},
		{Name: "osm_forests", RepairReadonly: true, Region: SourceRegion, ValidateArea: true},
		{Name: "osm_boundaries", RepairReadonly: true, Region: SourceRegion, ValidateArea: true},
		{Name: "osm_landuse", RepairReadonly: true, Region: SourceRegion, ValidateArea: true},
		{Name: "osm_railways", RepairReadonly: true, Region: SourceRegion},
		{Name: "osm_waterways", RepairReadonly: true, Region: SourceRegion},
		{Name: "osm_waters", RepairReadonly: true, Region: SourceRegion, ValidateArea: true},
		{Name: "osm_glaciers", RepairReadonly: true, Region: SourceRegion, ValidateArea: true, SQLAgent: true},
		{Name: "osm_wetlands", RepairReadonly: true, Region: SourceRegion, ValidateArea: true, SQLAgent: true},
		{Name: "osm_pistes", RepairReadonly: true, Region: SourceRegion, SQLAgent: true},
		{Name: "osm_piste_areas", RepairReadonly: true, Region: SourceRegion, ValidateArea: true},
		{Name: "osm_lifts", RepairReadonly: true, Region: SourceRegion},
		{Name: "osm_routes", RouteID: "osm_id", RepairReadonly: true, Region: SourceRegion, SQLAgent: true},
		{Name: "osm_way_regions", Owned: "osm_ways", RepairReadonly: true, Region: Junction},
		{Name: "osm_route_regions", Owned: "osm_routes", RepairReadonly: true, Region: Junction},
		{Name: "osm_route_members", RouteID: "route_osm_id", RepairReadonly: true, Region: SourceRegion},
	}
}

// SquareOutline is the SQL condition on osm_ways for the outline of a square.
// It is there for the routing tiles, where it joins the ways that end at the
// square. Nobody travels along it on purpose, and its length is that of the
// whole circumference.
const SquareOutline = `COALESCE(tags->>'area' = 'yes', false)`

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
