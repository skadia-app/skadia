package database

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// Country boundaries are osm_boundaries rows with admin_level = 2.
//
// The boundary import stores the relation's ISO 3166-1 alpha-2 tag in
// osm_boundaries.country_code. Rows imported before that have no code, and a
// table recreated from an import schema without the column (or without the
// migration-managed source_region column) lacks the column entirely. Every
// query below therefore uses the probed column set and never references a
// column that does not exist.
//
// Rows without a stored code fall back to the code of their import region
// (source_region) when the region maps to a main country and the row's
// bounding box covers most of the region's catalog bounding box. Extracts
// also contain complete smaller countries (the italy extract carries San
// Marino and Vatican City, a france extract would carry Monaco); their boxes
// cover a negligible part of the region, so they never inherit its code —
// also not when the main country's relation is missing from the import.

// countryQuerier is implemented by *pgxpool.Pool and pgx.Tx.
type countryQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// osmBoundaryColumns reports which parts of the optional osm_boundaries
// schema exist.
type osmBoundaryColumns struct {
	table        bool
	countryCode  bool
	sourceRegion bool
}

func probeOSMBoundaryColumns(ctx context.Context, q countryQuerier) (osmBoundaryColumns, error) {
	var c osmBoundaryColumns
	err := q.QueryRow(ctx, `
		SELECT r.oid IS NOT NULL,
		       EXISTS (
		           SELECT 1 FROM pg_attribute a
		           WHERE a.attrelid = r.oid AND a.attname = 'country_code'
		             AND a.attnum > 0 AND NOT a.attisdropped
		       ),
		       EXISTS (
		           SELECT 1 FROM pg_attribute a
		           WHERE a.attrelid = r.oid AND a.attname = 'source_region'
		             AND a.attnum > 0 AND NOT a.attisdropped
		       )
		FROM (SELECT to_regclass('public.osm_boundaries')::oid AS oid) r
	`).Scan(&c.table, &c.countryCode, &c.sourceRegion)
	if err != nil {
		return osmBoundaryColumns{}, fmt.Errorf("probe osm_boundaries columns: %w", err)
	}
	return c, nil
}

// osmBoundaryColumnsTTL bounds how long a probed column set is reused. An OSM
// import can recreate osm_boundaries at any time; queries that hit a missing
// column or table additionally invalidate the cache and retry once.
const osmBoundaryColumnsTTL = 60 * time.Second

// osmBoundaryColumnsCache holds the last successful probe per DB.
type osmBoundaryColumnsCache struct {
	mu       sync.Mutex
	cols     osmBoundaryColumns
	probedAt time.Time
}

func (db *DB) osmBoundaryColumns(ctx context.Context) (osmBoundaryColumns, error) {
	c := &db.osmBoundaryCols
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.probedAt.IsZero() && time.Since(c.probedAt) < osmBoundaryColumnsTTL {
		return c.cols, nil
	}
	cols, err := probeOSMBoundaryColumns(ctx, db.Pool)
	if err != nil {
		// Leave the previous value untouched so the next caller re-probes.
		return osmBoundaryColumns{}, err
	}
	c.cols, c.probedAt = cols, time.Now()
	return cols, nil
}

func (db *DB) invalidateOSMBoundaryColumns() {
	db.osmBoundaryCols.mu.Lock()
	db.osmBoundaryCols.probedAt = time.Time{}
	db.osmBoundaryCols.mu.Unlock()
}

// isSchemaDriftError reports an undefined column or table, i.e. a cached
// column set that no longer matches osm_boundaries.
func isSchemaDriftError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42703" || pgErr.Code == "42P01")
}

// withOSMBoundaryColumns runs fn with the cached column set and retries once
// with a fresh probe when the cached set turned out to be stale.
func withOSMBoundaryColumns[T any](ctx context.Context, db *DB, fn func(osmBoundaryColumns) (T, error)) (T, error) {
	cols, err := db.osmBoundaryColumns(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	out, err := fn(cols)
	if err == nil || !isSchemaDriftError(err) {
		return out, err
	}
	db.invalidateOSMBoundaryColumns()
	if cols, err = db.osmBoundaryColumns(ctx); err != nil {
		var zero T
		return zero, err
	}
	return fn(cols)
}

// countryBoundaryCodeSelect returns the select list
// `stored_code, source_region, xmin, ymin, xmax, ymax` for a country boundary
// aliased as b, using NULL for columns the table does not have. The box comes
// from the geometry's stored bounding box and needs no geometry processing.
func countryBoundaryCodeSelect(cols osmBoundaryColumns) string {
	storedCode := "NULL::text"
	if cols.countryCode {
		storedCode = "b.country_code"
	}
	sourceRegion := "NULL::text"
	if cols.sourceRegion {
		sourceRegion = "b.source_region"
	}
	return storedCode + ", " + sourceRegion + `,
		ST_XMin(Box2D(b.geom)), ST_YMin(Box2D(b.geom)),
		ST_XMax(Box2D(b.geom)), ST_YMax(Box2D(b.geom))`
}

// countryBoundaryRow is one scanned country boundary.
type countryBoundaryRow struct {
	storedCode   *string
	sourceRegion *string
	box          bbox
}

type bbox struct{ minLon, minLat, maxLon, maxLat float64 }

func (b bbox) area() float64 {
	if b.maxLon <= b.minLon || b.maxLat <= b.minLat {
		return 0
	}
	return (b.maxLon - b.minLon) * (b.maxLat - b.minLat)
}

func (b bbox) intersect(o bbox) bbox {
	return bbox{
		minLon: math.Max(b.minLon, o.minLon), minLat: math.Max(b.minLat, o.minLat),
		maxLon: math.Min(b.maxLon, o.maxLon), maxLat: math.Min(b.maxLat, o.maxLat),
	}
}

// regionMainCountryMinCoverage is the share of the region's catalog box a
// country boundary's box must cover to count as the region's main country.
// Observed main countries cover 0.96–1.0; contained smaller countries cover
// well below 0.01.
const regionMainCountryMinCoverage = 0.5

// isRegionMainCountry reports whether a boundary box covers most of the
// catalog box of its import region. Regions outside the catalog never
// qualify.
func isRegionMainCountry(region string, box bbox) bool {
	reg, ok := osm.RegionByID(strings.ToLower(strings.TrimSpace(region)))
	if !ok {
		return false
	}
	regionBox := bbox{minLon: reg.MinLon, minLat: reg.MinLat, maxLon: reg.MaxLon, maxLat: reg.MaxLat}
	regionArea := regionBox.area()
	if regionArea == 0 {
		return false
	}
	return box.intersect(regionBox).area()/regionArea >= regionMainCountryMinCoverage
}

// code resolves the ISO 3166-1 alpha-2 code of a country boundary row: the
// stored code when valid, otherwise the region's code when the row is the
// region's main country.
func (r countryBoundaryRow) code() string {
	if r.storedCode != nil {
		if code := normalizeCountryCode(*r.storedCode); code != "" {
			return code
		}
	}
	if r.sourceRegion == nil {
		return ""
	}
	iso := countryCodeFromRegion(*r.sourceRegion)
	if iso == "" || !isRegionMainCountry(*r.sourceRegion, r.box) {
		return ""
	}
	return iso
}

func scanCountryBoundaryRow(rows pgx.Rows, prefix ...any) (countryBoundaryRow, error) {
	var r countryBoundaryRow
	dest := append(prefix, &r.storedCode, &r.sourceRegion,
		&r.box.minLon, &r.box.minLat, &r.box.maxLon, &r.box.maxLat)
	return r, rows.Scan(dest...)
}

// CountryBoundary is the country containing a point, from local boundary data.
type CountryBoundary struct {
	Name string
	// Code is the ISO 3166-1 alpha-2 code, or "" when it cannot be derived.
	Code string
}

// CountryAtPoint returns the country boundary containing the point. It returns
// nil without error when osm_boundaries is absent or no country contains the
// point.
func (db *DB) CountryAtPoint(ctx context.Context, lat, lng float64) (*CountryBoundary, error) {
	return withOSMBoundaryColumns(ctx, db, func(cols osmBoundaryColumns) (*CountryBoundary, error) {
		return countryAtPoint(ctx, db.Pool, cols, lat, lng)
	})
}

// countryAtPoint picks one row when several country boundaries contain the
// point: a row with a derivable code wins over one without, otherwise the
// lowest osm_id. Several rows occur when the same country was imported from
// two regions, or in disputed areas where two countries' boundaries overlap;
// there the choice is deterministic but arbitrary — the boundary data offers
// no basis to prefer one claim.
func countryAtPoint(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, lat, lng float64) (*CountryBoundary, error) {
	if !cols.table {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT b.name, `+countryBoundaryCodeSelect(cols)+`
		FROM public.osm_boundaries b
		WHERE b.admin_level = 2
		  AND ST_Contains(b.geom, ST_SetSRID(ST_MakePoint($1, $2), 4326))
		ORDER BY b.osm_id`,
		lng, lat,
	)
	if err != nil {
		return nil, fmt.Errorf("country at point: %w", err)
	}
	defer rows.Close()

	var best *CountryBoundary
	for rows.Next() {
		var name *string
		row, err := scanCountryBoundaryRow(rows, &name)
		if err != nil {
			return nil, fmt.Errorf("scan country at point: %w", err)
		}
		if name == nil || strings.TrimSpace(*name) == "" {
			continue
		}
		candidate := CountryBoundary{Name: *name, Code: row.code()}
		if best == nil || (best.Code == "" && candidate.Code != "") {
			best = &candidate
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("country at point: %w", err)
	}
	return best, nil
}

// trackCountryCodes returns the country codes of all country boundaries the
// activity's track intersects. Activities without a track, and imports
// without osm_boundaries, yield an empty result.
func trackCountryCodes(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, activityID string) ([]string, error) {
	if !cols.table {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT `+countryBoundaryCodeSelect(cols)+`
		FROM activity_tracks t
		JOIN public.osm_boundaries b
		  ON b.admin_level = 2
		 AND t.track_full && b.geom
		 AND ST_Intersects(t.track_full, b.geom)
		WHERE t.activity_id = $1`,
		activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("track country codes: %w", err)
	}
	defer rows.Close()

	var codes []string
	for rows.Next() {
		row, err := scanCountryBoundaryRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan track country codes: %w", err)
		}
		if code := row.code(); code != "" {
			codes = append(codes, code)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("track country codes: %w", err)
	}
	return normalizeCountryCodes(codes), nil
}
