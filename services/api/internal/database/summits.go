package database

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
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
	OsmType      *string
	OsmID        *int64
	Category     string  // "summit" or "pass" (passes include saddles)
	Subtype      *string // POI subtype, e.g. "peak", "volcano", "saddle", "road"; nil when the POI is not imported
	Name         string
	ElevationM   *float64
	VisitCount   int
	FirstVisit   time.Time
	LastVisit    time.Time
	Lat          *float64
	Lng          *float64
	CountryCodes []string // all country codes where this summit was visited from
}

// SummitCollectionFilter holds optional filter parameters for GetSummitCollection.
type SummitCollectionFilter struct {
	Countries []string // ISO-alpha-2 codes; empty = all
	MinElevM  *float64
	MaxElevM  *float64
	Year      *int
}

// GetSummitCollection returns all summits and passes (including saddles)
// visited by the given user, grouped by OSM identity (osm_type, osm_id) with
// visit statistics and optional filters. Category tells them apart.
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
const unmappedSummitPointsSQL = `
	SELECT DISTINCT ON (g.osm_type, g.osm_id) ` + summitKeySQL + ` AS key, ST_PointOnSurface(p.geom) AS geom
	FROM activity_geo_tags g
	JOIN activities a ON a.id = g.activity_id
	JOIN osm_pois p ON p.osm_type = g.osm_type AND p.osm_id = g.osm_id AND p.category IN ('summit','pass')
	WHERE a.user_id = $1 AND g.category IN ('summit','pass') AND g.osm_id IS NOT NULL
	  AND NOT EXISTS (
	      SELECT 1 FROM osm_pois pm
	      WHERE pm.osm_type = g.osm_type AND pm.osm_id = g.osm_id AND pm.category IN ('summit','pass')
	        AND pm.source_region = ANY($2))
	ORDER BY g.osm_type, g.osm_id`

func summitCollection(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, userID string, f SummitCollectionFilter) ([]SummitVisit, error) {
	// One batched boundary lookup for every summit without a mapped region.
	pointCodes, err := countryCodesAtPoints(ctx, q, cols, unmappedSummitPointsSQL, userID, mappedRegions)
	if err != nil {
		return nil, fmt.Errorf("summit countries: %w", err)
	}

	args := []any{userID, mappedRegions}
	idx := 3

	var filters []string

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
			// Unknown country codes — fall back to activity start_country_code
			branches = append(branches, fmt.Sprintf("a.start_country_code = ANY($%d)", idx))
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
		filters = append(filters, fmt.Sprintf("g.ele_m >= $%d", idx))
		args = append(args, *f.MinElevM)
		idx++
	}
	if f.MaxElevM != nil {
		filters = append(filters, fmt.Sprintf("g.ele_m <= $%d", idx))
		args = append(args, *f.MaxElevM)
		idx++
	}
	if f.Year != nil {
		filters = append(filters, fmt.Sprintf("a.started_at >= $%d AND a.started_at < $%d", idx, idx+1))
		args = append(args, time.Date(*f.Year, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(*f.Year+1, 1, 1, 0, 0, 0, 0, time.UTC))
	}

	filterSQL := ""
	if len(filters) > 0 {
		filterSQL = " AND " + strings.Join(filters, " AND ")
	}

	// The POI position is a point on the POI's surface (way and relation
	// summits are polygons). Tags whose POI is not imported, or whose OSM type
	// is unknown, fall back to the position stored on the tag. summit_region
	// is the first mapped import region of the summit ($2), NULL when it has
	// none.
	query := fmt.Sprintf(`
		SELECT
			g.osm_type,
			g.osm_id,
			g.category,
			(SELECT p4.subtype FROM osm_pois p4 WHERE p4.osm_type = g.osm_type AND p4.osm_id = g.osm_id AND p4.category = g.category LIMIT 1) AS subtype,
			COALESCE(g.name, 'Unbekannter Gipfel') AS name,
			MAX(g.ele_m) AS ele_m,
			COUNT(DISTINCT g.activity_id) AS visit_count,
			MIN(a.started_at) AS first_visit,
			MAX(a.started_at) AS last_visit,
			COALESCE(
				(SELECT ST_Y(ST_PointOnSurface(p2.geom)) FROM osm_pois p2 WHERE p2.osm_type = g.osm_type AND p2.osm_id = g.osm_id AND p2.category IN ('summit','pass') LIMIT 1),
				AVG(g.lat)) AS lat,
			COALESCE(
				(SELECT ST_X(ST_PointOnSurface(p2.geom)) FROM osm_pois p2 WHERE p2.osm_type = g.osm_type AND p2.osm_id = g.osm_id AND p2.category IN ('summit','pass') LIMIT 1),
				AVG(g.lng)) AS lng,
			(SELECT p3.source_region FROM osm_pois p3 WHERE p3.osm_type = g.osm_type AND p3.osm_id = g.osm_id AND p3.category IN ('summit','pass') AND p3.source_region = ANY($2) ORDER BY p3.source_region LIMIT 1) AS summit_region
		FROM activity_geo_tags g
		JOIN activities a ON g.activity_id = a.id
		WHERE a.user_id = $1 AND g.category IN ('summit', 'pass') AND g.osm_id IS NOT NULL%s
		GROUP BY g.osm_type, g.osm_id, g.category, g.name
		ORDER BY ele_m DESC NULLS LAST
	`, filterSQL)

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("summit collection query: %w", err)
	}
	defer rows.Close()

	var summits []SummitVisit
	for rows.Next() {
		var sv SummitVisit
		var summitRegion *string
		if err := rows.Scan(
			&sv.OsmType, &sv.OsmID, &sv.Category, &sv.Subtype, &sv.Name, &sv.ElevationM, &sv.VisitCount,
			&sv.FirstVisit, &sv.LastVisit, &sv.Lat, &sv.Lng,
			&summitRegion,
		); err != nil {
			return nil, fmt.Errorf("summit collection scan: %w", err)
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

// GetSummitActivities returns all activities that visited a given summit,
// identified by its OSM identity (osmType, osmID) as returned by
// GetSummitCollection. osmType is "N", "W" or "R", SummitOSMTypeUnknown for
// tags without a type, or SummitOSMTypeAny to match the id alone.
// Falls back to name-match when osmID is nil.
func (db *DB) GetSummitActivities(ctx context.Context, userID string, osmType string, osmID *int64, name string) ([]SummitActivity, error) {
	var query string
	var args []any

	if osmID != nil {
		query = `
			SELECT a.id,
			       ` + ActivityDisplayTitleSQL("a") + `,
			       a.started_at,
			       COALESCE(a.sport_type, ''), a.distance_m, a.elevation_gain_m, a.timezone
			FROM activity_geo_tags g
			JOIN activities a ON g.activity_id = a.id
			WHERE a.user_id = $1
			  AND g.osm_id = $2
			  AND CASE $3::text
			          WHEN '' THEN true
			          WHEN 'unknown' THEN g.osm_type IS NULL
			          ELSE g.osm_type = $3::text
			      END
			  AND g.category IN ('summit', 'pass')
			ORDER BY a.started_at DESC
		`
		args = []any{userID, *osmID, osmType}
	} else {
		query = `
			SELECT a.id,
			       ` + ActivityDisplayTitleSQL("a") + `,
			       a.started_at,
			       COALESCE(a.sport_type, ''), a.distance_m, a.elevation_gain_m, a.timezone
			FROM activity_geo_tags g
			JOIN activities a ON g.activity_id = a.id
			WHERE a.user_id = $1
			  AND g.name = $2
			  AND g.category IN ('summit', 'pass')
			ORDER BY a.started_at DESC
		`
		args = []any{userID, name}
	}

	rows, err := db.Pool.Query(ctx, query, args...)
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
const summitTileContentVersion = "v3"

// GeodataVersionKey is the server_settings key of the geodata version, an
// integer bumped by every change of the OSM tables or the geodata files. The
// geodata package owns it (geodata.VersionKey); it is repeated here because
// that package imports this one.
const GeodataVersionKey = "geodata.version"

// GetSummitTileVersion returns an opaque token that changes whenever the set of
// summit and pass geo tags on the user's activities changes (a tag is added,
// removed, or re-created by enrichment), one of these activities starts or
// stops counting, the geodata version changes (the
// summits and passes of the map data were imported, updated or removed) or
// summitTileContentVersion is bumped. The map appends it to the summit tile
// URL so tiles cached with an older state are not reused.
func (db *DB) GetSummitTileVersion(ctx context.Context, userID string) (string, error) {
	var count, geodataVersion int64
	var newest time.Time
	var activities string
	err := db.Pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(MAX(g.created_at), 'epoch'::timestamptz),
		       left(md5(COALESCE(string_agg(DISTINCT a.id::text || a.exclude_from_stats || a.is_group_secondary, ','), '')), 12),
		       COALESCE((SELECT value::bigint FROM server_settings WHERE key = $2), 0)
		FROM activity_geo_tags g
		JOIN activities a ON g.activity_id = a.id
		WHERE a.user_id = $1 AND g.category IN ('summit', 'pass') AND g.osm_id IS NOT NULL
	`, userID, GeodataVersionKey).Scan(&count, &newest, &activities, &geodataVersion)
	if err != nil {
		return "", fmt.Errorf("summit tile version query: %w", err)
	}
	return summitTileVersionToken(count, newest, activities, geodataVersion), nil
}

// summitTileVersionToken builds the token of GetSummitTileVersion from the
// number of summit and pass tags, the newest tag's creation time, a hash of the
// activities that have them and the geodata version. The hash covers what
// number and time cannot tell apart: one activity left and another one came.
func summitTileVersionToken(count int64, newest time.Time, activities string, geodataVersion int64) string {
	return fmt.Sprintf("%s-%d-%d-%s-%d", summitTileContentVersion, count, newest.UnixMicro(), activities, geodataVersion)
}
