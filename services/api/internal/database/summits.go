package database

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
)

// regionToISO maps OSM import regions (source_region values) to the ISO
// 3166-1 alpha-2 code of the region's main country. Regions without a main
// country (europe, central-asia, gcc-states, …) are intentionally absent.
// Some mapped extracts also contain smaller countries — south-africa includes
// Lesotho, ireland includes Northern Ireland, italy includes San Marino and
// Vatican City — so a region code is only an approximation for points; the
// country-boundary fallback additionally requires the boundary to be the
// region's main country (see isRegionMainCountry).
var regionToISO = map[string]string{
	"germany": "DE", "austria": "AT", "switzerland": "CH",
	"italy": "IT", "france": "FR", "liechtenstein": "LI",
	"slovenia": "SI", "czech-republic": "CZ", "slovakia": "SK",
	"poland": "PL", "hungary": "HU", "croatia": "HR",
	"belgium": "BE", "netherlands": "NL", "luxembourg": "LU",
	"spain": "ES", "portugal": "PT", "united-kingdom": "GB",
	"ireland": "IE", "denmark": "DK", "sweden": "SE",
	"norway": "NO", "finland": "FI", "romania": "RO",
	"bulgaria": "BG", "greece": "GR", "albania": "AL",
	"montenegro": "ME", "serbia": "RS", "bosnia-herzegovina": "BA",
	"north-macedonia": "MK", "kosovo": "XK",
	// Remaining single-country regions of the OSM import catalog.
	"andorra": "AD", "monaco": "MC", "san-marino": "SM",
	"great-britain": "GB", "isle-of-man": "IM", "iceland": "IS",
	"faroe-islands": "FO", "ukraine": "UA", "belarus": "BY",
	"moldova": "MD", "estonia": "EE", "latvia": "LV",
	"lithuania": "LT", "turkey": "TR", "cyprus": "CY",
	"malta": "MT", "russia": "RU", "japan": "JP",
	"south-korea": "KR", "china": "CN", "taiwan": "TW",
	"mongolia": "MN", "india": "IN", "nepal": "NP",
	"pakistan": "PK", "sri-lanka": "LK", "bangladesh": "BD",
	"afghanistan": "AF", "philippines": "PH", "iran": "IR",
	"iraq": "IQ", "syria": "SY", "lebanon": "LB",
	"jordan": "JO", "yemen": "YE", "us-northeast": "US",
	"us-south": "US", "us-midwest": "US", "us-west": "US",
	"us-alaska": "US", "canada": "CA", "mexico": "MX",
	"brazil": "BR", "argentina": "AR", "chile": "CL",
	"peru": "PE", "colombia": "CO", "bolivia": "BO",
	"ecuador": "EC", "venezuela": "VE", "morocco": "MA",
	"egypt": "EG", "kenya": "KE", "tanzania": "TZ",
	"ethiopia": "ET", "south-africa": "ZA", "australia": "AU",
	"new-zealand": "NZ",
}

// regionISOFromAncestor marks the regionToISO entries whose code is the
// one of a country ancestor (see init).
var regionISOFromAncestor = map[string]bool{}

// mappedRegions lists the keys of regionToISO, sorted. Summits imported
// from any other source_region (rectangle areas, multi-country entries) get
// their country from the country boundaries at their position.
var mappedRegions []string

// The catalogue extends regionToISO: every entry with exactly one ISO code
// maps to it, and every other entry below a country (subdivisions, and
// groupings such as us-pacific) maps to the code of its nearest country
// ancestor when that has exactly one. A subdivision lies inside its country;
// its extract can reach a little across the border (the extracts are
// buffered), the same approximation the country files have (see above).
// Only rectangles, entries with several or no codes above any country and a
// NULL source_region take the boundary lookup. The hand-written entries win.
// The ancestor codes are recorded in regionISOFromAncestor: the code
// fallback of untagged boundary rows (countryCodeFromRegion) does not use
// them, because a neighbour's box covers a large share of a small
// subdivision's box, so the main-country test cannot tell them apart.
func init() {
	for _, r := range osm.Regions {
		if _, ok := regionToISO[r.ID]; ok {
			continue
		}
		if code, ok := osm.RegionISO(r.ID); ok {
			regionToISO[r.ID] = code
		}
	}
	for _, r := range osm.Regions {
		if _, ok := regionToISO[r.ID]; ok || len(r.ISO) == 1 {
			continue
		}
		if code, ok := countryAncestorISO(r); ok {
			regionToISO[r.ID] = code
			regionISOFromAncestor[r.ID] = true
		}
	}
	mappedRegions = make([]string, 0, len(regionToISO))
	for region := range regionToISO {
		mappedRegions = append(mappedRegions, region)
	}
	slices.Sort(mappedRegions)
}

// countryAncestorISO returns the code of r's nearest ancestor of class
// country when that ancestor has exactly one code (the hand-written table
// first, for the entries it overrides).
func countryAncestorISO(r osm.Region) (string, bool) {
	seen := map[string]bool{r.ID: true}
	for id := r.Parent; id != "" && !seen[id]; {
		seen[id] = true
		p, ok := osm.RegionByID(id)
		if !ok {
			return "", false
		}
		if p.Class == osm.ClassCountry {
			if code, ok := regionToISO[p.ID]; ok {
				return code, true
			}
			return osm.RegionISO(p.ID)
		}
		id = p.Parent
	}
	return "", false
}

// SummitVisit represents a single visited summit with aggregated visit data.
type SummitVisit struct {
	// OsmType and OsmID are the summit's OSM identity ("N", "W" or "R" plus
	// the id; node and way ids overlap). OsmType is nil for tags whose type
	// could not be determined when the column was introduced.
	OsmType    *string
	OsmID      *int64
	Category   string  // "summit" or "pass" (passes include saddles)
	Subtype    *string // POI subtype, e.g. "peak", "volcano", "saddle", "road"; nil when the POI is not imported
	Name       string
	Unnamed    bool // neither the map data nor a visit names it; Name is a stand-in
	ElevationM *float64
	VisitCount int
	FirstVisit time.Time
	// FirstVisitDay is the local date on which the outing of the first visit began.
	FirstVisitDay string
	LastVisit     time.Time
	Lat           *float64
	Lng           *float64
	CountryCodes  []string // all country codes where this summit was visited from
}

// SummitCollectionFilter holds optional filter parameters for GetSummitCollection.
type SummitCollectionFilter struct {
	Countries []string // ISO-alpha-2 codes; empty = all
	MinElevM  *float64
	MaxElevM  *float64
	Year      *int
}

// GetSummitCollection returns all summits and passes (including saddles)
// visited by the given user, one entry per OSM identity (osm_type, osm_id) and
// category, with visit statistics and optional filters. An outing with several
// recordings is one visit, at the time it began (see PlaceVisitsSQL). Recordings
// can name a summit differently: the name is that of the map data, or else the
// one found last.
//
// A summit's country comes from its import region when one of its osm_pois
// rows has a source_region with an ISO mapping (regionToISO). A summit with
// only unmapped rows (rectangle areas, multi-country entries) gets the
// country whose boundary contains it, chosen like CountryAtPoint; the
// country filter and CountryCodes use the same code, and a region id is
// never returned as a country code.
func (db *DB) GetSummitCollection(ctx context.Context, userID string, f SummitCollectionFilter) ([]SummitVisit, error) {
	return withOSMBoundaryColumns(ctx, db, func(cols osmBoundaryColumns) ([]SummitVisit, error) {
		return summitCollection(ctx, db.Pool, cols, userID, f)
	})
}

// summitKey is the key of a summit's OSM identity in boundary lookups.
func summitKey(osmType string, osmID int64) string {
	return osmType + ":" + strconv.FormatInt(osmID, 10)
}

// summitKeySQL is summitKey in SQL for a row aliased g.
const summitKeySQL = `g.osm_type || ':' || g.osm_id::text`

// unmappedSummitPointsSQL selects the summits and passes the user visited
// whose osm_pois rows all lie in regions without an ISO mapping ($2), with
// their position (the same point on the surface the collection reports).
// Tags without an imported POI have no row and no country, as before.
var unmappedSummitPointsSQL = `
	WITH ` + PlaceVisitsSQL("$1", summitTagSQL) + `
	SELECT DISTINCT ON (g.osm_type, g.osm_id) ` + summitKeySQL + ` AS key, ` + pois.PointSQL + ` AS geom
	FROM place_visits g
	JOIN osm_pois p ON p.osm_type = g.osm_type AND p.osm_id = g.osm_id AND p.category IN ('summit','pass')
	WHERE NOT EXISTS (
	      SELECT 1 FROM osm_pois pm
	      WHERE pm.osm_type = g.osm_type AND pm.osm_id = g.osm_id AND pm.category IN ('summit','pass')
	        AND pm.source_region = ANY($2))
	ORDER BY g.osm_type, g.osm_id`

// summitTagSQL is the condition on a place tag g that it belongs to an entry of
// the collection.
const summitTagSQL = `g.category IN ('summit', 'pass') AND g.osm_id IS NOT NULL`

// summitYear returns the limits of a year of the collection, in UTC. A visit
// belongs to the year in which its outing began.
func summitYear(year int) (from, to time.Time) {
	return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(year+1, 1, 1, 0, 0, 0, 0, time.UTC)
}

// whereSQL joins the conditions behind the keyword, or returns nothing without
// conditions.
func whereSQL(keyword string, conditions []string) string {
	if len(conditions) == 0 {
		return ""
	}
	return "\n\t\t" + keyword + " " + strings.Join(conditions, " AND ")
}

func summitCollection(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, userID string, f SummitCollectionFilter) ([]SummitVisit, error) {
	// One batched boundary lookup for every summit without a mapped region.
	pointCodes, err := countryCodesAtPoints(ctx, q, cols, unmappedSummitPointsSQL, userID, mappedRegions)
	if err != nil {
		return nil, fmt.Errorf("summit countries: %w", err)
	}

	args := []any{userID, mappedRegions}
	idx := 3

	// The elevation is one of the summit: recordings can disagree on it, and none
	// of its visits may get lost by that.
	var filters, elevations []string

	if len(f.Countries) > 0 {
		// Map ISO codes to source_region values for filtering by summit location
		var regions []string
		for _, region := range mappedRegions {
			iso := regionToISO[region]
			for _, c := range f.Countries {
				if strings.EqualFold(iso, c) {
					regions = append(regions, region)
					break
				}
			}
		}
		// Summits without a mapped region whose position lies in one of the
		// countries: their picked code (the same one CountryCodes reports)
		// is in the filter. A test for "any boundary with one of the codes
		// contains the summit" would differ where boundaries overlap: a
		// summit inside a real boundary that a neighbour's simplified
		// catalogue shape also covers would pass the neighbour's filter
		// while its code names the real boundary's country.
		var keys []string
		for key, code := range pointCodes {
			for _, c := range f.Countries {
				if strings.EqualFold(code, c) {
					keys = append(keys, key)
					break
				}
			}
		}
		slices.Sort(keys)

		var branches []string
		if len(regions) > 0 {
			branches = append(branches, fmt.Sprintf(
				"EXISTS (SELECT 1 FROM osm_pois p_f WHERE p_f.osm_type = g.osm_type AND p_f.osm_id = g.osm_id AND p_f.category IN ('summit','pass') AND p_f.source_region = ANY($%d))", idx))
			args = append(args, regions)
		} else {
			// Unknown country codes — fall back to where the recording began.
			// The list of the summit does not know this filter, so it can have
			// more visits than counted here.
			branches = append(branches, fmt.Sprintf("(SELECT a.start_country_code FROM activities a WHERE a.id = g.activity_id) = ANY($%d)", idx))
			args = append(args, f.Countries)
		}
		idx++
		if len(keys) > 0 {
			branches = append(branches, fmt.Sprintf("%s = ANY($%d)", summitKeySQL, idx))
			args = append(args, keys)
			idx++
		}
		filters = append(filters, "("+strings.Join(branches, " OR ")+")")
	}
	if f.MinElevM != nil {
		elevations = append(elevations, fmt.Sprintf("MAX(g.ele_m) >= $%d", idx))
		args = append(args, *f.MinElevM)
		idx++
	}
	if f.MaxElevM != nil {
		elevations = append(elevations, fmt.Sprintf("MAX(g.ele_m) <= $%d", idx))
		args = append(args, *f.MaxElevM)
		idx++
	}
	if f.Year != nil {
		from, to := summitYear(*f.Year)
		filters = append(filters, fmt.Sprintf("w.started_at >= $%d AND w.started_at < $%d", idx, idx+1))
		args = append(args, from, to)
	}

	// The POI position is a point on the POI's surface (way and relation
	// summits are polygons). Tags whose POI is not imported, or whose OSM type
	// is unknown, fall back to the position stored on the tag. summit_region
	// is the first mapped import region of the summit ($2), NULL when it has
	// none.
	query := `
		WITH ` + PlaceVisitsSQL("$1", summitTagSQL) + `
		SELECT
			g.osm_type,
			g.osm_id,
			g.category,
			(SELECT p4.subtype FROM osm_pois p4 WHERE p4.osm_type = g.osm_type AND p4.osm_id = g.osm_id AND p4.category = g.category LIMIT 1) AS subtype,
			COALESCE(
				(SELECT p5.name FROM osm_pois p5 WHERE p5.osm_type = g.osm_type AND p5.osm_id = g.osm_id AND p5.category = g.category AND p5.name <> '' ORDER BY p5.source_region LIMIT 1),
				(array_agg(g.name ORDER BY g.created_at DESC NULLS LAST, g.id) FILTER (WHERE g.name <> ''))[1]) AS name,
			MAX(g.ele_m) AS ele_m,
			COUNT(DISTINCT g.outing_id) AS visit_count,
			MIN(w.started_at) AS first_visit,
			(array_agg(w.timezone ORDER BY w.started_at, g.outing_id))[1] AS first_visit_zone,
			MAX(w.started_at) AS last_visit,
			COALESCE(
				(SELECT ST_Y(` + pois.PointSQL + `) FROM osm_pois p WHERE p.osm_type = g.osm_type AND p.osm_id = g.osm_id AND p.category IN ('summit','pass') LIMIT 1),
				AVG(g.lat)) AS lat,
			COALESCE(
				(SELECT ST_X(` + pois.PointSQL + `) FROM osm_pois p WHERE p.osm_type = g.osm_type AND p.osm_id = g.osm_id AND p.category IN ('summit','pass') LIMIT 1),
				AVG(g.lng)) AS lng,
			(SELECT p3.source_region FROM osm_pois p3 WHERE p3.osm_type = g.osm_type AND p3.osm_id = g.osm_id AND p3.category IN ('summit','pass') AND p3.source_region = ANY($2) ORDER BY p3.source_region LIMIT 1) AS summit_region
		FROM place_visits g
		CROSS JOIN LATERAL (SELECT started_at, timezone FROM activities WHERE id = g.outing_id OFFSET 0) w` +
		whereSQL("WHERE", filters) + `
		GROUP BY g.osm_type, g.osm_id, g.category` +
		whereSQL("HAVING", elevations) + `
		ORDER BY ele_m DESC NULLS LAST, name, g.osm_id, g.osm_type, g.category`

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("summit collection query: %w", err)
	}
	defer rows.Close()

	var summits []SummitVisit
	for rows.Next() {
		var sv SummitVisit
		var name, firstZone, summitRegion *string
		if err := rows.Scan(
			&sv.OsmType, &sv.OsmID, &sv.Category, &sv.Subtype, &name, &sv.ElevationM, &sv.VisitCount,
			&sv.FirstVisit, &firstZone, &sv.LastVisit, &sv.Lat, &sv.Lng,
			&summitRegion,
		); err != nil {
			return nil, fmt.Errorf("summit collection scan: %w", err)
		}
		sv.FirstVisitDay = outingDay(sv.FirstVisit, firstZone)
		if name != nil {
			sv.Name = *name
		} else {
			sv.Name, sv.Unnamed = "Unbekannter Gipfel", true
		}
		switch {
		case summitRegion != nil:
			sv.CountryCodes = []string{regionToISO[*summitRegion]}
		case sv.OsmType != nil && sv.OsmID != nil:
			if code, ok := pointCodes[summitKey(*sv.OsmType, *sv.OsmID)]; ok {
				sv.CountryCodes = []string{code}
			}
		}
		summits = append(summits, sv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("summit collection iteration: %w", err)
	}
	return summits, nil
}

// SummitActivity is a single activity that visited a summit.
type SummitActivity struct {
	ActivityID     string
	Title          string
	StartedAt      time.Time
	SportType      string
	DistanceM      *float64
	ElevationGainM *float64
	Timezone       *string
}

// SummitOSMTypeAny and SummitOSMTypeUnknown are the osmType filters of
// GetSummitActivities besides the OSM types "N", "W" and "R".
const (
	// SummitOSMTypeAny matches tags of any OSM type (clients that predate
	// the OSM type send only the id).
	SummitOSMTypeAny = ""
	// SummitOSMTypeUnknown matches only tags whose OSM type is unknown, the
	// collection entries with a null osm_type.
	SummitOSMTypeUnknown = "unknown"
)

// SummitActivitiesFilter selects a summit for GetSummitActivities by its OSM
// identity as returned by GetSummitCollection, or by the name of a place tag if
// OSMID is nil.
type SummitActivitiesFilter struct {
	// OSMType is "N", "W" or "R", SummitOSMTypeUnknown for entries without a
	// type, or SummitOSMTypeAny to match the id alone.
	OSMType string
	OSMID   *int64
	Name    string
	// Category is "summit" or "pass", or empty for both.
	Category string
	// Year limits the visits like that of SummitCollectionFilter.
	Year *int
}

// GetSummitActivities returns the outings GetSummitCollection counts as visits of
// a summit, given its type, id and category and the same year: one entry each,
// with the values of the activity that stands for the outing, also if only a leg
// or another device recorded the summit.
func (db *DB) GetSummitActivities(ctx context.Context, userID string, f SummitActivitiesFilter) ([]SummitActivity, error) {
	args := []any{userID}
	arg := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	tags := `g.category IN ('summit', 'pass')`
	if f.Category != "" {
		tags = `g.category = ` + arg(f.Category)
	}
	visits, outings := "TRUE", ""
	if f.OSMID == nil {
		tags += ` AND g.name = ` + arg(f.Name)
	} else {
		tags += ` AND g.osm_id = ` + arg(*f.OSMID)
		switch f.OSMType {
		case SummitOSMTypeAny:
		case SummitOSMTypeUnknown:
			visits = `g.osm_type IS NULL`
		default:
			visits = `g.osm_type = ` + arg(f.OSMType)
		}
	}
	if f.Year != nil {
		from, to := summitYear(*f.Year)
		outings = ` AND a.started_at >= ` + arg(from) + ` AND a.started_at < ` + arg(to)
	}

	rows, err := db.Pool.Query(ctx, `
		WITH `+PlaceVisitsSQL("$1", tags)+`
		SELECT a.id,
		       `+ActivityDisplayTitleSQL("a")+`,
		       a.started_at,
		       COALESCE(a.sport_type, ''), a.distance_m, a.elevation_gain_m, a.timezone
		FROM activities a
		WHERE a.user_id = $1
		  AND (a.id IN (SELECT g.outing_id FROM place_visits g WHERE `+visits+`)) IS TRUE`+outings+`
		ORDER BY a.started_at DESC, a.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("summit activities query: %w", err)
	}
	defer rows.Close()

	var acts []SummitActivity
	for rows.Next() {
		var sa SummitActivity
		if err := rows.Scan(&sa.ActivityID, &sa.Title, &sa.StartedAt,
			&sa.SportType, &sa.DistanceM, &sa.ElevationGainM, &sa.Timezone); err != nil {
			return nil, fmt.Errorf("summit activities scan: %w", err)
		}
		acts = append(acts, sa)
	}
	return acts, rows.Err()
}

// summitTileContentVersion is part of every summit tile version token. Bump it
// together with any migration that changes what the summit tiles show without
// adding or re-creating the user's geo tags (POI categories, visited matching),
// so browsers stop reusing tiles cached before the change.
//
// v2: summits are matched by OSM type and id, saddles are passes.
// v3: visited summits and passes are served from zoom 7.
// v4: activities left out of the places mark no summit.
// v5: activities that are no longer visible mark none either.
const summitTileContentVersion = "v5"

// GeodataVersionKey is the server_settings key of the geodata version, an
// integer bumped by every change of the OSM tables or the geodata files. The
// geodata package owns it (geodata.VersionKey); it is repeated here because
// that package imports this one.
const GeodataVersionKey = "geodata.version"

// GetSummitTileVersion returns an opaque token that changes whenever the set of
// summit and pass geo tags on the user's activities that count changes (a tag is
// added, removed, or re-created by enrichment, or an activity starts or stops
// counting), the geodata version changes (the
// summits and passes of the map data were imported, updated or removed) or
// summitTileContentVersion is bumped. The map appends it to the summit tile
// URL so tiles cached with an older state are not reused.
func (db *DB) GetSummitTileVersion(ctx context.Context, userID string) (string, error) {
	geodataVersion, err := db.geodataVersion(ctx)
	if err != nil {
		return "", fmt.Errorf("summit tile version query: %w", err)
	}
	var count int64
	var newest time.Time
	var activities string
	err = db.Pool.QueryRow(ctx, `
		WITH `+PlaceVisitsSQL("$1", summitTagSQL)+`
		SELECT COUNT(*), COALESCE(MAX(g.created_at), 'epoch'::timestamptz),
		       left(md5(COALESCE(string_agg(DISTINCT g.activity_id::text, ','), '')), 12)
		FROM place_visits g
	`, userID).Scan(&count, &newest, &activities)
	if err != nil {
		return "", fmt.Errorf("summit tile version query: %w", err)
	}
	return summitTileVersionToken(count, newest, activities, geodataVersion), nil
}

// geodataVersion reads the version of the map data, 0 while none is stored.
// It is a setting of the instance: the read runs under the settings purpose,
// apart from the account data of its caller.
func (db *DB) geodataVersion(ctx context.Context) (int64, error) {
	var v int64
	err := db.Pool.QueryRow(dbaccount.System(ctx, dbaccount.Settings),
		`SELECT COALESCE((SELECT value::bigint FROM server_settings WHERE key = $1), 0)`, GeodataVersionKey).Scan(&v)
	return v, err
}

// summitTileVersionToken builds the token of GetSummitTileVersion from the
// number of summit and pass tags, the newest tag's creation time, a hash of the
// activities that have them and the geodata version. The hash covers what
// number and time cannot tell apart: one activity left and another one came.
func summitTileVersionToken(count int64, newest time.Time, activities string, geodataVersion int64) string {
	return fmt.Sprintf("%s-%d-%d-%s-%d", summitTileContentVersion, count, newest.UnixMicro(), activities, geodataVersion)
}
