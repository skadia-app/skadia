package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Country boundaries are osm_boundaries rows with admin_level = 2.
//
// The boundary import stores the relation's ISO 3166-1 alpha-2 tag in
// osm_boundaries.country_code. Rows imported before that have no code, and a
// table recreated from an import schema without the column (or without the
// migration-managed source_region column) lacks the column entirely. Every
// query below therefore probes the optional columns first and never
// references a column that does not exist.
//
// Rows without a stored code fall back to source_region when the region is a
// single-country extract and the row is that region's largest country
// boundary. Extracts also contain complete enclaves (the italy extract
// carries San Marino and Vatican City), and those must not inherit the
// region's code.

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

// countryBoundaryCodeSelect returns the select list
// `stored_code, source_region, region_primary` for a country boundary
// aliased as b, using NULL/false for columns the table does not have.
// region_primary is only evaluated for rows without a stored code; it scans
// the region's country boundaries and costs nothing once codes are imported.
func countryBoundaryCodeSelect(cols osmBoundaryColumns) string {
	storedCode := "NULL::text"
	if cols.countryCode {
		storedCode = "b.country_code"
	}
	if !cols.sourceRegion {
		return storedCode + ", NULL::text, false"
	}
	return storedCode + `, b.source_region,
		CASE WHEN NULLIF(trim(` + storedCode + `), '') IS NULL THEN NOT EXISTS (
			SELECT 1 FROM public.osm_boundaries o
			WHERE o.admin_level = 2
			  AND o.source_region = b.source_region
			  AND ST_Area(Box2D(o.geom)::geometry) > ST_Area(Box2D(b.geom)::geometry)
		) ELSE false END`
}

// countryCodeForBoundary resolves the ISO 3166-1 alpha-2 code of one country
// boundary row: the stored code when valid, otherwise the source_region code
// when the row is its region's primary country boundary.
func countryCodeForBoundary(storedCode, sourceRegion *string, regionPrimary bool) string {
	if storedCode != nil {
		if code := normalizeCountryCode(*storedCode); code != "" {
			return code
		}
	}
	if regionPrimary && sourceRegion != nil {
		return countryCodeFromRegion(*sourceRegion)
	}
	return ""
}

// CountryBoundary is the country containing a point, from local boundary data.
type CountryBoundary struct {
	Name string
	// Code is the ISO 3166-1 alpha-2 code, or "" when it cannot be derived.
	Code string
}

// CountryAtPoint returns the country boundary containing the point. It returns
// nil without error when osm_boundaries is absent or no country contains the
// point. When several country rows match (the same country imported from two
// regions), a row with a derivable code wins.
func (db *DB) CountryAtPoint(ctx context.Context, lat, lng float64) (*CountryBoundary, error) {
	return countryAtPoint(ctx, db.Pool, lat, lng)
}

func countryAtPoint(ctx context.Context, q countryQuerier, lat, lng float64) (*CountryBoundary, error) {
	cols, err := probeOSMBoundaryColumns(ctx, q)
	if err != nil {
		return nil, err
	}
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
		var (
			name                     *string
			storedCode, sourceRegion *string
			regionPrimary            bool
		)
		if err := rows.Scan(&name, &storedCode, &sourceRegion, &regionPrimary); err != nil {
			return nil, fmt.Errorf("scan country at point: %w", err)
		}
		if name == nil || strings.TrimSpace(*name) == "" {
			continue
		}
		candidate := CountryBoundary{Name: *name, Code: countryCodeForBoundary(storedCode, sourceRegion, regionPrimary)}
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
func trackCountryCodes(ctx context.Context, q countryQuerier, activityID string) ([]string, error) {
	cols, err := probeOSMBoundaryColumns(ctx, q)
	if err != nil {
		return nil, err
	}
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
		var (
			storedCode, sourceRegion *string
			regionPrimary            bool
		)
		if err := rows.Scan(&storedCode, &sourceRegion, &regionPrimary); err != nil {
			return nil, fmt.Errorf("scan track country codes: %w", err)
		}
		if code := countryCodeForBoundary(storedCode, sourceRegion, regionPrimary); code != "" {
			codes = append(codes, code)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("track country codes: %w", err)
	}
	return normalizeCountryCodes(codes), nil
}
