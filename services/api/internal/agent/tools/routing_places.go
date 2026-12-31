package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
)

const maxRouteResolverCandidates = 20

type resolveRoutePlaceArgs struct {
	Query string      `json:"query"`
	Kind  string      `json:"kind,omitempty"`
	Near  *routePoint `json:"near,omitempty"`
	BBox  *routeBBox  `json:"bbox,omitempty"`
	Limit *int        `json:"limit,omitempty"`
}

type resolveRouteFeatureArgs struct {
	Query       string      `json:"query"`
	FeatureKind string      `json:"feature_kind,omitempty"`
	Near        *routePoint `json:"near,omitempty"`
	BBox        *routeBBox  `json:"bbox,omitempty"`
	Limit       *int        `json:"limit,omitempty"`
}

type routeBBox struct {
	MinLat float64 `json:"min_lat"`
	MinLng float64 `json:"min_lng"`
	MaxLat float64 `json:"max_lat"`
	MaxLng float64 `json:"max_lng"`
}

// validBBox reports whether the corners are ordered coordinates. A box
// across the date line is not.
func validBBox(b routeBBox) bool {
	return validLatLng(b.MinLat, b.MinLng) && validLatLng(b.MaxLat, b.MaxLng) && b.MinLat <= b.MaxLat && b.MinLng <= b.MaxLng
}

func checkOptionalBBox(b *routeBBox) error {
	if b != nil && !validBBox(*b) {
		return agent.ToolInputError("bbox needs min_lat <= max_lat and min_lng <= max_lng within the coordinate range; a box cannot cross the date line")
	}
	return nil
}

func executeResolveRoutePlace(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args resolveRoutePlaceArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode resolve_route_place args: %w", err)
	}
	kind := defaultString(strings.TrimSpace(args.Kind), "all")
	var sources []string
	switch kind {
	case "all":
		sources = []string{streetHitsSQL, poiHitsSQL("")}
	case "street":
		sources = []string{streetHitsSQL}
	case "place":
		sources = []string{poiHitsSQL("category IN ('settlement','summit','pass')")}
	case "poi":
		sources = []string{poiHitsSQL("")}
	default:
		return nil, agent.ToolInputError("kind must be a listed value")
	}
	result, err := searchRouteMap(ctx, deps, userID, routeMapSearch{Query: args.Query, Sources: sources, Near: args.Near, BBox: args.BBox, Limit: args.Limit})
	if err != nil {
		return nil, err
	}
	result["kind"] = kind
	result["not_found_reason"] = notFoundReason(result["count"].(int), "imported map data has no matching place, street, or POI")
	return result, nil
}

func executeResolveRouteFeature(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args resolveRouteFeatureArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode resolve_route_feature args: %w", err)
	}
	featureKind := defaultString(strings.TrimSpace(args.FeatureKind), "all")
	var sources []string
	switch featureKind {
	case "all":
		sources = []string{poiHitsSQL(""), trailHitsSQL}
	case "trail":
		sources = []string{trailHitsSQL}
	case "summit", "pass":
		sources = []string{poiHitsSQL("category = '" + featureKind + "'")}
	case "poi":
		sources = []string{poiHitsSQL("category <> 'settlement'")}
	default:
		return nil, agent.ToolInputError("feature_kind must be a listed value")
	}
	result, err := searchRouteMap(ctx, deps, userID, routeMapSearch{Query: args.Query, Sources: sources, Near: args.Near, BBox: args.BBox, Limit: args.Limit})
	if err != nil {
		return nil, err
	}
	result["feature_kind"] = featureKind
	result["features"] = result["candidates"]
	delete(result, "candidates")
	result["not_found_reason"] = notFoundReason(result["count"].(int), "imported map data has no matching route feature")
	return result, nil
}

// unsupportedFeatureKinds were offered once. The imported points hold none
// of them, so a search always came back empty.
var unsupportedFeatureKinds = []string{"water", "river", "lake", "forest"}

const errUnsupportedFeatureKind = agent.ToolInputError("water, river, lake and forest cannot be searched; ask for coordinates")

type routeMapSearch struct {
	Query   string
	Sources []string
	Near    *routePoint
	BBox    *routeBBox
	Limit   *int
}

// searchRouteMap searches the named objects of the imported map data. All
// input is checked before the first query.
func searchRouteMap(ctx context.Context, deps *Deps, userID string, s routeMapSearch) (map[string]any, error) {
	query := strings.TrimSpace(s.Query)
	if len(query) < 2 {
		return nil, agent.ToolInputError("query must be at least 2 characters")
	}
	if err := checkOptionalBBox(s.BBox); err != nil {
		return nil, err
	}
	near, err := resolveNearForUser(ctx, s.Near, userID)
	if err != nil {
		return nil, err
	}
	limit := clampIntPtr(s.Limit, 5, 1, maxRouteResolverCandidates)
	// One row more than asked for tells whether matches were left out.
	sql, params := buildRouteMapSearchSQL(query, s.Sources, near, s.BBox, limit+1)
	rows, err := queryRows(ctx, deps, sql, params...)
	if err != nil {
		return nil, err
	}
	more := len(rows) > limit
	rows = rows[:min(len(rows), limit)]
	result := map[string]any{
		"query":      query,
		"candidates": addRefsToRouteCandidates(userID, rows),
		"count":      len(rows),
		"ambiguous":  more || len(rows) > 1,
	}
	if more {
		result["more_matches"] = true
	}
	return result, nil
}

// The sources of a map search. All name the same columns, because each one is
// also searched alone; $1 is the query. Nodes, ways and relations are
// numbered independently, so a row says what its osm_id numbers
// (object_kind). Ways and route relations have different row id columns
// depending on how the tables were created; only osm_id identifies them in
// both layouts.
const (
	streetHitsSQL = `
	SELECT 'street'::text AS kind, name::text, highway::text AS category, highway::text AS subtype,
	       'way'::text AS object_kind, osm_id::text AS source_id, osm_id::bigint,
	       similarity(name, $1) AS similarity, 'osm_ways'::text AS source,
	       NULL::float8 AS ele_m, NULL::float8 AS known_length_m, geom
	FROM osm_ways
	WHERE name % $1 AND name IS NOT NULL`

	trailHitsSQL = `
	SELECT 'trail'::text AS kind, COALESCE(name, ref)::text AS name, 'trail'::text AS category, route::text AS subtype,
	       'relation'::text AS object_kind, osm_id::text AS source_id, osm_id::bigint,
	       GREATEST(similarity(name, $1), similarity(ref, $1)) AS similarity, 'osm_routes'::text AS source,
	       NULL::float8 AS ele_m, distance::float8 * 1000.0 AS known_length_m, geom
	FROM osm_routes
	WHERE (name % $1 OR ref % $1)
	  AND route IN ('hiking','bicycle','mtb','foot','running','via_ferrata')`
)

func poiHitsSQL(category string) string {
	sql := `
	SELECT category::text AS kind, name::text, category::text, subtype::text,
	       ` + geosearch.ObjectKindSQL + ` AS object_kind, id::text AS source_id, osm_id::bigint,
	       similarity(name, $1) AS similarity, 'osm_pois'::text AS source,
	       ele::float8 AS ele_m, NULL::float8 AS known_length_m, geom
	FROM osm_pois
	WHERE name % $1 AND name IS NOT NULL`
	if category != "" {
		sql += " AND " + category
	}
	return sql
}

// buildRouteMapSearchSQL ranks the matches of the sources and returns the
// best limit ones: by distance from the object to near, then by how well the
// name matches, then in a fixed order. An object imported with several
// regions counts once when its rows are equal; rows that differ, for example
// in the geometry, stay separate matches.
//
// The coordinates are one point on the object. They and the measures are
// only computed for the best rows, with every row of the same rank as the
// last one, because they decide between those.
func buildRouteMapSearchSQL(query string, sources []string, near *geosearch.Point, bbox *routeBBox, limit int) (string, []any) {
	params := []any{query}
	param := func(v any) string {
		params = append(params, v)
		return fmt.Sprintf("$%d", len(params))
	}
	distance := "NULL::float8"
	if near != nil {
		distance = fmt.Sprintf("ST_Distance(geom::geography, ST_SetSRID(ST_Point(%s,%s),4326)::geography)", param(near.Lng), param(near.Lat))
	}
	inBox := ""
	if bbox != nil {
		// ST_Envelope also handles a box without width or height, which is
		// no valid polygon.
		inBox = fmt.Sprintf("\n	  AND ST_Intersects(geom, ST_Envelope(ST_SetSRID(ST_MakeLine(ST_Point(%s,%s), ST_Point(%s,%s)),4326)))",
			param(bbox.MinLng), param(bbox.MinLat), param(bbox.MaxLng), param(bbox.MaxLat))
	}
	hits := make([]string, len(sources))
	for i, source := range sources {
		hits[i] = source + inBox
	}
	const rank = `distance_m NULLS LAST, similarity DESC, source, object_kind, osm_id, category`
	const sameRow = `source, object_kind, osm_id, category, kind, name, subtype, similarity, ele_m, known_length_m, geom`
	limitParam := param(limit) + "::bigint"
	return `
WITH hits AS (` + strings.Join(hits, "\n	UNION ALL") + `
), distinct_hits AS (
	SELECT DISTINCT ON (` + sameRow + `) *, ` + distance + ` AS distance_m
	FROM hits
	ORDER BY ` + sameRow + `, source_id
), best AS (
	SELECT * FROM distinct_hits
	ORDER BY ` + rank + `
	FETCH FIRST (` + limitParam + `) ROWS WITH TIES
)
SELECT kind, name, category, subtype, COALESCE(NULLIF(object_kind, ''), 'unknown') AS object_kind,
       source_id, osm_id::text AS source_osm_id,
       ` + pois.CoordinatesSQL + `,
       similarity, distance_m, source, ele_m,
       COALESCE(NULLIF(` + geosearch.GeometryKindSQL + `, ''), 'unknown') AS geometry_kind,
       jsonb_build_object('min_lat', ST_YMin(geom), 'min_lng', ST_XMin(geom), 'max_lat', ST_YMax(geom), 'max_lng', ST_XMax(geom)) AS bbox,
       COALESCE(known_length_m, CASE WHEN ST_Dimension(geom) = 1 THEN ST_Length(geom::geography) END) AS length_m,
       CASE WHEN ST_Dimension(geom) = 2 THEN ST_Area(geom::geography) END AS area_m
FROM best p
ORDER BY ` + rank + `, lat, lng, geom, name, kind, subtype, ele_m, known_length_m, source_id
LIMIT ` + limitParam, params
}

func addRefsToRouteCandidates(userID string, rows []map[string]any) []map[string]any {
	for _, row := range rows {
		ref := routeResolverRef{
			Kind:         stringValue(row["kind"]),
			Source:       stringValue(row["source"]),
			SourceID:     stringValue(row["source_id"]),
			SourceOSMID:  stringValue(row["source_osm_id"]),
			ObjectKind:   stringValue(row["object_kind"]),
			GeometryKind: stringValue(row["geometry_kind"]),
			Name:         stringValue(row["name"]),
			Lat:          numberValue(row["lat"]),
			Lng:          numberValue(row["lng"]),
			CreatedAt:    time.Now(),
		}
		row["ref"] = encodeRouteResolverRef(userID, ref)
		markOrientation(row, ref)
		row["confidence"] = routeResolverConfidence(numberValue(row["similarity"]), numberValue(row["distance_m"]))
	}
	return rows
}

// markOrientation says that the coordinates of a line or an area are no
// place to start from.
func markOrientation(row map[string]any, ref routeResolverRef) {
	if ref.isOrientation() {
		row["orientation_only"] = true
	}
}
