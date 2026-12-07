package osm

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Country boundary lookup index.
//
// Country boundaries (osm_boundaries rows with admin_level = 2) are polygons
// with up to hundreds of thousands of vertices; testing a track or a point
// against a whole polygon costs up to seconds. The lookups in the database
// package decide most cases from a derived index per country row and leave
// every case near a border to the original test on the whole boundary:
//
//	osm_country_boundary_sources  one row per indexed row version of
//	                              osm_boundaries: row_ctid, row_xmin, osm_id,
//	                              the geometry's Box2D, exact_only
//	osm_country_boundary_edges    the rings cut into runs of at most
//	                              countryBoundaryEdgeVertices consecutive original
//	                              vertices. Their segments are exactly the
//	                              segments of the boundary; no coordinate is new.
//	osm_country_boundary_cells    a cell tree over the boundary's box, grown by
//	                              countryBoundaryRootMargin. A cell farther than
//	                              CountryBoundaryMargin from every edge lies
//	                              entirely on one side of the boundary; it is
//	                              stored as inside (inside = true) when its centre
//	                              is inside the boundary and dropped when outside.
//	                              Cells within the margin are split down to
//	                              countryBoundaryCellSize and stored as boundary
//	                              cells (inside = false).
//
// A split halves the long sides of a cell (two or four children). The tree
// tiles the grown box exactly: the children of a split use the same computed
// midpoint, so a point of the box lies in an inside cell, a boundary cell or
// a dropped outside cell. How the lookups use this, and why
// their results equal the tests on the whole boundaries, is described at
// countryAtPointMatches and trackCountryMatches in the database package.
//
// An index row belongs to one row version of osm_boundaries, identified by
// the database cluster (system identifier), the table's data file
// (relfilenode), the version's location in that file (ctid) and the
// transaction that wrote it (xmin); CountryBoundaryIndexRowCurrentSQL is the
// test. The data of a row version never changes. A location in a data file
// is reused only after the version there is dead and pruned, which needs its
// writing transaction to have ended, so the next version there has a later
// transaction ID. Rewrites that move rows with their xmin (VACUUM FULL,
// CLUSTER) or reload them in one transaction (TRUNCATE and refill, table
// repair) write a new data file; a logical restore writes new files as well,
// and into another cluster also changes the system identifier. Lookups use
// an index row only while all four values match the visible row (and its
// osm_id), and test every other country row exactly. The values are unique
// except across a transaction ID or OID wraparound, which would also need
// the old index row to survive four billion transactions or OIDs without a
// refresh in between; they are treated as practically unique.
//
// RefreshCountryBoundaryIndex builds incrementally: it drops index rows whose
// row version is gone and builds the missing ones, each country row in its
// own short transactions and within a time budget, so an import only pays
// for the rows it changed and no row can stall the others.

const (
	// countryBoundaryEdgeVertices is the maximum number of vertices per edge run.
	countryBoundaryEdgeVertices = 64
	// CountryBoundaryMargin (degrees, about 1 mm) separates cells that are
	// decided from the index from cells near the boundary. It must exceed the
	// floating-point error of the point-in-polygon test that decides a lookup
	// far from the boundary: PostGIS's point-in-ring side test on coordinates
	// of magnitude at most 360 errs by far less than 1e-12 degrees in the
	// distance to an edge, so 1e-8 keeps a safety factor above 1e4. A larger
	// margin only turns more cells into boundary cells.
	CountryBoundaryMargin = 1e-8
	// countryBoundaryCellSize (degrees, about 1 km) is the size below which
	// boundary cells are no longer split. Points in boundary cells are tested
	// against the whole boundary.
	countryBoundaryCellSize = 0.01
	// countryBoundaryMaxDepth caps the depth of the cell tree; 16 halvings
	// take even a box spanning all longitudes below countryBoundaryCellSize.
	countryBoundaryMaxDepth = 16
	// countryBoundaryRootMargin grows the root cell beyond the stored box of
	// the boundary, so every point outside the root cell is farther than
	// CountryBoundaryMargin from the boundary.
	countryBoundaryRootMargin = 1e-6
)

// CountryBoundaryIndexLockKey serializes builds of the country boundary
// index across processes (session-level advisory lock). It is listed in the
// database package's lock registry as LockCountryBoundaryIndex.
const CountryBoundaryIndexLockKey int64 = 0x6669747069705f40

// countryBoundaryIndexableSQL tells whether the copied geometry g can be
// indexed: the reasoning about boundary, inside and outside holds for valid,
// non-empty, two-dimensional (Multi)Polygons. Every other row is tested
// against the whole boundary.
const countryBoundaryIndexableSQL = `coalesce(GeometryType(g) IN ('POLYGON', 'MULTIPOLYGON')
	AND ST_NDims(g) = 2 AND NOT ST_IsEmpty(g) AND ST_IsValid(g), false)`

// CountryBoundaryClusterIDSQL yields the system identifier of the database
// cluster. It reads the cluster's control file; frequent callers read it
// once per connection and pass it to CountryBoundaryIndexRowCurrent.
const CountryBoundaryClusterIDSQL = `SELECT system_identifier FROM pg_control_system()`

// CountryBoundaryIndexRowCurrent returns the condition under which index
// row s (osm_country_boundary_sources) belongs to the visible osm_boundaries
// row b, with clusterID an SQL expression for the cluster's system
// identifier.
func CountryBoundaryIndexRowCurrent(clusterID string) string {
	return `s.row_ctid = b.ctid AND s.row_xmin = b.xmin::text::bigint
	AND s.row_file = (SELECT pg_relation_filenode('public.osm_boundaries'))
	AND s.cluster_id = ` + clusterID + `
	AND s.osm_id IS NOT DISTINCT FROM b.osm_id`
}

// CountryBoundaryIndexRowCurrentSQL is CountryBoundaryIndexRowCurrent with
// the system identifier read by the statement itself.
var CountryBoundaryIndexRowCurrentSQL = CountryBoundaryIndexRowCurrent(`(` + CountryBoundaryClusterIDSQL + `)`)

// CountryBoundaryFailureRetry is how long a country row whose copy or build
// failed stays with the exact test before it is tried again. A changed row
// version is tried at once. Lookups that meet a row due for a retry start a
// background refresh, as for a row without an index row.
const CountryBoundaryFailureRetry = 24 * time.Hour

// countryBoundaryRowBudget bounds copying and building one country row. A
// row over budget is left to the exact test like a failed one, so it cannot
// hold up the rows after it. A variable for tests.
var countryBoundaryRowBudget = 10 * time.Minute

// CountryBoundaryIndexStats reports one refresh.
type CountryBoundaryIndexStats struct {
	Removed   int // index rows of row versions that are gone, or due for a retry
	Added     int // country rows indexed
	ExactOnly int // of Added: rows left to the exact test
	Failed    int // of ExactOnly: rows whose copy or build failed
	Skipped   bool
}

func (s CountryBoundaryIndexStats) changed() bool { return s.Removed > 0 || s.Added > 0 }

// regionImportLockKey is the advisory lock key RunPerRegion holds while it
// imports regionID.
func regionImportLockKey(regionID string) int64 {
	h := fnv.New32a()
	h.Write([]byte(regionID))
	return int64(h.Sum32())
}

// countryBoundaryTestHook, when set by tests, runs in the transaction of the
// step ("copy", "store" or "build") of each country row and can fail it.
var countryBoundaryTestHook func(ctx context.Context, step string, tx pgx.Tx, osmID *int64) error

// RefreshCountryBoundaryIndex brings the country boundary index up to date
// with osm_boundaries: it removes index rows whose row version is gone, and
// those of failed rows due for a retry, and indexes every country row
// without a current index row.
//
// One process builds at a time. With wait the call blocks until a build
// elsewhere finishes; use it after writing osm_boundaries. Without wait it
// returns at once (Skipped) while another build runs or while an OSM region
// import holds its lock. A database without osm_boundaries or the index
// tables is left alone.
//
// Every country row is copied in a short transaction and built from the copy
// in a second one, so osm_boundaries is never locked while a row is built,
// no transaction spans the whole refresh, and an interrupted refresh keeps
// the rows it finished. Small rows come first. A row whose copy or build
// fails or exceeds countryBoundaryRowBudget is stored as exact_only and
// tried again after CountryBoundaryFailureRetry or once its row version
// changes. Lookups are never blocked.
func RefreshCountryBoundaryIndex(ctx context.Context, pool *pgxpool.Pool, wait bool) (CountryBoundaryIndexStats, error) {
	return refreshCountryBoundaryIndexRows(ctx, pool, wait, "")
}

// RefreshCountryBoundaryIndexForRegion is RefreshCountryBoundaryIndex with
// wait, building only the country rows of one import region (all rows when
// osm_boundaries has no source_region column). Index rows of vanished row
// versions are removed for all regions.
func RefreshCountryBoundaryIndexForRegion(ctx context.Context, pool *pgxpool.Pool, region string) (CountryBoundaryIndexStats, error) {
	return refreshCountryBoundaryIndexRows(ctx, pool, true, region)
}

type countryBoundaryRowVersion struct {
	ctid  string
	xmin  int64
	osmID *int64
}

func refreshCountryBoundaryIndexRows(ctx context.Context, pool *pgxpool.Pool, wait bool, region string) (CountryBoundaryIndexStats, error) {
	var stats CountryBoundaryIndexStats
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return stats, fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Release()

	locked, err := lockCountryBoundaryIndex(ctx, conn, wait)
	if err != nil {
		return stats, err
	}
	if !locked {
		stats.Skipped = true
		return stats, nil
	}
	defer unlockCountryBoundaryIndex(conn)

	var hasBoundaries, hasIndex, hasRegion bool
	if err := conn.QueryRow(ctx, `
		SELECT to_regclass('public.osm_boundaries') IS NOT NULL,
		       to_regclass('public.osm_country_boundary_sources') IS NOT NULL
		   AND to_regclass('public.osm_country_boundary_edges') IS NOT NULL
		   AND to_regclass('public.osm_country_boundary_cells') IS NOT NULL,
		       EXISTS (SELECT 1 FROM pg_attribute
		               WHERE attrelid = to_regclass('public.osm_boundaries') AND attname = 'source_region'
		                 AND attnum > 0 AND NOT attisdropped)`,
	).Scan(&hasBoundaries, &hasIndex, &hasRegion); err != nil {
		return stats, fmt.Errorf("probe country boundary tables: %w", err)
	}
	if !hasBoundaries || !hasIndex {
		return stats, nil
	}

	if !wait {
		running, err := regionImportRunning(ctx, conn)
		if err != nil {
			return stats, err
		}
		if running {
			// The import refreshes the index when it finishes.
			stats.Skipped = true
			return stats, nil
		}
	}

	// Index rows of row versions that are gone, and failed rows due for a
	// retry; their edges and cells go with them.
	tag, err := conn.Exec(ctx, `
		DELETE FROM public.osm_country_boundary_sources s
		WHERE NOT EXISTS (
			SELECT 1 FROM public.osm_boundaries b
			WHERE b.ctid = s.row_ctid AND b.admin_level = 2 AND `+CountryBoundaryIndexRowCurrentSQL+`
		)
		   OR s.failed_at < now() - $1::interval`, CountryBoundaryFailureRetry.String())
	if err != nil {
		return stats, fmt.Errorf("remove stale country boundary index rows: %w", err)
	}
	stats.Removed = int(tag.RowsAffected())

	regionFilter, args := "", []any{}
	if region != "" && hasRegion {
		regionFilter, args = "AND b.source_region = $1", []any{region}
	}
	// pg_column_size reads the stored size without decompressing the
	// geometry; small rows first, so many rows are done before a large one.
	rows, err := conn.Query(ctx, `
		SELECT b.ctid::text, b.xmin::text::bigint, b.osm_id
		FROM public.osm_boundaries b
		WHERE b.admin_level = 2 `+regionFilter+`
		  AND NOT EXISTS (SELECT 1 FROM public.osm_country_boundary_sources s WHERE `+CountryBoundaryIndexRowCurrentSQL+`)
		ORDER BY pg_column_size(b.geom), b.osm_id, b.ctid`, args...)
	if err != nil {
		return stats, fmt.Errorf("list unindexed country rows: %w", err)
	}
	missing, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (countryBoundaryRowVersion, error) {
		var v countryBoundaryRowVersion
		return v, r.Scan(&v.ctid, &v.xmin, &v.osmID)
	})
	if err != nil {
		return stats, fmt.Errorf("list unindexed country rows: %w", err)
	}

	if len(missing) > 0 {
		if _, err := conn.Exec(ctx, `
			CREATE TEMP TABLE IF NOT EXISTS country_boundary_copy (
				row_file OID, cluster_id BIGINT, row_ctid TID, row_xmin BIGINT, osm_id BIGINT,
				min_lon DOUBLE PRECISION, min_lat DOUBLE PRECISION,
				max_lon DOUBLE PRECISION, max_lat DOUBLE PRECISION,
				g GEOMETRY
			);
			CREATE TEMP TABLE IF NOT EXISTS country_boundary_edges_copy (geom GEOMETRY);
			CREATE INDEX IF NOT EXISTS country_boundary_edges_copy_geom ON pg_temp.country_boundary_edges_copy USING GIST (geom)`); err != nil {
			return stats, fmt.Errorf("create country boundary copy: %w", err)
		}
		defer func() {
			_, _ = conn.Exec(context.Background(),
				`DROP TABLE IF EXISTS pg_temp.country_boundary_copy, pg_temp.country_boundary_edges_copy`)
		}()
	}
	start := time.Now()
	for _, v := range missing {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		res, err := indexCountryBoundaryRow(ctx, conn, v)
		if err != nil {
			return stats, err
		}
		if res.added {
			stats.Added++
			if res.exactOnly {
				stats.ExactOnly++
			}
			if res.failed {
				stats.Failed++
			}
		}
	}

	if stats.changed() {
		if _, err := conn.Exec(ctx, `ANALYZE public.osm_country_boundary_sources, public.osm_country_boundary_edges,
			public.osm_country_boundary_cells`); err != nil {
			slog.Warn("country boundary index: analyze failed", "error", err)
		}
		slog.Info("country boundary index refreshed",
			"removed", stats.Removed, "added", stats.Added, "exact_only", stats.ExactOnly,
			"failed", stats.Failed, "build_ms", time.Since(start).Milliseconds())
	}
	return stats, nil
}

type countryBoundaryRowResult struct{ added, exactOnly, failed bool }

// countryBoundaryRowError reports whether err failed only the current row:
// the server rejected a statement (including the row budget's statement
// timeout) while the caller's context is alive, so the connection is usable.
// Shortage of resources (class 53), system errors (58) and operator
// intervention other than a statement cancel (57P) end the refresh instead,
// so they do not mark every remaining row as failed.
func countryBoundaryRowError(ctx context.Context, err error) bool {
	var pgErr *pgconn.PgError
	if ctx.Err() != nil || !errors.As(err, &pgErr) {
		return false
	}
	return !strings.HasPrefix(pgErr.Code, "53") && !strings.HasPrefix(pgErr.Code, "58") &&
		!strings.HasPrefix(pgErr.Code, "57P")
}

// setCountryBoundaryBudget limits the next statements of tx to the time left
// until deadline.
func setCountryBoundaryBudget(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	ms := max(time.Until(deadline).Milliseconds(), 1)
	_, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, strconv.FormatInt(ms, 10))
	return err
}

// indexCountryBoundaryRow copies one country row version and builds its
// index rows. A row version gone by now is skipped; a row whose copy or
// build fails is stored as exact_only.
func indexCountryBoundaryRow(ctx context.Context, conn *pgxpool.Conn, v countryBoundaryRowVersion) (countryBoundaryRowResult, error) {
	deadline := time.Now().Add(countryBoundaryRowBudget)
	copied, err := copyCountryBoundaryRow(ctx, conn, v, deadline)
	if err != nil {
		if !countryBoundaryRowError(ctx, err) {
			return countryBoundaryRowResult{}, err
		}
		return recordCountryBoundaryFailure(ctx, conn, v, err)
	}
	if !copied {
		return countryBoundaryRowResult{}, nil
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return countryBoundaryRowResult{}, fmt.Errorf("begin country boundary build: %w", err)
	}
	defer tx.Rollback(context.Background())

	var (
		boundaryID int64
		osmID      *int64
		indexable  bool
	)
	// The validity test reads the whole geometry, so it runs within the
	// row's budget, and its failure only fails the row.
	if err := setCountryBoundaryBudget(ctx, tx, deadline); err != nil {
		return countryBoundaryRowResult{}, fmt.Errorf("set country boundary budget: %w", err)
	}
	if countryBoundaryTestHook != nil {
		if err := countryBoundaryTestHook(ctx, "store", tx, v.osmID); err != nil {
			return countryBoundaryStoreFailure(ctx, conn, tx, v, err)
		}
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO public.osm_country_boundary_sources
			(row_file, cluster_id, row_ctid, row_xmin, osm_id, min_lon, min_lat, max_lon, max_lat, exact_only)
		SELECT row_file, cluster_id, row_ctid, row_xmin, osm_id, min_lon, min_lat, max_lon, max_lat,
		       NOT `+countryBoundaryIndexableSQL+`
		FROM pg_temp.country_boundary_copy
		ON CONFLICT (row_file, row_ctid, row_xmin) DO NOTHING
		RETURNING boundary_id, osm_id, NOT exact_only`,
	).Scan(&boundaryID, &osmID, &indexable); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Indexed meanwhile (only possible without the build lock).
			return countryBoundaryRowResult{}, nil
		}
		return countryBoundaryStoreFailure(ctx, conn, tx, v, fmt.Errorf("store country boundary index row: %w", err))
	}
	res := countryBoundaryRowResult{added: true, exactOnly: !indexable}
	if indexable {
		if err := buildCountryBoundaryEntry(ctx, tx, boundaryID, osmID, deadline); err != nil {
			if !countryBoundaryRowError(ctx, err) {
				return countryBoundaryRowResult{}, err
			}
			slog.Warn("country boundary index: country row left to the exact test", "osm_id", osmID, "error", err)
			if _, err := tx.Exec(ctx, `
				UPDATE public.osm_country_boundary_sources
				SET exact_only = true, failed_at = now(), last_error = $2
				WHERE boundary_id = $1`, boundaryID, err.Error()); err != nil {
				return countryBoundaryRowResult{}, fmt.Errorf("mark country boundary exact: %w", err)
			}
			res.exactOnly, res.failed = true, true
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return countryBoundaryRowResult{}, fmt.Errorf("commit country boundary build: %w", err)
	}
	return res, nil
}

// copyCountryBoundaryRow copies the row version v into country_boundary_copy
// with the identity it has at the time of the copy. It reports false when
// the version is gone.
func copyCountryBoundaryRow(ctx context.Context, conn *pgxpool.Conn, v countryBoundaryRowVersion, deadline time.Time) (bool, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin country boundary copy: %w", err)
	}
	defer tx.Rollback(context.Background())
	if err := setCountryBoundaryBudget(ctx, tx, deadline); err != nil {
		return false, fmt.Errorf("set country boundary budget: %w", err)
	}
	if countryBoundaryTestHook != nil {
		if err := countryBoundaryTestHook(ctx, "copy", tx, v.osmID); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pg_temp.country_boundary_copy`); err != nil {
		return false, fmt.Errorf("clear country boundary copy: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pg_temp.country_boundary_edges_copy`); err != nil {
		return false, fmt.Errorf("clear country boundary edges: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO pg_temp.country_boundary_copy
		SELECT pg_relation_filenode('public.osm_boundaries'),
		       (SELECT system_identifier FROM pg_control_system()),
		       b.ctid, b.xmin::text::bigint, b.osm_id,
		       ST_XMin(Box2D(b.geom)), ST_YMin(Box2D(b.geom)),
		       ST_XMax(Box2D(b.geom)), ST_YMax(Box2D(b.geom)),
		       b.geom
		FROM public.osm_boundaries b
		WHERE b.ctid = $1::tid AND b.xmin::text::bigint = $2 AND b.admin_level = 2`, v.ctid, v.xmin)
	if err != nil {
		return false, fmt.Errorf("copy country boundary: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit country boundary copy: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// countryBoundaryStoreFailure handles a failure to store the index row of
// v: a row failure is recorded like a failed copy, anything else ends the
// refresh.
func countryBoundaryStoreFailure(ctx context.Context, conn *pgxpool.Conn, tx pgx.Tx, v countryBoundaryRowVersion, err error) (countryBoundaryRowResult, error) {
	if !countryBoundaryRowError(ctx, err) {
		return countryBoundaryRowResult{}, err
	}
	if rbErr := tx.Rollback(ctx); rbErr != nil {
		return countryBoundaryRowResult{}, fmt.Errorf("%w (rollback: %v)", err, rbErr)
	}
	return recordCountryBoundaryFailure(ctx, conn, v, err)
}

// recordCountryBoundaryFailure stores row version v as exact_only, without
// a box, after its copy or its validity test failed (for example on a
// damaged value or over budget), so the refresh goes on with the other rows
// and retries v later.
func recordCountryBoundaryFailure(ctx context.Context, conn *pgxpool.Conn, v countryBoundaryRowVersion, cause error) (countryBoundaryRowResult, error) {
	slog.Warn("country boundary index: country row left to the exact test", "osm_id", v.osmID, "error", cause)
	tag, err := conn.Exec(ctx, `
		INSERT INTO public.osm_country_boundary_sources
			(row_file, cluster_id, row_ctid, row_xmin, osm_id, exact_only, failed_at, last_error)
		VALUES (pg_relation_filenode('public.osm_boundaries'), (SELECT system_identifier FROM pg_control_system()),
		        $1::tid, $2, $3, true, now(), $4)
		ON CONFLICT (row_file, row_ctid, row_xmin) DO NOTHING`, v.ctid, v.xmin, v.osmID, cause.Error())
	if err != nil {
		return countryBoundaryRowResult{}, fmt.Errorf("record country boundary failure: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return countryBoundaryRowResult{}, nil
	}
	return countryBoundaryRowResult{added: true, exactOnly: true, failed: true}, nil
}

var (
	countryBoundaryEdgesSQL = `
		INSERT INTO pg_temp.country_boundary_edges_copy (geom)
		SELECT ST_MakeLine(p.g ORDER BY p.i)
		FROM (
			SELECT (d).path[1:array_length((d).path, 1) - 1] AS ring,
			       (d).path[array_length((d).path, 1)] AS i,
			       (d).geom AS g
			FROM pg_temp.country_boundary_copy c, ST_DumpPoints(c.g) d
		) p
		-- Run r holds the vertices r*K+1 .. (r+1)*K+1 of its ring, so
		-- consecutive runs share an end vertex and every segment of the ring
		-- lies in exactly one run. A ring of r*K+1 vertices leaves a last run
		-- of one vertex, which the HAVING drops.
		CROSS JOIN LATERAL (VALUES
			((p.i - 1) / ` + strconv.Itoa(countryBoundaryEdgeVertices) + `),
			(CASE WHEN p.i > 1 AND (p.i - 1) % ` + strconv.Itoa(countryBoundaryEdgeVertices) + ` = 0
			      THEN (p.i - 1) / ` + strconv.Itoa(countryBoundaryEdgeVertices) + ` - 1 END)
		) r(run)
		WHERE r.run IS NOT NULL
		GROUP BY p.ring, r.run
		HAVING count(*) >= 2`

	countryBoundaryCellsSQL = `
		WITH RECURSIVE cell(depth, x0, y0, x1, y1, kind) AS (
			SELECT 0, c.min_lon - $1, c.min_lat - $1, c.max_lon + $1, c.max_lat + $1, 'boundary'
			FROM pg_temp.country_boundary_copy c
			UNION ALL
			SELECT p.depth + 1, k.x0, k.y0, k.x1, k.y1,
			       CASE
			           WHEN EXISTS (
			               SELECT 1 FROM pg_temp.country_boundary_edges_copy e
			               WHERE e.geom && ST_MakeEnvelope(k.x0 - $2, k.y0 - $2, k.x1 + $2, k.y1 + $2, 4326)
			                 AND ST_DWithin(e.geom, ST_MakeEnvelope(k.x0, k.y0, k.x1, k.y1, 4326), $2))
			               THEN 'boundary'
			           WHEN ST_Intersects(w.g, ST_SetSRID(ST_MakePoint((k.x0 + k.x1) / 2, (k.y0 + k.y1) / 2), 4326))
			               THEN 'inside'
			           ELSE 'outside'
			       END
			FROM cell p
			CROSS JOIN (SELECT g FROM pg_temp.country_boundary_copy) w
			-- A side is halved when it exceeds the cell size and is not much
			-- shorter than the other side, so long, flat boxes (a country
			-- across the antimeridian spans all longitudes) become squarish
			-- cells instead of slivers. An unsplit side keeps its end as
			-- "midpoint"; the zero-width children this yields are dropped.
			CROSS JOIN LATERAL (SELECT
				CASE WHEN p.x1 - p.x0 > $3 AND 2 * (p.x1 - p.x0) >= p.y1 - p.y0 THEN (p.x0 + p.x1) / 2 ELSE p.x1 END AS mx,
				CASE WHEN p.y1 - p.y0 > $3 AND 2 * (p.y1 - p.y0) >= p.x1 - p.x0 THEN (p.y0 + p.y1) / 2 ELSE p.y1 END AS my) m
			CROSS JOIN LATERAL (VALUES
				(p.x0, p.y0, m.mx, m.my), (m.mx, p.y0, p.x1, m.my),
				(p.x0, m.my, m.mx, p.y1), (m.mx, m.my, p.x1, p.y1)
			) k(x0, y0, x1, y1)
			WHERE p.kind = 'boundary' AND p.depth < $4
			  AND (p.x1 - p.x0 > $3 OR p.y1 - p.y0 > $3)
			  AND k.x0 < k.x1 AND k.y0 < k.y1
		)
		INSERT INTO public.osm_country_boundary_cells (boundary_id, inside, geom)
		SELECT $5, kind = 'inside', ST_MakeEnvelope(x0, y0, x1, y1, 4326)
		FROM cell
		WHERE kind = 'inside'
		   OR (kind = 'boundary' AND NOT (depth < $4 AND (x1 - x0 > $3 OR y1 - y0 > $3)))`
)

// buildCountryBoundaryEntry writes the edges and cells of one country row
// from country_boundary_copy in a savepoint, each statement limited to the
// row's remaining budget.
func buildCountryBoundaryEntry(ctx context.Context, tx pgx.Tx, boundaryID int64, osmID *int64, deadline time.Time) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer sp.Rollback(context.Background())
	if countryBoundaryTestHook != nil {
		if err := setCountryBoundaryBudget(ctx, sp, deadline); err != nil {
			return err
		}
		if err := countryBoundaryTestHook(ctx, "build", sp, osmID); err != nil {
			return err
		}
	}
	// The edges are built into a temporary table with its own spatial index
	// and statistics, so the cell build probes only this row's edges with a
	// predictable plan, whatever the state of the shared edge table.
	steps := []struct {
		name string
		sql  string
		args []any
	}{
		{"edges", countryBoundaryEdgesSQL, nil},
		{"analyze edges", `ANALYZE pg_temp.country_boundary_edges_copy`, nil},
		{"cells", countryBoundaryCellsSQL, []any{countryBoundaryRootMargin, CountryBoundaryMargin,
			countryBoundaryCellSize, countryBoundaryMaxDepth, boundaryID}},
		{"store edges", `
			INSERT INTO public.osm_country_boundary_edges (boundary_id, geom)
			SELECT $1, geom FROM pg_temp.country_boundary_edges_copy`, []any{boundaryID}},
	}
	for _, step := range steps {
		if err := setCountryBoundaryBudget(ctx, sp, deadline); err != nil {
			return err
		}
		if _, err := sp.Exec(ctx, step.sql, step.args...); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return sp.Commit(ctx)
}

// lockCountryBoundaryIndex takes the session-level build lock on conn.
//
// When the context ends while pg_advisory_lock waits, pgx cancels the query
// and closes the connection, which ends the session and with it any lock the
// server granted in the meantime; the call then reports an error and the
// caller does not unlock.
func lockCountryBoundaryIndex(ctx context.Context, conn *pgxpool.Conn, wait bool) (bool, error) {
	if wait {
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, CountryBoundaryIndexLockKey); err != nil {
			return false, fmt.Errorf("lock country boundary index: %w", err)
		}
		return true, nil
	}
	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, CountryBoundaryIndexLockKey).Scan(&acquired); err != nil {
		return false, fmt.Errorf("lock country boundary index: %w", err)
	}
	return acquired, nil
}

// unlockCountryBoundaryIndex releases the build lock. It uses a fresh
// context, so it also runs after the caller's context ended. If the unlock
// fails, the connection is closed instead: the session ends and the server
// drops the lock, so a pooled connection never keeps it.
func unlockCountryBoundaryIndex(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, CountryBoundaryIndexLockKey); err != nil {
		slog.Warn("country boundary index: advisory unlock failed; closing the connection", "error", err)
		_ = conn.Conn().Close(ctx)
	}
}

// regionImportRunning reports whether a region import holds its
// import lock right now. Imports outside the API (the import scripts) hold
// no such lock; a country boundary refresh during them indexes the rows
// loaded so far, which costs only those rows, and later refreshes index the
// rest. The required-index maintenance uses it to leave the tables to a
// running import.
func regionImportRunning(ctx context.Context, conn *pgxpool.Conn) (bool, error) {
	rows, err := conn.Query(ctx, `SELECT region_id FROM public.osm_import_regions WHERE status = 'importing'`)
	if err != nil {
		return false, fmt.Errorf("list importing regions: %w", err)
	}
	regions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("list importing regions: %w", err)
	}
	if len(regions) == 0 {
		return false, nil
	}
	keys := make([]int64, len(regions))
	for i, region := range regions {
		keys[i] = regionImportLockKey(region)
	}
	var held bool
	if err := conn.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_locks
			WHERE locktype = 'advisory' AND granted AND objsubid = 1
			  AND ((classid::bigint << 32) | objid::bigint) = ANY($1)
		)`, keys).Scan(&held); err != nil {
		return false, fmt.Errorf("check region import locks: %w", err)
	}
	return held, nil
}

// countryBoundaryRefreshTimeout bounds the refresh after an import step.
// An interrupted refresh keeps the rows it finished; the next one continues.
const countryBoundaryRefreshTimeout = 30 * time.Minute

// refreshCountryBoundaryIndex indexes the country rows of region after its
// import step wrote osm_boundaries. The import waits only for its own rows;
// rows of other regions that a table repair rewrote are indexed in the
// background when lookups meet them. A failure only costs lookup speed:
// lookups test unindexed rows against the whole boundary.
func (p *Pipeline) refreshCountryBoundaryIndex(ctx context.Context, region string) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, countryBoundaryRefreshTimeout)
	defer cancel()
	if _, err := RefreshCountryBoundaryIndexForRegion(ctx, p.Pool, region); err != nil && !errors.Is(err, context.Canceled) {
		slog.Warn("osm import: country boundary index refresh failed", "region", region, "error", err)
	}
}
