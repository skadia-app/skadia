package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
)

// POIRow is a generic point-of-interest result from OSM tables.
type POIRow struct {
	Name  string
	Type  string
	Ele   *float64
	Lat   float64
	Lng   float64
	OsmID int64
}

// SearchSummits searches osm_pois (category='summit' or 'pass') by name using pg_trgm similarity.
func (db *DB) SearchSummits(ctx context.Context, query string, limit int) ([]POIRow, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT name,
			COALESCE(type, 'peak') AS type,
			ele,
			`+pois.CoordinatesSQL+`,
			osm_id
		FROM osm_pois p
		WHERE category IN ('summit', 'pass') AND name IS NOT NULL AND name % $1
		ORDER BY similarity(name, $1) DESC
		LIMIT $2
	`, query, limit)
	if err != nil {
		return nil, fmt.Errorf("search summits: %w", err)
	}
	results, err := pgx.CollectRows(rows, pgx.RowToStructByPos[POIRow])
	if err != nil {
		return nil, fmt.Errorf("scan summit: %w", err)
	}
	return results, nil
}

// SearchAmenities searches osm_pois (non-summit/pass/settlement categories) by name using pg_trgm similarity.
// When types is non-empty (comma-separated), results are filtered to matching types, subtypes or categories.
func (db *DB) SearchAmenities(ctx context.Context, query, types string, limit int) ([]POIRow, error) {
	var typeList []string
	if types != "" {
		typeList = strings.Split(types, ",")
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT name,
			COALESCE(type, 'amenity') AS type,
			NULL::double precision AS ele,
			`+pois.CoordinatesSQL+`,
			osm_id
		FROM osm_pois p
		WHERE category NOT IN ('summit', 'pass', 'settlement')
		  AND name IS NOT NULL AND name % $1
		  AND ($3::text[] IS NULL OR type = ANY($3) OR subtype = ANY($3) OR category = ANY($3))
		ORDER BY similarity(name, $1) DESC
		LIMIT $2
	`, query, limit, typeList)
	if err != nil {
		return nil, fmt.Errorf("search amenities: %w", err)
	}
	results, err := pgx.CollectRows(rows, pgx.RowToStructByPos[POIRow])
	if err != nil {
		return nil, fmt.Errorf("scan amenity: %w", err)
	}
	return results, nil
}
