package agent

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

// ReadScope names something an access to the user's data may read: a data
// area, an option that refines an area, or the right to run free queries. The
// names belong to this model alone; API key scopes with the same words cover
// different data.
type ReadScope string

const (
	ScopeActivities    ReadScope = "activities"
	ScopeHealth        ReadScope = "health"
	ScopeGear          ReadScope = "gear"
	ScopeDocuments     ReadScope = "documents"
	ScopeDocumentsText ReadScope = "documents_text"
	ScopePhotos        ReadScope = "photos"
	ScopePlanning      ReadScope = "planning"
	ScopeRoutes        ReadScope = "routes"
	ScopeTags          ReadScope = "tags"
	ScopeSQL           ReadScope = "sql"
	// ScopePublic marks tools that read only map data or service status. It
	// is always granted and cannot be stored.
	ScopePublic ReadScope = "public"
)

// ReadScopeKind says what a scope controls.
type ReadScopeKind string

const (
	ScopeKindArea   ReadScopeKind = "area"
	ScopeKindOption ReadScopeKind = "option"
	ScopeKindRight  ReadScopeKind = "right"
)

// ReadScopeInfo describes a scope a user can grant.
type ReadScopeInfo struct {
	ID   ReadScope
	Kind ReadScopeKind
	// Summary tells the model what an area holds.
	Summary string
	// Parent is the area an option refines.
	Parent ReadScope
	// Default says whether the scope is granted without stored settings.
	Default bool
	// RequiredCapability is the capability of the installation without which
	// the scope has no effect.
	RequiredCapability string
}

// readScopes lists the scopes in the order the settings show them.
var readScopes = []ReadScopeInfo{
	{ID: ScopeActivities, Kind: ScopeKindArea, Summary: "activities, segments, records and workouts", Default: true},
	{ID: ScopeHealth, Kind: ScopeKindArea, Summary: "health values, sleep, weight and training load", Default: true},
	{ID: ScopeGear, Kind: ScopeKindArea, Summary: "gear, components and services", Default: true},
	{ID: ScopeDocuments, Kind: ScopeKindArea, Summary: "documents of gear, such as receipts and manuals", Default: true},
	{ID: ScopeDocumentsText, Kind: ScopeKindOption, Parent: ScopeDocuments, RequiredCapability: capabilities.KeyDocumentML},
	{ID: ScopePhotos, Kind: ScopeKindArea, Summary: "photos of activities", Default: true},
	{ID: ScopePlanning, Kind: ScopeKindArea, Summary: "route planning and routing profiles", Default: true},
	{ID: ScopeRoutes, Kind: ScopeKindArea, Summary: "saved routes and places", Default: true},
	{ID: ScopeTags, Kind: ScopeKindArea, Summary: "tags and automation rules", Default: true},
	{ID: ScopeSQL, Kind: ScopeKindRight, Default: true},
}

// ReadScopes returns every scope a user can grant, in display order.
func ReadScopes() []ReadScopeInfo {
	return slices.Clone(readScopes)
}

// scopesIn returns the scopes of a set in display order.
func scopesIn(set map[ReadScope]bool) []ReadScope {
	var out []ReadScope
	for _, scope := range readScopes {
		if set[scope.ID] {
			out = append(out, scope.ID)
		}
	}
	return out
}

// sqlTableAreas assigns every table of TableWhitelist that holds user data to
// its data area. The database enforces the same assignment with one policy
// per table. A table whose rows are bound to the user through another table
// belongs to that table's area.
var sqlTableAreas = map[string]ReadScope{
	"activities":               ScopeActivities,
	"activity_laps":            ScopeActivities,
	"activity_splits":          ScopeActivities,
	"activity_intervals":       ScopeActivities,
	"activity_detected_laps":   ScopeActivities,
	"activity_climbs":          ScopeActivities,
	"activity_geo_tags":        ScopeActivities,
	"activity_stops":           ScopeActivities,
	"activity_rr_intervals":    ScopeActivities,
	"activity_tags":            ScopeActivities,
	"activity_weather":         ScopeActivities,
	"activity_enrichments":     ScopeActivities,
	"activity_sensors":         ScopeActivities,
	"activity_value_decisions": ScopeActivities,
	"segments":                 ScopeActivities,
	"segment_efforts":          ScopeActivities,
	"devices":                  ScopeActivities,
	"workouts":                 ScopeActivities,
	"workout_steps":            ScopeActivities,

	"health_snapshots":      ScopeHealth,
	"health_sleep":          ScopeHealth,
	"health_weight_entries": ScopeHealth,
	"health_daily_summary":  ScopeHealth,
	"pmc_daily":             ScopeHealth,
	"user_daily_features":   ScopeHealth,

	"gear":                      ScopeGear,
	"gear_components":           ScopeGear,
	"gear_service_events":       ScopeGear,
	"gear_service_intervals":    ScopeGear,
	"activity_gear_assignments": ScopeGear,

	"activity_photos": ScopePhotos,

	"tags":             ScopeTags,
	"automation_rules": ScopeTags,

	"planned_routes": ScopeRoutes,
}

// SQLTableArea returns the data area of a table free queries can read. Tables
// with public map data have none.
func SQLTableArea(table string) (ReadScope, bool) {
	area, ok := sqlTableAreas[table]
	return area, ok
}
