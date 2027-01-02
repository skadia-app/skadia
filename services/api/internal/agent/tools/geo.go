package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

var geoFeatureCategoryMap = map[string]string{
	"lake":  "still_water",
	"river": "flowing_water",
}

var sacScaleOrder = map[string]int{
	"hiking":                    1,
	"mountain_hiking":           2,
	"demanding_mountain_hiking": 3,
	"alpine_hiking":             4,
	"demanding_alpine_hiking":   5,
	"difficult_alpine_hiking":   6,
}

var mtbScaleDigits = regexp.MustCompile(`\d+`)

type queryGeoFeaturesArgs struct {
	FeatureType  string   `json:"feature_type,omitempty"`
	MinElevation *float64 `json:"min_elevation,omitempty"`
	Days         *int     `json:"days,omitempty"`
	Limit        *int     `json:"limit,omitempty"`
	SportQuery   string   `json:"sport_query,omitempty"`
	SportType    string   `json:"sport_type,omitempty"`
	SubType      *string  `json:"sub_type,omitempty"`
	IsElectric   *bool    `json:"is_electric,omitempty"`
	IsIndoor     *bool    `json:"is_indoor,omitempty"`
	IsVirtual    *bool    `json:"is_virtual,omitempty"`
	IsCommute    *bool    `json:"is_commute,omitempty"`
	CountryCodes []string `json:"country_codes,omitempty"`
	ActivityIDs  []string `json:"activity_ids,omitempty"`
	DateFrom     string   `json:"date_from,omitempty"`
	DateTo       string   `json:"date_to,omitempty"`
	GroupBy      string   `json:"group_by,omitempty"`
	OrderBy      string   `json:"order_by,omitempty"`
}

type searchPOIsNearbyArgs struct {
	Lat      float64 `json:"lat"`
	Lng      float64 `json:"lng"`
	RadiusM  *int    `json:"radius_m,omitempty"`
	Category string  `json:"category,omitempty"`
	Limit    *int    `json:"limit,omitempty"`
}

type searchTrailsByDifficultyArgs struct {
	Lat         float64 `json:"lat"`
	Lng         float64 `json:"lng"`
	RadiusM     *int    `json:"radius_m,omitempty"`
	MaxSacScale string  `json:"max_sac_scale,omitempty"`
	MaxMTBScale string  `json:"max_mtb_scale,omitempty"`
	Surface     string  `json:"surface,omitempty"`
	Limit       *int    `json:"limit,omitempty"`
}

func RegisterGeoTools(reg *Registry) {
	for _, tool := range GeoTools() {
		reg.Register(tool)
	}
}

func GeoTools() []*Tool {
	return []*Tool{
		{
			Name:  "query_geo_features",
			Group: GroupGeo,
			// Visited places come from the user's activities.
			Rights:      rightsIn(agent.ScopeActivities),
			ForeignText: ForeignTextExternal,
			Description: "Query the user's visited summits, passes, waters, forests, settlements, borders, or gastronomy stops. Leaves out activities excluded from statistics.",
			InputSchema: queryGeoFeaturesInputSchema(),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeQueryGeoFeatures,
			RequiredCapabilities: []string{
				capabilities.KeyGeoPOIEnrichment,
			},
		},
		{
			Name:  "query_activity_geo_context",
			Group: GroupGeo,
			// Visited places come from the user's activities.
			Rights:      rightsIn(agent.ScopeActivities),
			ForeignText: ForeignTextExternal,
			Description: "Answer hybrid questions that combine owned activities with visited geo features, such as highest summit per year and the activity sport used there.",
			InputSchema: queryGeoFeaturesInputSchema(),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeQueryGeoFeatures,
			RequiredCapabilities: []string{
				capabilities.KeyGeoPOIEnrichment,
			},
		},
		{
			Name:        "search_pois_nearby",
			Group:       GroupGeo,
			Rights:      rightsIn(agent.ScopePublic),
			ForeignText: ForeignTextExternal,
			Description: "Search shared OSM POIs near a coordinate.",
			InputSchema: json.RawMessage(`{"type":"object","required":["lat","lng"],"properties":{"lat":{"type":"number"},"lng":{"type":"number"},"radius_m":{"type":"integer","minimum":1},"category":{"type":"string","enum":["summit","pass","settlement","gastronomy","accommodation","shelter","viewpoint","camping","transport","shop","sport","information","landmark","religious"]},"limit":{"type":"integer","minimum":1,"maximum":100}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: false,
			ExecuteRead: executeSearchPOIsNearby,
			RequiredCapabilities: []string{
				capabilities.KeyLocalPOISearch,
			},
		},
		{
			Name:        "search_trails_by_difficulty",
			Group:       GroupGeo,
			Rights:      rightsIn(agent.ScopePublic),
			ForeignText: ForeignTextExternal,
			Description: "Search shared OSM trails by hiking or MTB difficulty near a coordinate.",
			InputSchema: json.RawMessage(`{"type":"object","required":["lat","lng"],"properties":{"lat":{"type":"number"},"lng":{"type":"number"},"radius_m":{"type":"integer","minimum":1},"max_sac_scale":{"type":"string","enum":["hiking","mountain_hiking","demanding_mountain_hiking","alpine_hiking","demanding_alpine_hiking","difficult_alpine_hiking"]},"max_mtb_scale":{"type":"string","pattern":"^[sS]?[0-5]$"},"surface":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":100}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: false,
			ExecuteRead: executeSearchTrailsByDifficulty,
			RequiredCapabilities: []string{
				capabilities.KeySurfaceEnrichment,
			},
		},
	}
}

func queryGeoFeaturesInputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"feature_type":{"type":"string","enum":["lake","river","summit","pass","forest","settlement","border","gastronomy"]},"min_elevation":{"type":"number"},"days":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":100},"sport_query":{"type":"string","description":"Sport, preferably as canonical key (e.g. cycling, running, hiking); the user's wording also works"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"country_codes":{"type":"array","items":{"type":"string","pattern":"^[A-Za-z]{2}$"}},"activity_ids":{"type":"array","items":{"type":"string","format":"uuid"}},"date_from":{"type":"string","format":"date"},"date_to":{"type":"string","format":"date"},"group_by":{"type":"string","enum":["none","year","sport","feature"]},"order_by":{"type":"string","enum":["elevation","date","name"]}},"additionalProperties":false}`)
}

func executeQueryGeoFeatures(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args queryGeoFeaturesArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode query_geo_features args: %w", err)
	}
	selection, err := args.selection(accountToday(ctx, deps, userID))
	if err != nil {
		return nil, err
	}
	var query geoVisits
	var totalCount int64
	var rows []map[string]any
	var grouped []map[string]any
	if err := withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		query = buildGeoVisitsSQL(userID, selection, cal)
		if err := tx.QueryRow(ctx, query.countSQL(), query.params...).Scan(&totalCount); err != nil {
			return err
		}
		queryResult, err := tx.Query(ctx, query.listSQL(args), query.params...)
		if err != nil {
			return err
		}
		defer queryResult.Close()
		rows, err = collectToolRows(queryResult)
		if err != nil {
			return err
		}
		if args.groupBy() != "none" {
			groupResult, err := tx.Query(ctx, query.groupsSQL(args), query.params...)
			if err != nil {
				return err
			}
			defer groupResult.Close()
			grouped, err = collectToolRows(groupResult)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return map[string]any{
		"feature_type": query.featureType,
		"total_count":  totalCount,
		"features":     rows,
		"group_by":     args.groupBy(),
		"grouped":      grouped,
		"note":         fmt.Sprintf("Showing %d of %d total matches", len(rows), totalCount),
	}, nil
}

func executeSearchPOIsNearby(ctx context.Context, deps *Deps, _ string, raw json.RawMessage) (any, error) {
	var args searchPOIsNearbyArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode search_pois_nearby args: %w", err)
	}
	sql, params, err := buildSearchPOIsNearbySQL(args)
	if err != nil {
		return nil, err
	}
	rows, err := queryRows(ctx, deps, sql, params...)
	if err != nil {
		return nil, err
	}
	return map[string]any{"pois": rows, "count": len(rows)}, nil
}

func executeSearchTrailsByDifficulty(ctx context.Context, deps *Deps, _ string, raw json.RawMessage) (any, error) {
	var args searchTrailsByDifficultyArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode search_trails_by_difficulty args: %w", err)
	}
	spellings, err := mtbSpellingsNearby(ctx, deps, args)
	if err != nil {
		return nil, err
	}
	sql, params, err := buildSearchTrailsByDifficultySQL(args, spellings)
	if err != nil {
		return nil, err
	}
	rows, err := queryRows(ctx, deps, sql, params...)
	if err != nil {
		return nil, err
	}
	return map[string]any{"trails": rows, "count": len(rows)}, nil
}

// geoVisits is a query for the places of a question. with is WITH and the common
// table expressions, of which the last is visits: name, category, ele, duration_s,
// lat, lng, started_at, local_day, the columns of geoActivityColumns and geoPlaceSQL.
type geoVisits struct {
	with        string
	params      []any
	featureType string
}

// geoSelection is a checked question for places.
type geoSelection struct {
	queryGeoFeaturesArgs
	filters activitySelectionCriteria
	dates   calendar.Range
	named   []uuid.UUID
}

func (args queryGeoFeaturesArgs) selection(today func() (time.Time, error)) (geoSelection, error) {
	filters, err := normalizeActivityFilters(activitySelectionCriteria{
		SportQuery:   args.SportQuery,
		SportType:    args.SportType,
		SubType:      args.SubType,
		IsElectric:   args.IsElectric,
		IsIndoor:     args.IsIndoor,
		IsVirtual:    args.IsVirtual,
		IsCommute:    args.IsCommute,
		CountryCodes: args.CountryCodes,
	})
	if err != nil {
		return geoSelection{}, err
	}
	selection := geoSelection{queryGeoFeaturesArgs: args, filters: filters}
	for _, id := range args.ActivityIDs {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return geoSelection{}, agent.ToolInputError("activity_ids must be UUIDs")
		}
		selection.named = append(selection.named, parsed)
	}
	selection.dates, err = periodWithStart(args.DateFrom, args.DateTo, clampIntPtr(args.Days, 365, 1, 36500), today)
	return selection, err
}

// buildGeoVisitsSQL selects the places. Without named activities a place counts
// once per outing, as in the summit collection of the app: the title and the date
// are those of the outing, the sport and the other values those of the recording
// that has the place. If several of the selected ones do, the primary with its legs
// goes first. Named activities are shown with their own places, as they are. The
// dates bound the local day the outing began, which is also the one shown.
func buildGeoVisitsSQL(userID string, args geoSelection, cal database.OutingCalendar) geoVisits {
	query := geoVisits{params: []any{userID}, featureType: mappedGeoFeatureType(args.FeatureType)}
	arg := func(value any) string {
		query.params = append(query.params, value)
		return "$" + strconv.Itoa(len(query.params))
	}
	var outing []string
	outing, query.params = dayConditions(args.dates, []string{"a.id = r.outing_id", "a.user_id = $1"}, query.params)
	localDay := cal.RecordingDaySQL(&query.params)

	recordings := database.PlaceRecordingsSQL("$1")
	named := len(args.named) > 0
	if named {
		recordings = `place_recordings AS (SELECT id AS activity_id, id AS outing_id FROM activities WHERE user_id = $1 AND id = ANY(` + arg(args.named) + `::uuid[]))`
	}

	recording := []string{"a.id = r.activity_id", "a.user_id = $1"}
	recording, query.params = applyActivityFilters(recording, query.params, ActivityFilters{
		TableAlias:   "a",
		SportType:    args.filters.SportType,
		SubType:      args.filters.SubType,
		IsElectric:   args.filters.IsElectric,
		IsIndoor:     args.filters.IsIndoor,
		IsVirtual:    args.filters.IsVirtual,
		IsCommute:    args.filters.IsCommute,
		CountryCodes: args.filters.CountryCodes,
	})
	// An account can have hundreds of thousands of places, so the recordings are
	// selected before their places are read. OFFSET 0 keeps the lookup per
	// recording, as in database.PlacesOfSQL.
	selected := `, selected AS MATERIALIZED (
			SELECT r.activity_id, r.outing_id, w.started_at AS outing_started_at, w.local_day AS outing_day,
			       (a.id = r.outing_id OR a.parent_id = r.outing_id) IS TRUE AS of_primary, a.started_at AS recorded_at,
			       COALESCE(a.sport_type, '') AS sport_type, COALESCE(a.sub_type, '') AS sub_type
			FROM place_recordings r
			CROSS JOIN LATERAL (
				SELECT a.id, a.parent_id, a.started_at, a.sport_type, a.sub_type FROM activities a WHERE ` + strings.Join(recording, " AND ") + ` OFFSET 0
			) a
			CROSS JOIN LATERAL (
				SELECT a.started_at, local_day FROM activities a ` + localDay + ` WHERE ` + strings.Join(outing, " AND ") + ` OFFSET 0
			) w
		), `

	// Within a recording the first stop goes first.
	var places, source, values, order string
	if query.featureType == "gastronomy" {
		places, source = database.FoodStopsOfSQL("selected"), "food_visits p"
		values = `p.poi_name AS name, p.poi_type AS category, NULL::double precision AS ele, p.duration_s, ST_Y(p.location) AS lat, ST_X(p.location) AS lng,
			       ` + geoPlaceSQL("p.poi_osm_id", "NULL::text", "p.poi_type", "p.poi_name", "NULL::int")
		order = "p.started_at, p.id"
	} else {
		tags := "TRUE"
		if query.featureType != "" {
			tags = "g.category = " + arg(query.featureType)
		}
		places, source = database.PlacesOfSQL("selected", tags), "place_visits p"
		if args.MinElevation != nil {
			source += " WHERE COALESCE(p.ele, p.ele_m) >= " + arg(*args.MinElevation)
		}
		values = `p.name, p.category, COALESCE(p.ele, p.ele_m) AS ele, NULL::int AS duration_s, p.lat, p.lng,
			       ` + geoPlaceSQL(geoPlaceOSMID, "p.category || coalesce(p.osm_type, '')", "p.category", "p.name", "p.admin_level")
		order = "p.id"
	}
	once, ranked := "", ""
	if !named {
		key := "p.outing_id, " + geoPlaceKey + ", place_unnamed"
		once = "DISTINCT ON (" + key + ")"
		ranked = `
			ORDER BY ` + key + `, p.of_primary DESC, p.recorded_at, p.activity_id, ` + order
	}
	query.with = `WITH ` + recordings + selected + places + `, visits AS (
			SELECT ` + once + ` ` + values + `,
			       p.outing_id::text AS activity_id, NULLIF(p.activity_id, p.outing_id)::text AS recorded_in_activity_id,
			       to_char(p.outing_day, 'YYYY-MM-DD') AS activity_date, p.outing_day AS local_day, p.outing_started_at AS started_at, p.sport_type, p.sub_type
			FROM ` + source + ranked + `
		)`
	return query
}

// geoPlaceKey are the columns of geoPlaceSQL that two visits of the same place
// have in common.
const geoPlaceKey = "place_osm_id, place_kind, place_name, place_level"

// geoPlaceOSMID is the id of the OSM object that a place tag p stands for. A river
// has none, as it consists of many ways: each recording has the one that was
// nearest to it, so rivers are told apart by their name.
const geoPlaceOSMID = `CASE WHEN p.category = 'flowing_water' AND p.name <> '' THEN NULL ELSE p.osm_id END`

// geoPlaceSQL returns the columns that tell places apart. A place is that of its
// OSM object, whose ids are unique per kind. Without one it is that of its name,
// within a category and an administrative level. place_unnamed differs for each
// place without either.
func geoPlaceSQL(osmID, osmKind, category, name, level string) string {
	return `CASE WHEN ` + osmID + ` IS NULL THEN ` + category + ` ELSE ` + osmKind + ` END AS place_kind, ` + osmID + ` AS place_osm_id,
			       CASE WHEN ` + osmID + ` IS NULL THEN NULLIF(` + name + `, '') END AS place_name, CASE WHEN ` + osmID + ` IS NULL THEN ` + level + ` END AS place_level,
			       CASE WHEN ` + osmID + ` IS NULL AND COALESCE(` + name + `, '') = '' THEN p.id END AS place_unnamed`
}

func (q geoVisits) countSQL() string { return q.with + ` SELECT COUNT(*) FROM visits` }

func (q geoVisits) listSQL(args queryGeoFeaturesArgs) string {
	values, order := "name, category, ele, lat, lng", "ele DESC NULLS LAST"
	if q.featureType == "gastronomy" {
		values, order = "name, category AS subtype, lat, lng, duration_s", "duration_s DESC NULLS LAST"
	}
	switch args.OrderBy {
	case "date":
		order = "started_at DESC NULLS LAST"
	case "name":
		order = "name ASC NULLS LAST"
	}
	return q.with + ` SELECT ` + values + `, ` + geoActivityColumns + `
		FROM visits ORDER BY ` + order + `, activity_id, name LIMIT ` + strconv.Itoa(geoLimit(args))
}

// groupsSQL returns the query for the number of places per group with the first of
// each.
func (q geoVisits) groupsSQL(args queryGeoFeaturesArgs) string {
	label := "COALESCE(NULLIF(name, ''), category, 'unknown')"
	same := geoPlaceKey // recordings can name a place differently
	switch args.groupBy() {
	case "year":
		label = "EXTRACT(YEAR FROM local_day)::text"
		same = label
	case "sport":
		label = "CASE WHEN sub_type = '' THEN sport_type ELSE sport_type || '/' || sub_type END"
		same = label
	}
	return q.with + `, ranked AS (
			SELECT *, ` + label + ` AS group_key, COUNT(*) OVER same AS group_count,
			       ROW_NUMBER() OVER (same ORDER BY ` + geoRankOrder(args.OrderBy) + `) AS rn
			  FROM visits WINDOW same AS (PARTITION BY ` + same + `)
		)
		SELECT group_key AS "group", group_count AS count, name, category, ele, lat, lng, ` + geoActivityColumns + `
		  FROM ranked
		 WHERE rn = 1
		 ORDER BY group_key, group_count DESC, activity_id
		 LIMIT ` + strconv.Itoa(geoLimit(args))
}

// geoActivityColumns are the columns about the activity of a place. The link, the
// title and the date are those of the outing. recorded_in_activity_id names the
// recording with the place, if that is not the outing itself.
var geoActivityColumns = "activity_id, recorded_in_activity_id, activity_date, " + rankedTitleSQL("activity_id") + " AS _activity_title, sport_type, sub_type"

func geoLimit(args queryGeoFeaturesArgs) int { return clampIntPtr(args.Limit, 20, 1, 100) }

func geoRankOrder(orderBy string) string {
	switch orderBy {
	case "date":
		return "started_at DESC NULLS LAST"
	case "name":
		return "name ASC NULLS LAST"
	default:
		return "ele DESC NULLS LAST, started_at DESC NULLS LAST"
	}
}

func buildSearchPOIsNearbySQL(args searchPOIsNearbyArgs) (string, []any, error) {
	if !validLatLng(args.Lat, args.Lng) {
		return "", nil, fmt.Errorf("coordinates out of range")
	}
	radius := clampIntPtr(args.RadiusM, 5000, 1, 100000)
	limit := clampIntPtr(args.Limit, 20, 1, 100)
	params := []any{args.Lng, args.Lat, radius}
	sql, params := poiProximitySQL("ST_Point($1,$2)", params, args.Category, limit)
	return sql, params, nil
}

// target is a SQL expression built by the caller. The last parameter
// always holds the radius, after the target coordinates or route.
func poiProximitySQL(target string, params []any, category string, limit int) (string, []any) {
	radiusParam := "$" + strconv.Itoa(len(params))
	sql := `
SELECT name, category, subtype, ele,
       ` + pois.CoordinatesSQL + `,
       ST_Distance(geom::geography, ` + target + `::geography) AS dist_m
FROM osm_pois p
WHERE ST_DWithin(geom::geography, ` + target + `::geography, ` + radiusParam + `)`
	if category != "" {
		params = append(params, category)
		sql += fmt.Sprintf(" AND category = $%d", len(params))
	}
	params = append(params, limit)
	sql += fmt.Sprintf(" ORDER BY dist_m LIMIT $%d", len(params))
	return sql, params
}

// trailsNearbySQL selects the trails of search_trails_by_difficulty before its
// other filters. Its parameters are $1 to $3: longitude, latitude and radius.
const trailsNearbySQL = `
FROM osm_ways
WHERE ST_DWithin(geom::geography, ST_Point($1,$2)::geography, $3)
  AND highway IN ('path', 'footway', 'track', 'bridleway', 'cycleway', 'steps')`

func (a searchTrailsByDifficultyArgs) areaParams() []any {
	return []any{a.Lng, a.Lat, clampIntPtr(a.RadiusM, 10000, 1, 100000)}
}

// mtbSpellingsNearby returns the values of mtb:scale in the searched area, as
// they are in the map data ("1", "2+", "0;1"), if the search has a limit for them.
func mtbSpellingsNearby(ctx context.Context, deps *Deps, args searchTrailsByDifficultyArgs) ([]string, error) {
	if args.MaxMTBScale == "" || !validLatLng(args.Lat, args.Lng) {
		return nil, nil
	}
	rows, err := queryRows(ctx, deps, "SELECT DISTINCT mtb_scale"+trailsNearbySQL+" AND mtb_scale IS NOT NULL", args.areaParams()...)
	if err != nil {
		return nil, err
	}
	spellings := make([]string, 0, len(rows))
	for _, row := range rows {
		if s, ok := row["mtb_scale"].(string); ok {
			spellings = append(spellings, s)
		}
	}
	return spellings, nil
}

// buildSearchTrailsByDifficultySQL returns the query for args. mtbSpellings are
// those of mtbSpellingsNearby.
func buildSearchTrailsByDifficultySQL(args searchTrailsByDifficultyArgs, mtbSpellings []string) (string, []any, error) {
	if !validLatLng(args.Lat, args.Lng) {
		return "", nil, fmt.Errorf("coordinates out of range")
	}
	limit := clampIntPtr(args.Limit, 20, 1, 100)
	params := args.areaParams()
	sql := `
SELECT name, highway, sac_scale, mtb_scale, surface, tracktype,
       length_m, avg_slope,
       ST_Distance(geom::geography, ST_Point($1,$2)::geography) AS dist_m` + trailsNearbySQL
	if args.MaxSacScale != "" {
		maxLevel := sacScaleOrder[args.MaxSacScale]
		if maxLevel == 0 {
			return "", nil, agent.ToolInputError("max_sac_scale is unknown")
		}
		allowed := make([]string, 0, len(sacScaleOrder))
		for scale, level := range sacScaleOrder {
			if level <= maxLevel {
				allowed = append(allowed, scale)
			}
		}
		params = append(params, allowed)
		sql += fmt.Sprintf(" AND (sac_scale IS NULL OR sac_scale = ANY($%d))", len(params))
	}
	if args.MaxMTBScale != "" {
		maxLevel, err := parseMTBScale(args.MaxMTBScale)
		if err != nil {
			return "", nil, err
		}
		allowed := make([]string, 0, len(mtbSpellings))
		for _, s := range mtbSpellings {
			if grade := int(graphpkg.ParseMtbScale(s)); grade > 0 && grade-1 <= maxLevel {
				allowed = append(allowed, s)
			}
		}
		params = append(params, allowed)
		sql += fmt.Sprintf(" AND (mtb_scale IS NULL OR mtb_scale = ANY($%d))", len(params))
	}
	if args.Surface != "" {
		params = append(params, args.Surface)
		sql += fmt.Sprintf(" AND surface = $%d", len(params))
	}
	params = append(params, limit)
	sql += fmt.Sprintf(" ORDER BY dist_m LIMIT $%d", len(params))
	return sql, params, nil
}

func mappedGeoFeatureType(featureType string) string {
	if mapped := geoFeatureCategoryMap[featureType]; mapped != "" {
		return mapped
	}
	return featureType
}

func (a queryGeoFeaturesArgs) groupBy() string {
	switch a.GroupBy {
	case "year", "sport", "feature":
		return a.GroupBy
	default:
		return "none"
	}
}

func parseMTBScale(value string) (int, error) {
	matches := mtbScaleDigits.FindString(value)
	if matches == "" {
		return 0, agent.ToolInputError("max_mtb_scale must be S0 to S5")
	}
	parsed, err := strconv.Atoi(matches)
	if err != nil || parsed < 0 || parsed > 5 {
		return 0, agent.ToolInputError("max_mtb_scale must be S0 to S5")
	}
	return parsed, nil
}

func clampIntPtr(value *int, fallback, minValue, maxValue int) int {
	if value == nil {
		return fallback
	}
	return min(max(*value, minValue), maxValue)
}
