package database

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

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
	// countryIndex reports the tables of the country boundary index
	// (osm/country_boundary_index.go).
	countryIndex bool
	// onStaleCountryIndex, when set, is called when a lookup meets a
	// country row without a current index row. It is set per call by
	// withOSMBoundaryColumns, never cached.
	onStaleCountryIndex func()
}

func (c osmBoundaryColumns) countryIndexStale() {
	if c.onStaleCountryIndex != nil {
		c.onStaleCountryIndex()
	}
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
		       ),
		       to_regclass('public.osm_country_boundary_sources') IS NOT NULL
		   AND to_regclass('public.osm_country_boundary_edges') IS NOT NULL
		   AND to_regclass('public.osm_country_boundary_cells') IS NOT NULL
		FROM (SELECT to_regclass('public.osm_boundaries')::oid AS oid) r
	`).Scan(&c.table, &c.countryCode, &c.sourceRegion, &c.countryIndex)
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
// with a fresh probe when the cached set turned out to be stale. Lookups that
// meet country rows without a current index row start a background refresh.
func withOSMBoundaryColumns[T any](ctx context.Context, db *DB, fn func(osmBoundaryColumns) (T, error)) (T, error) {
	cols, err := db.osmBoundaryColumns(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	cols.onStaleCountryIndex = db.countryIndexStale
	out, err := fn(cols)
	if err == nil || !isSchemaDriftError(err) {
		return out, err
	}
	db.invalidateOSMBoundaryColumns()
	if cols, err = db.osmBoundaryColumns(ctx); err != nil {
		var zero T
		return zero, err
	}
	cols.onStaleCountryIndex = db.countryIndexStale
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

// CountryShapeOSMIDBase is the osm_id base of catalogue-shape rows: country
// rows a rectangle area inserts into osm_boundaries from the catalogue
// polygon of a country whose own country file is not among the area's
// sources. The row of country code c1c2 has the id
// CountryShapeOSMIDBase + (c1 − 'A')·26 + (c2 − 'A') + 1, the same in every
// area. Real OSM ids stay far below the base.
const CountryShapeOSMIDBase int64 = 9_000_000_000_000_000

// countryShapeOSMIDMax is the largest catalogue-shape id ("ZZ").
const countryShapeOSMIDMax = CountryShapeOSMIDBase + 26*26

// CountryShapeOSMID returns the osm_id of the catalogue-shape row of an
// ISO 3166-1 alpha-2 code; false when code is not two letters.
func CountryShapeOSMID(code string) (int64, bool) {
	c := normalizeCountryCode(code)
	if c == "" {
		return 0, false
	}
	return CountryShapeOSMIDBase + int64(c[0]-'A')*26 + int64(c[1]-'A') + 1, true
}

// isCountryShape reports whether an osm_id is a catalogue-shape row.
func isCountryShape(osmID *int64) bool {
	return osmID != nil && *osmID > CountryShapeOSMIDBase && *osmID <= countryShapeOSMIDMax
}

// pickCountry chooses one row when several country boundaries contain the
// point: a real boundary wins over a catalogue shape (CountryShapeOSMIDBase),
// then a row with a derivable code wins over one without, otherwise the
// row with the lowest osm_id. Several rows occur when the same country was
// imported from two regions, or in disputed areas where two countries'
// boundaries overlap; there the choice is deterministic but arbitrary — the
// boundary data offers no basis to prefer one claim. Rows with the same
// osm_id (one country imported from two regions) come back in no defined
// order, with or without the index; among them the smaller code, then name,
// wins, so the result never depends on the row order.
func pickCountry(matches []countryBoundaryMatch) *CountryBoundary {
	var (
		best   *CountryBoundary
		bestID *int64
	)
	for _, m := range matches {
		if m.name == nil || strings.TrimSpace(*m.name) == "" {
			continue
		}
		c := CountryBoundary{Name: *m.name, Code: m.row.code()}
		if best == nil || countryBefore(c, m.osmID, *best, bestID) {
			best, bestID = &c, m.osmID
		}
	}
	return best
}

func countryBefore(a CountryBoundary, aID *int64, b CountryBoundary, bID *int64) bool {
	// A real boundary wins over a catalogue shape, also when it carries no
	// code (the point then gets no code rather than the shape's). Shapes are
	// simplified and buffered extract polygons that reach across borders, so
	// where both contain a point the real relation, tagged or not, is the
	// more reliable statement about that spot.
	if as, bs := isCountryShape(aID), isCountryShape(bID); as != bs {
		return !as
	}
	if (a.Code != "") != (b.Code != "") {
		return a.Code != ""
	}
	switch {
	case aID == nil && bID != nil:
		return false
	case aID != nil && bID == nil:
		return true
	case aID != nil && *aID != *bID:
		return *aID < *bID
	}
	if a.Code != b.Code {
		return a.Code < b.Code
	}
	return a.Name < b.Name
}

// Lookups with the country boundary index (osm/country_boundary_index.go).
//
// Both lookups select their candidate country rows like the lookups without
// the index (admin_level = 2 and an overlapping bounding box) and return them
// in the same order. The point lookup takes the box of a row with an index
// row from that index row (the Box2D of the same row version), which keeps
// every row that can contain the point; the track lookup uses the GiST index
// on osm_boundaries.geom. For
// each candidate the index decides only when its index row belongs to the
// candidate's visible row version (osm.CountryBoundaryIndexRowCurrentSQL)
// and the row is not exact_only; every other candidate gets the original test on the whole
// boundary. Where the index decides, the result equals the original test:
//
//   - Cells keep a margin of osm.CountryBoundaryMargin to the boundary, and
//     the root cell of a boundary extends beyond its box, so a point decided
//     from the cells (inside cell: inside; in no stored cell: outside) lies
//     farther than the margin from the boundary, where the floating-point
//     error of the original point-in-polygon test cannot change its answer.
//     A point in a boundary cell gets the original ST_Contains.
//   - The edges hold exactly the segments of the boundary. If a track
//     intersects an edge, the same PostGIS intersection test on the same
//     segments is part of the original ST_Intersects, so its answer is true.
//     If it intersects no edge, the track (one connected line of positive
//     length) lies entirely inside or entirely outside the boundary, and the
//     side of its first point decides: an inside cell or no cell decides as
//     for points; in a boundary cell the original point test decides, or the
//     original track test when the first point lies within the margin of the
//     boundary.
//
// A lookup that meets a candidate without a current index row, or with a
// failed one due for a retry, reports it, so a background refresh indexes it.

// countryBoundaryMatch is one country row a lookup matched.
type countryBoundaryMatch struct {
	osmID *int64
	name  *string
	row   countryBoundaryRow
	// key is the key of the looked-up point in a batched lookup
	// (countryAtPointsMatches), "" for a track.
	key string
}

// countryLookupResult is the outcome of one lookup: the matched country rows
// in osm_id order, and whether a candidate had no current index row.
type countryLookupResult struct {
	matches   []countryBoundaryMatch
	unindexed bool
}

// countryIndexRowJoin joins the index row of candidate b, if it is current;
// clusterID is the SQL expression for the cluster's system identifier.
func countryIndexRowJoin(clusterID string) string {
	return `
		LEFT JOIN public.osm_country_boundary_sources s ON ` + osm.CountryBoundaryIndexRowCurrent(clusterID)
}

// countryLookupColumns returns the select list of the outer lookup query on
// subquery x: key, hit, indexed, osm_id, name, stored code, source region and the
// Box2D of the whole boundary. The box is read from the index row, which
// stored it for the same row version (a row whose copy failed has none), or
// else computed, and only for hits: computing it reads the whole geometry.
const countryLookupColumns = `x.key, x.hit, x.indexed AND NOT x.retry_due, x.osm_id, x.name, x.stored_code, x.source_region,
		CASE WHEN NOT x.hit THEN 0 WHEN x.min_lon IS NOT NULL THEN x.min_lon ELSE ST_XMin(Box2D(x.geom)) END,
		CASE WHEN NOT x.hit THEN 0 WHEN x.min_lat IS NOT NULL THEN x.min_lat ELSE ST_YMin(Box2D(x.geom)) END,
		CASE WHEN NOT x.hit THEN 0 WHEN x.max_lon IS NOT NULL THEN x.max_lon ELSE ST_XMax(Box2D(x.geom)) END,
		CASE WHEN NOT x.hit THEN 0 WHEN x.max_lat IS NOT NULL THEN x.max_lat ELSE ST_YMax(Box2D(x.geom)) END`

// countryCandidateColumns returns the candidate columns of row b the outer
// query reads, with NULL for optional columns the table does not have.
func countryCandidateColumns(cols osmBoundaryColumns) string {
	storedCode := "NULL::text"
	if cols.countryCode {
		storedCode = "b.country_code"
	}
	sourceRegion := "NULL::text"
	if cols.sourceRegion {
		sourceRegion = "b.source_region"
	}
	return `b.osm_id, b.name, b.geom, ` + storedCode + ` AS stored_code, ` + sourceRegion + ` AS source_region,
		       s.boundary_id IS NOT NULL AS indexed, s.min_lon, s.min_lat, s.max_lon, s.max_lat,
		       coalesce(s.failed_at < now() - interval '` + strconv.Itoa(int(osm.CountryBoundaryFailureRetry/time.Hour)) + ` hours', false) AS retry_due`
}

func scanCountryLookup(rows pgx.Rows, err error) (countryLookupResult, error) {
	var res countryLookupResult
	if err != nil {
		return res, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			hit, indexed bool // indexed: a current index row not due for a retry
			m            countryBoundaryMatch
		)
		row, err := scanCountryBoundaryRow(rows, &m.key, &hit, &indexed, &m.osmID, &m.name)
		if err != nil {
			return res, err
		}
		if !indexed {
			res.unindexed = true
		}
		if hit {
			m.row = row
			res.matches = append(res.matches, m)
		}
	}
	return res, rows.Err()
}

// countryIndexSavepoint guards the index attempt inside a caller's
// transaction.
const countryIndexSavepoint = "skadia_country_index_lookup"

// countryClusterIDKey keeps the cluster's system identifier in the custom
// data of each connection: reading it costs a read of the control file, and
// it never changes for the lifetime of a connection. A connection opened
// after the server was replaced (a restore, an upgrade) reads it anew.
const countryClusterIDKey = "skadia.country_boundary_cluster_id"

func connClusterID(ctx context.Context, conn *pgx.Conn) (int64, error) {
	data := conn.PgConn().CustomData()
	if id, ok := data[countryClusterIDKey].(int64); ok {
		return id, nil
	}
	var id int64
	if err := conn.QueryRow(ctx, osm.CountryBoundaryClusterIDSQL).Scan(&id); err != nil {
		return 0, err
	}
	data[countryClusterIDKey] = id
	return id, nil
}

// tryCountryIndex runs the lookup query that query builds, with the
// cluster's system identifier as its last parameter. ok = false means the
// index tables vanished since the column probe.
//
// Inside a caller's transaction the query runs in a savepoint, so a failed
// attempt leaves the transaction usable for the lookup without the index.
// That costs one round trip more than the lookup without the index: the
// SAVEPOINT must complete before the query is sent, because the driver
// prepares a new statement ahead of a batch, and a failed prepare outside
// the savepoint would abort the caller's transaction. The query and RELEASE
// then go out together in one pipelined batch; a failed attempt costs one
// more round trip for ROLLBACK TO SAVEPOINT.
func tryCountryIndex(ctx context.Context, q countryQuerier, query func(clusterID string) string, args ...any) (out countryLookupResult, ok bool, err error) {
	param := "$" + strconv.Itoa(len(args)+1) + "::bigint"
	switch q := q.(type) {
	case pgx.Tx:
		out, err = tryCountryIndexInTx(ctx, q, query(param), args)
	case *pgxpool.Pool:
		var conn *pgxpool.Conn
		if conn, err = q.Acquire(ctx); err == nil {
			var id int64
			if id, err = connClusterID(ctx, conn.Conn()); err == nil {
				out, err = scanCountryLookup(conn.Query(ctx, query(param), append(args, id)...))
			}
			conn.Release()
		}
	default:
		out, err = scanCountryLookup(q.Query(ctx, query(`(`+osm.CountryBoundaryClusterIDSQL+`)`), args...))
	}
	if err != nil {
		if isSchemaDriftError(err) {
			return countryLookupResult{}, false, nil
		}
		return countryLookupResult{}, false, err
	}
	return out, true, nil
}

func tryCountryIndexInTx(ctx context.Context, tx pgx.Tx, sql string, args []any) (out countryLookupResult, err error) {
	if _, err := tx.Exec(ctx, `SAVEPOINT `+countryIndexSavepoint); err != nil {
		return countryLookupResult{}, err
	}
	id, err := connClusterID(ctx, tx.Conn())
	if err == nil {
		batch := &pgx.Batch{}
		batch.Queue(sql, append(args, id)...)
		batch.Queue(`RELEASE SAVEPOINT ` + countryIndexSavepoint)
		br := tx.SendBatch(ctx, batch)
		out, err = scanCountryLookup(br.Query())
		if err == nil {
			_, err = br.Exec()
		}
		if closeErr := br.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		if _, rbErr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT `+countryIndexSavepoint); rbErr != nil {
			return countryLookupResult{}, fmt.Errorf("%w (rollback to savepoint: %v)", err, rbErr)
		}
		if _, rbErr := tx.Exec(ctx, `RELEASE SAVEPOINT `+countryIndexSavepoint); rbErr != nil {
			return countryLookupResult{}, fmt.Errorf("%w (release savepoint: %v)", err, rbErr)
		}
		return countryLookupResult{}, err
	}
	return out, nil
}

// countryAtPoint returns the country boundary whose interior contains the
// point (ST_Contains semantics: a point on a border lies in neither country).
func countryAtPoint(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, lat, lng float64) (*CountryBoundary, error) {
	matches, err := countryAtPointMatches(ctx, q, cols, lat, lng)
	if err != nil {
		return nil, err
	}
	return pickCountry(matches), nil
}

// countryAtPointMatches returns every country row whose interior contains
// the point, in osm_id order.
func countryAtPointMatches(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, lat, lng float64) ([]countryBoundaryMatch, error) {
	return countryAtPointsMatches(ctx, q, cols,
		`SELECT ''::text AS key, ST_SetSRID(ST_MakePoint($1, $2), 4326) AS geom`, lng, lat)
}

// countryAtPointsMatches returns, for every point of the subquery points,
// every country row whose interior contains it, ordered by the point's key
// and osm_id. points has the columns key (text) and geom (a point in SRID
// 4326); args are its parameters.
func countryAtPointsMatches(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, points string, args ...any) ([]countryBoundaryMatch, error) {
	if !cols.table {
		return nil, nil
	}
	if cols.countryIndex {
		res, ok, err := tryCountryIndex(ctx, q, func(clusterID string) string {
			// The cells are probed once per point for every boundary (pc),
			// not once per point and candidate row. A candidate with an index
			// row is matched by the box stored there (the Box2D of the same
			// row version; a point inside the boundary lies inside it), so
			// its geometry is read only for exact tests. With several copies
			// of a country (one per import region), reading each copy's box
			// from its geometry for every point dominated the cost.
			return `
				WITH pt AS MATERIALIZED (
					SELECT p.key, p.geom, ST_X(p.geom) AS x, ST_Y(p.geom) AS y, row_number() OVER () AS pt_id
					FROM (` + points + `) p
				), pc AS (
					SELECT pt.pt_id, c.boundary_id, bool_or(c.inside) AS inside
					FROM pt
					JOIN public.osm_country_boundary_cells c ON c.geom && pt.geom AND ST_Intersects(c.geom, pt.geom)
					GROUP BY pt.pt_id, c.boundary_id
				)
				SELECT ` + countryLookupColumns + `
				FROM (
					SELECT pt.key, ` + countryCandidateColumns(cols) + `,
					       CASE
					           WHEN s.boundary_id IS NULL OR s.exact_only THEN ST_Contains(b.geom, pt.geom)
					           ELSE CASE pc.inside
					                    WHEN true THEN true
					                    WHEN false THEN ST_Contains(b.geom, pt.geom)
					                    ELSE false
					                END
					       END AS hit
					FROM pt
					JOIN (public.osm_boundaries b` + countryIndexRowJoin(clusterID) + `)
					  ON b.admin_level = 2
					 AND CASE WHEN s.min_lon IS NOT NULL
					          THEN pt.x BETWEEN s.min_lon AND s.max_lon AND pt.y BETWEEN s.min_lat AND s.max_lat
					          ELSE b.geom && pt.geom
					     END
					LEFT JOIN pc ON pc.pt_id = pt.pt_id AND pc.boundary_id = s.boundary_id
					OFFSET 0
				) x
				WHERE x.hit OR NOT x.indexed OR x.retry_due
				ORDER BY x.key, x.osm_id`
		}, args...)
		if err != nil {
			return nil, fmt.Errorf("country at point: %w", err)
		}
		if ok {
			if res.unindexed {
				cols.countryIndexStale()
			}
			return res.matches, nil
		}
	}

	rows, err := q.Query(ctx, `
		SELECT pt.key, b.osm_id, b.name, `+countryBoundaryCodeSelect(cols)+`
		FROM (`+points+`) pt
		JOIN public.osm_boundaries b
		  ON b.admin_level = 2
		 AND b.geom && pt.geom
		 AND ST_Contains(b.geom, pt.geom)
		ORDER BY pt.key, b.osm_id`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("country at point: %w", err)
	}
	defer rows.Close()
	var matches []countryBoundaryMatch
	for rows.Next() {
		var m countryBoundaryMatch
		row, err := scanCountryBoundaryRow(rows, &m.key, &m.osmID, &m.name)
		if err != nil {
			return nil, fmt.Errorf("scan country at point: %w", err)
		}
		m.row = row
		matches = append(matches, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("country at point: %w", err)
	}
	return matches, nil
}

// countryCodesAtPoints resolves the country codes of many points in one
// lookup, with the choice of countryAtPoint (pickCountry). points is a
// subquery as for countryAtPointsMatches. The result maps each key whose
// point lies in a country with a derivable code to that code.
func countryCodesAtPoints(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, points string, args ...any) (map[string]string, error) {
	matches, err := countryAtPointsMatches(ctx, q, cols, points, args...)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i := 0; i < len(matches); {
		j := i + 1
		for j < len(matches) && matches[j].key == matches[i].key {
			j++
		}
		if c := pickCountry(matches[i:j]); c != nil && c.Code != "" {
			out[matches[i].key] = c.Code
		}
		i = j
	}
	return out, nil
}

// trackCountryCodes returns the country codes of all country boundaries the
// activity's track intersects; a catalogue shape counts only where the track
// leaves the real boundaries it intersects (shapesOutsideRealBoundaries). Activities without a track, and imports
// without osm_boundaries, yield an empty result.
func trackCountryCodes(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, activityID string) ([]string, error) {
	matches, err := trackCountryMatches(ctx, q, cols, activityID)
	if err != nil {
		return nil, err
	}
	var (
		codes             []string
		realIDs, shapeIDs []int64
		shapeCodes        = map[int64]string{}
	)
	for _, m := range matches {
		code := m.row.code()
		switch {
		case isCountryShape(m.osmID):
			if code != "" {
				shapeIDs = append(shapeIDs, *m.osmID)
				shapeCodes[*m.osmID] = code
			}
		case m.osmID != nil:
			realIDs = append(realIDs, *m.osmID)
			fallthrough
		default:
			if code != "" {
				codes = append(codes, code)
			}
		}
	}
	if len(shapeIDs) > 0 {
		kept := shapeIDs
		if len(realIDs) > 0 {
			if kept, err = shapesOutsideRealBoundaries(ctx, q, activityID, shapeIDs, realIDs); err != nil {
				return nil, err
			}
		}
		for _, id := range kept {
			codes = append(codes, shapeCodes[id])
		}
	}
	return normalizeCountryCodes(codes), nil
}

// shapesOutsideRealBoundaries returns the catalogue shapes (shapeIDs) the
// part of the activity's track outside the real boundaries (realIDs) still
// intersects. A real boundary, tagged with a code or not, wins over a shape
// (see countryBefore): the simplified, buffered shapes reach across the
// border, so a track inside a real country that only runs through a
// neighbour's shape must not list the neighbour. Rows with the
// same osm_id are copies of one boundary imported from several regions; one
// copy per id is subtracted.
func shapesOutsideRealBoundaries(ctx context.Context, q countryQuerier, activityID string, shapeIDs, realIDs []int64) ([]int64, error) {
	rows, err := q.Query(ctx, `
		WITH RECURSIVE reals AS MATERIALIZED (
			SELECT row_number() OVER (ORDER BY x.osm_id) AS n, x.geom
			FROM (
				SELECT DISTINCT ON (b.osm_id) b.osm_id, b.geom
				FROM public.osm_boundaries b
				WHERE b.admin_level = 2 AND b.osm_id = ANY($3)
				ORDER BY b.osm_id
			) x
		), rest AS (
			SELECT 0::bigint AS n, t.track_full::geometry AS g
			FROM activity_tracks t
			WHERE t.activity_id = $1
			UNION ALL
			SELECT reals.n, ST_Difference(rest.g, reals.geom)
			FROM rest JOIN reals ON reals.n = rest.n + 1
			WHERE NOT ST_IsEmpty(rest.g)
		), outside AS (
			SELECT g FROM rest ORDER BY n DESC LIMIT 1
		)
		SELECT DISTINCT b.osm_id
		FROM outside o
		JOIN public.osm_boundaries b
		  ON b.admin_level = 2
		 AND b.osm_id = ANY($2)
		 AND b.geom && o.g
		 AND ST_Intersects(b.geom, o.g)
		WHERE NOT ST_IsEmpty(o.g)
		ORDER BY b.osm_id`,
		activityID, shapeIDs, realIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("track outside real boundaries: %w", err)
	}
	defer rows.Close()
	var kept []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan track outside real boundaries: %w", err)
		}
		kept = append(kept, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("track outside real boundaries: %w", err)
	}
	return kept, nil
}

// trackCountryMatches returns every country row the activity's track
// intersects, in osm_id order.
func trackCountryMatches(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, activityID string) ([]countryBoundaryMatch, error) {
	if !cols.table {
		return nil, nil
	}
	if cols.countryIndex {
		whole := `ST_Intersects(t.l, b.geom)`
		res, ok, err := tryCountryIndex(ctx, q, func(clusterID string) string {
			return `
				SELECT ` + countryLookupColumns + `
				FROM (
					SELECT ''::text AS key, ` + countryCandidateColumns(cols) + `,
					       CASE
					           WHEN s.boundary_id IS NULL OR s.exact_only OR NOT t.simple THEN ` + whole + `
					           ELSE (
					               SELECT CASE
					                   WHEN si.inside THEN true
					                   WHEN EXISTS (
					                       SELECT 1 FROM public.osm_country_boundary_edges e
					                       WHERE e.boundary_id = s.boundary_id
					                         AND e.geom && t.l AND ST_Intersects(t.l, e.geom))
					                       THEN true
					                   WHEN si.inside IS NULL THEN false
					                   WHEN EXISTS (
					                       SELECT 1 FROM public.osm_country_boundary_edges e
					                       WHERE e.boundary_id = s.boundary_id
					                         AND ST_DWithin(e.geom, t.s0, ` + strconv.FormatFloat(osm.CountryBoundaryMargin, 'g', -1, 64) + `))
					                       THEN ` + whole + `
					                   ELSE ST_Intersects(b.geom, t.s0)
					               END
					               FROM (
					                   -- NULL: the first point lies in no cell (outside);
					                   -- false: in a boundary cell; true: in an inside cell.
					                   SELECT bool_or(c.inside) AS inside
					                   FROM public.osm_country_boundary_cells c
					                   WHERE c.boundary_id = s.boundary_id
					                     AND c.geom && t.s0 AND ST_Intersects(c.geom, t.s0)
					               ) si
					           )
					       END AS hit
					FROM (
						SELECT tr.track_full AS l, ST_StartPoint(tr.track_full) AS s0,
						       -- One connected line of positive length (a valid line);
						       -- anything else gets the original test.
						       coalesce(ST_Length(tr.track_full) > 0, false) AS simple
						FROM activity_tracks tr
						WHERE tr.activity_id = $1
					) t
					JOIN public.osm_boundaries b ON b.admin_level = 2 AND t.l && b.geom
					` + countryIndexRowJoin(clusterID) + `
					OFFSET 0
				) x
				WHERE x.hit OR NOT x.indexed OR x.retry_due
				ORDER BY x.osm_id`
		}, activityID)
		if err != nil {
			return nil, fmt.Errorf("track country codes: %w", err)
		}
		if ok {
			if res.unindexed {
				cols.countryIndexStale()
			}
			return res.matches, nil
		}
	}

	rows, err := q.Query(ctx, `
		SELECT b.osm_id, b.name, `+countryBoundaryCodeSelect(cols)+`
		FROM activity_tracks t
		JOIN public.osm_boundaries b
		  ON b.admin_level = 2
		 AND t.track_full && b.geom
		 AND ST_Intersects(t.track_full, b.geom)
		WHERE t.activity_id = $1
		ORDER BY b.osm_id`,
		activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("track country codes: %w", err)
	}
	defer rows.Close()
	var matches []countryBoundaryMatch
	for rows.Next() {
		var m countryBoundaryMatch
		row, err := scanCountryBoundaryRow(rows, &m.osmID, &m.name)
		if err != nil {
			return nil, fmt.Errorf("scan track country codes: %w", err)
		}
		m.row = row
		matches = append(matches, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("track country codes: %w", err)
	}
	return matches, nil
}
