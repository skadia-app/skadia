package geodata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// SuggestionMinOtherUsers is the least number of distinct other users whose
// activities list a country and the least number reported: below it the
// count is reported as 0, so a single user's activities never show.
const SuggestionMinOtherUsers = 3

// Suggestion is a catalogue country (or territory) with activity start
// points outside every area that has OSM data.
//
// Privacy: the type carries only aggregates. Counts of other users below
// SuggestionMinOtherUsers never leave the database, and the only
// coordinates are OwnBBox, the extent of the admin's own start points.
// There is deliberately no field that could hold another user's position.
type Suggestion struct {
	RegionID string
	// OwnActivities is the number of the admin's own activities that start
	// there.
	OwnActivities int
	// OtherUsers is the number of distinct other users with activities that
	// start there; 0 when fewer than SuggestionMinOtherUsers.
	OtherUsers int
	// OwnBBox is the extent of the admin's own start points there; nil
	// without own activities.
	OwnBBox *BBox
	// AreaID names an existing area of the region without OSM data that is
	// not being deleted (it can be changed instead of added); nil when there
	// is none.
	AreaID *string
}

// suggestionCatalogue is what suggestions read from the catalogue: the
// regions start points are grouped by, and the polygon of a catalogue
// area. Tests substitute synthetic polygons.
type suggestionCatalogue struct {
	// regions are the ids of the countries and territories that have a
	// polygon, in catalogue order.
	regions []string
	polygon func(id string) (json.RawMessage, bool)
}

// catalogueSuggestions is the real catalogue: countries and territories
// (territories overlap no country entry), each with its polygon.
func catalogueSuggestions() suggestionCatalogue {
	c := suggestionCatalogue{polygon: osm.RegionPolygon}
	for _, r := range osm.Regions {
		if r.Class != osm.ClassCountry && r.Class != osm.ClassTerritory {
			continue
		}
		if _, ok := osm.RegionPolygon(r.ID); ok {
			c.regions = append(c.regions, r.ID)
		}
	}
	return c
}

// Suggestions returns the catalogue countries and territories in which
// activities start outside every area that has OSM data, given the current
// areas. An area covers its catalogue polygon, else its stored bbox; an
// area that is being deleted covers nothing, and a region whose own
// catalogue area is being deleted is not listed (a change would answer
// area_deleting, an add area_exists; it is listed again once the deletion
// has finished). Only activities with a start position count that are not
// virtual and not indoor, and whose owner is not deleted. A multisport
// activity counts once, at the start of its first part that meets this and
// is not left out; its own row has no start position. The owner's privacy
// settings hold for every user, adminID included: an activity left out of
// the heatmap or the places, or one that starts in an active privacy zone
// of its owner, does not count, and the admin's box spans only the points
// that count. A point in two polygons (the polygons are buffers and overlap
// at borders) belongs to the one it lies deepest in, then to the lowest id;
// a point in none is not counted.
//
// A region is listed when adminID has activities there or at least
// SuggestionMinOtherUsers other users have. The threshold and every
// aggregate are computed in the database; see Suggestion. The result is
// ordered by own activities, then other users (both descending), then id.
//
// The work runs in a transaction of db that is rolled back: its
// intermediate tables are temporary and never leave the session.
func Suggestions(ctx context.Context, db DB, adminID string, areas []Area) ([]Suggestion, error) {
	return suggestionsFrom(ctx, db, adminID, areas, catalogueSuggestions())
}

// Grid of the point-in-polygon tests. Region and cover polygons are cut
// into pieces of at most suggestionPieceVertices vertices, and the start
// points are filed under suggestionCellDeg cells. A cell that the pieces of
// one region fill and that no other region and no cover touches assigns
// its points without a geometry test; a cell a cover piece fills drops
// them. Only the points of the remaining cells (borders, coasts, area
// edges) are tested, each against the pieces that touch their cell. Every
// join is on the cell, so the work grows with the number of points, not
// with points × polygon vertices.
const (
	suggestionCellDeg       = 0.5
	suggestionPieceVertices = 64
	// suggestionTimeout bounds each statement of the computation.
	suggestionTimeout = "30s"
)

// suggestionPtsSQL: the start points that count ($1 cell size). The
// owner's privacy settings apply to every user, the asking admin
// included: an activity left out of the heatmap or the places does
// not count, nor does a start inside one of the owner's active privacy
// zones (its polygon, else the circle of radius_m around its centre,
// as the track masking draws it). The zone shapes are built once, so
// that each point costs a box test against its owner's zones. Of a
// multisport activity, the first part is chosen that has a start, is
// neither virtual nor indoor and is not left out. Only then are the zones
// checked: if the chosen start lies in one, the activity does not count,
// although a later part starts elsewhere. A part passed over before that
// can lie in a zone as well.
const suggestionPtsSQL = `
CREATE TEMP TABLE suggestion_pts ON COMMIT DROP AS
WITH zone AS MATERIALIZED (
	SELECT z.user_id,
	       CASE WHEN z.zone_type = 'polygon' AND z.polygon IS NOT NULL THEN z.polygon
	            ELSE ST_Buffer(z.center::geography, z.radius_m)::geometry END AS g
	  FROM user_privacy_zones z
	 WHERE z.is_active = true
)
SELECT s.aid, s.user_id, s.g, floor(ST_X(s.g) / $1::float8)::int AS cx, floor(ST_Y(s.g) / $1::float8)::int AS cy
  FROM (SELECT DISTINCT ON (counted.outing_id) counted.outing_id AS aid, a.user_id, a.start_location AS g
          FROM activities a
          JOIN users u ON u.id = a.user_id AND u.deleted_at IS NULL
          JOIN skadia_counted_activities counted
            ON counted.activity_id = a.id AND counted.user_id IS NOT DISTINCT FROM a.user_id
         WHERE a.start_location IS NOT NULL
           AND NOT a.is_virtual
           AND a.is_indoor IS NOT TRUE
           AND counted.is_unit AND counted.in_places AND counted.in_heatmap
         ORDER BY counted.outing_id, a.started_at, a.id) s
 WHERE NOT EXISTS (SELECT 1 FROM zone z
                    WHERE z.user_id = s.user_id AND z.g && s.g AND ST_Intersects(z.g, s.g))`

// The steps fill temporary tables (dropped with the transaction) and
// ANALYZE them, so that the planner sees real row counts: the counts of
// polygon pieces and cells come from set-returning functions it cannot
// estimate, and wrong estimates there turn the joins into nested loops
// over all points.
const (
	// suggestionRegionSQL: the region polygons and their edges ($1 ids,
	// $2 GeoJSON polygons).
	suggestionRegionSQL = `
CREATE TEMP TABLE suggestion_region ON COMMIT DROP AS
SELECT t.id, r.g, ST_Boundary(r.g) AS edge
  FROM unnest($1::text[], $2::text[]) AS t(id, gj)
 CROSS JOIN LATERAL (SELECT ST_CollectionExtract(ST_MakeValid(ST_GeomFromGeoJSON(t.gj)), 3) AS g) r`

	// suggestionPieceSQL: the pieces of the regions and of the covering
	// areas, id NULL for a cover ($1 vertices, $2 cover polygons, $3–$6
	// cover boxes).
	suggestionPieceSQL = `
CREATE TEMP TABLE suggestion_piece ON COMMIT DROP AS
SELECT (row_number() OVER ())::int AS pn, s.id, s.g
  FROM (SELECT u.id, ST_Subdivide(u.g, $1) AS g
          FROM (SELECT r.id, r.g FROM suggestion_region r
                UNION ALL
                SELECT NULL, ST_CollectionExtract(ST_MakeValid(ST_GeomFromGeoJSON(x)), 3) FROM unnest($2::text[]) AS x
                UNION ALL
                SELECT NULL, ST_MakeEnvelope(b.w, b.s, b.e, b.n, 4326)
                  FROM unnest($3::float8[], $4::float8[], $5::float8[], $6::float8[]) AS b(w, s, e, n)) u) s`

	// suggestionSpanSQL: the cells each piece's bbox touches, within the
	// cell range of the points ($1 cell size).
	suggestionSpanSQL = `
CREATE TEMP TABLE suggestion_span ON COMMIT DROP AS
WITH ext AS (SELECT min(cx) AS x0, max(cx) AS x1, min(cy) AS y0, max(cy) AS y1 FROM suggestion_pts)
SELECT p.pn, x AS cx, y AS cy
  FROM suggestion_piece p, ext,
       generate_series(greatest(floor(ST_XMin(p.g) / $1::float8)::int, ext.x0), least(floor(ST_XMax(p.g) / $1::float8)::int, ext.x1)) AS x,
       generate_series(greatest(floor(ST_YMin(p.g) / $1::float8)::int, ext.y0), least(floor(ST_YMax(p.g) / $1::float8)::int, ext.y1)) AS y`

	// suggestionTouchSQL: the pieces in the cells that hold a point, with
	// the share of the cell each fills ($1 cell size).
	suggestionTouchSQL = `
CREATE TEMP TABLE suggestion_touch ON COMMIT DROP AS
SELECT t.cx, t.cy, t.pn, t.id, t.share
  FROM (SELECT s.cx, s.cy, p.pn, p.id,
               ST_Area(ST_ClipByBox2D(p.g, ST_MakeEnvelope(s.cx * $1::float8, s.cy * $1::float8, (s.cx + 1) * $1::float8, (s.cy + 1) * $1::float8, 4326)))
                 / ($1::float8 * $1::float8) AS share
          FROM suggestion_span s
          JOIN (SELECT DISTINCT cx, cy FROM suggestion_pts) c ON c.cx = s.cx AND c.cy = s.cy
          JOIN suggestion_piece p ON p.pn = s.pn) t
 WHERE t.share > 0`

	// suggestionCellSQL classifies the cells: covered (one cover piece
	// fills it), touched by a cover, the number of regions touching it and
	// whether the region's pieces fill it (the pieces of a region do not
	// overlap, so their shares add up; cover pieces of different areas
	// may overlap and count only one by one). A cell counts as filled when
	// the shares leave less than 1e-9 of it, a few square metres.
	suggestionCellSQL = `
CREATE TEMP TABLE suggestion_cell ON COMMIT DROP AS
SELECT cx, cy,
       bool_or(id IS NULL AND share >= 1 - 1e-9) AS covered,
       bool_or(id IS NULL) AS cover_touch,
       count(DISTINCT id) AS regions,
       min(id) AS id,
       coalesce(sum(share) FILTER (WHERE id IS NOT NULL), 0) >= 1 - 1e-9 AS filled
  FROM suggestion_touch
 GROUP BY cx, cy`

	// suggestionSQL returns one row per listed region ($1 admin id, $2
	// SuggestionMinOtherUsers). Only the admin's own points reach the
	// bounding box; other users enter as a distinct count that is cut to 0
	// below the threshold inside the statement. The distance to the polygon
	// edge (the deepest-polygon rule) is computed only for a point that
	// lies in more than one region.
	suggestionSQL = `
WITH sorted AS MATERIALIZED (
	SELECT p.aid, p.user_id, p.g, p.cx, p.cy, c.id,
	       (NOT c.cover_touch AND c.regions = 1 AND c.filled) AS pure
	  FROM suggestion_pts p
	  JOIN suggestion_cell c ON c.cx = p.cx AND c.cy = p.cy
	 WHERE NOT c.covered AND c.regions > 0
), tested AS (
	-- one row per mixed point and region it lies in; NULL for a cover.
	SELECT m.aid, m.user_id, ST_X(m.g) AS x, ST_Y(m.g) AS y, t.id
	  FROM sorted m
	  JOIN suggestion_touch t ON t.cx = m.cx AND t.cy = m.cy
	  JOIN suggestion_piece p ON p.pn = t.pn
	 WHERE NOT m.pure AND ST_Intersects(p.g, m.g)
), mixed AS (
	SELECT user_id, ST_SetSRID(ST_MakePoint(x, y), 4326) AS g, array_agg(DISTINCT id) AS ids
	  FROM tested
	 GROUP BY aid, user_id, x, y
	HAVING count(*) FILTER (WHERE id IS NULL) = 0
), hit AS (
	SELECT user_id, g, id FROM sorted WHERE pure
	UNION ALL
	SELECT user_id, g,
	       CASE WHEN cardinality(ids) = 1 THEN ids[1]
	            ELSE (SELECT r.id FROM suggestion_region r WHERE r.id = ANY (k.ids)
	                   ORDER BY ST_Distance(r.edge, k.g) DESC, r.id LIMIT 1) END
	  FROM mixed k
), per_user AS (
	SELECT id, user_id, count(*) AS n,
	       min(ST_X(g)) FILTER (WHERE user_id = $1::uuid) AS w,
	       min(ST_Y(g)) FILTER (WHERE user_id = $1::uuid) AS s,
	       max(ST_X(g)) FILTER (WHERE user_id = $1::uuid) AS e,
	       max(ST_Y(g)) FILTER (WHERE user_id = $1::uuid) AS n_
	  FROM hit
	 GROUP BY id, user_id
), agg AS (
	SELECT id,
	       coalesce(sum(n) FILTER (WHERE user_id = $1::uuid), 0) AS own,
	       count(*) FILTER (WHERE user_id <> $1::uuid) AS others,
	       min(w) AS w, min(s) AS s, max(e) AS e, max(n_) AS n
	  FROM per_user
	 GROUP BY id
)
SELECT id, own, CASE WHEN others >= $2 THEN others ELSE 0 END, w, s, e, n
  FROM agg
 WHERE own > 0 OR others >= $2
 ORDER BY own DESC, CASE WHEN others >= $2 THEN others ELSE 0 END DESC, id`
)

func suggestionsFrom(ctx context.Context, db DB, adminID string, areas []Area, cat suggestionCatalogue) ([]Suggestion, error) {
	var (
		coverPolys       []string
		ws, ss, es, ns   []float64
		changeable       = map[string]string{}
		deleting         = map[string]bool{} // catalogue areas being deleted, by region id
		regionIDs, polys []string
	)
	for _, a := range areas {
		if a.HasOp(OpDelete) {
			if a.Kind == AreaKindCatalog {
				deleting[a.ID] = true
			}
			continue
		}
		if !a.HasFeature(FeatureOSMData) {
			if a.Kind == AreaKindCatalog {
				changeable[a.ID] = a.ID
			}
			continue
		}
		if a.Kind == AreaKindCatalog {
			if p, ok := cat.polygon(a.ID); ok {
				coverPolys = append(coverPolys, string(p))
				continue
			}
		}
		ws, ss, es, ns = append(ws, a.BBox.MinLon), append(ss, a.BBox.MinLat), append(es, a.BBox.MaxLon), append(ns, a.BBox.MaxLat)
	}
	for _, id := range cat.regions {
		if p, ok := cat.polygon(id); ok {
			regionIDs, polys = append(regionIDs, id), append(polys, string(p))
		}
	}
	if len(regionIDs) == 0 {
		return []Suggestion{}, nil
	}

	// The start points of every account are compared; the asking admin gets
	// the aggregates only.
	ctx = dbaccount.System(ctx, dbaccount.Compare)
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("suggestions: %w", err)
	}
	// Read-only work: rolling back drops the temporary tables.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, st := range suggestionSteps(regionIDs, polys, coverPolys, ws, ss, es, ns) {
		if _, err := tx.Exec(ctx, st.sql, st.args...); err != nil {
			return nil, suggestionError(err)
		}
	}
	rows, err := tx.Query(ctx, suggestionSQL, adminID, SuggestionMinOtherUsers)
	if err != nil {
		return nil, suggestionError(err)
	}
	defer rows.Close()
	out := []Suggestion{}
	for rows.Next() {
		var (
			s           Suggestion
			w, so, e, n *float64
		)
		if err := rows.Scan(&s.RegionID, &s.OwnActivities, &s.OtherUsers, &w, &so, &e, &n); err != nil {
			return nil, fmt.Errorf("suggestions: %w", err)
		}
		if deleting[s.RegionID] {
			continue
		}
		if w != nil && so != nil && e != nil && n != nil {
			s.OwnBBox = &BBox{MinLon: *w, MinLat: *so, MaxLon: *e, MaxLat: *n}
		}
		if id, ok := changeable[s.RegionID]; ok {
			s.AreaID = &id
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, suggestionError(err)
	}
	return out, nil
}

// ErrSuggestionsTimeout: a statement of the computation exceeded
// suggestionTimeout, or the computation, its wait for a slot included,
// exceeded SuggestionDeadline.
var ErrSuggestionsTimeout = errors.New("suggestions: the computation took too long")

// suggestionError wraps err; a statement timeout or the end of the overall
// deadline becomes ErrSuggestionsTimeout.
func suggestionError(err error) error {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "57014" {
		return fmt.Errorf("%w: %v", ErrSuggestionsTimeout, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", ErrSuggestionsTimeout, err)
	}
	return fmt.Errorf("suggestions: %w", err)
}

// SuggestionDeadline bounds one computation of the suggestions, its wait
// for a slot included.
const SuggestionDeadline = 2 * time.Minute

// SuggestionSlots is how many computations of the suggestions run at once
// in a process; more wait for a slot. Each holds a pool connection and
// scans every activity.
const SuggestionSlots = 2

// suggestionSlots is the process-wide semaphore of the computations.
var suggestionSlots = make(chan struct{}, SuggestionSlots)

// SuggestionCacheTTL is how long a computed result is served: activities
// added in the meantime appear after at most this time. A change of the
// areas that matters to the result is part of the cache key and takes
// effect at once.
const SuggestionCacheTTL = 10 * time.Minute

// SuggestionCache serves Suggestions per admin and per state of the
// areas, so that reopening the data tab does not scan every activity
// again. It is per process: in a deployment with several API processes
// each computes at most once per key and TTL. Concurrent requests for one
// key share one computation.
type SuggestionCache struct {
	ttl time.Duration
	// now, compute, slots and deadline are replaced in tests. slots is
	// shared by every cache of the process (suggestionSlots).
	now      func() time.Time
	compute  func(ctx context.Context, db DB, adminID string, areas []Area) ([]Suggestion, error)
	slots    chan struct{}
	deadline time.Duration

	mu      sync.Mutex
	entries map[string]*suggestionEntry
}

type suggestionEntry struct {
	done   chan struct{} // closed when the computation ended
	at     time.Time
	result []Suggestion
	err    error
}

// NewSuggestionCache returns a cache that serves a result for ttl.
func NewSuggestionCache(ttl time.Duration) *SuggestionCache {
	return &SuggestionCache{ttl: ttl, now: time.Now, compute: Suggestions, slots: suggestionSlots,
		deadline: SuggestionDeadline, entries: map[string]*suggestionEntry{}}
}

// Suggestions returns the cached result for adminID and areas, computing
// it when there is none younger than the TTL. A failed computation is not
// kept. The computation is not cancelled with ctx (it is bounded by
// SuggestionDeadline and waits for one of SuggestionSlots), so that its
// result serves the next request; a caller whose ctx ends stops waiting.
// The result must not be modified.
func (c *SuggestionCache) Suggestions(ctx context.Context, db DB, adminID string, areas []Area) ([]Suggestion, error) {
	key := adminID + "|" + suggestionAreaKey(areas)
	now := c.now()
	c.mu.Lock()
	for k, e := range c.entries {
		if e.isDone() && now.Sub(e.at) >= c.ttl {
			delete(c.entries, k)
		}
	}
	e, ok := c.entries[key]
	if !ok {
		e = &suggestionEntry{done: make(chan struct{})}
		c.entries[key] = e
		dbaccount.Go(ctx, func(ctx context.Context) { c.fill(ctx, db, adminID, areas, key, e) })
	}
	c.mu.Unlock()
	select {
	case <-e.done:
		return e.result, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *SuggestionCache) fill(ctx context.Context, db DB, adminID string, areas []Area, key string, e *suggestionEntry) {
	result, err := c.run(ctx, db, adminID, areas)
	c.mu.Lock()
	e.result, e.err, e.at = result, err, c.now()
	if err != nil && c.entries[key] == e {
		delete(c.entries, key)
	}
	c.mu.Unlock()
	close(e.done)
}

// run computes within the deadline, once a slot is free.
func (c *SuggestionCache) run(ctx context.Context, db DB, adminID string, areas []Area) ([]Suggestion, error) {
	ctx, cancel := context.WithTimeout(ctx, c.deadline)
	defer cancel()
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return nil, suggestionError(ctx.Err())
	}
	result, err := c.compute(ctx, db, adminID, areas)
	if err != nil && !errors.Is(err, ErrSuggestionsTimeout) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, suggestionError(ctx.Err())
	}
	return result, err
}

func (e *suggestionEntry) isDone() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

// suggestionAreaKey is a digest of what Suggestions reads from the areas:
// id, kind, whether the area covers (OSM data and no deletion), whether it
// lacks OSM data (it is offered for a change) and its bbox.
func suggestionAreaKey(areas []Area) string {
	lines := make([]string, 0, len(areas))
	for _, a := range areas {
		lines = append(lines, strings.Join([]string{
			a.ID, a.Kind,
			strconv.FormatBool(a.HasFeature(FeatureOSMData)), strconv.FormatBool(a.HasOp(OpDelete)),
			strconv.FormatFloat(a.BBox.MinLon, 'g', -1, 64), strconv.FormatFloat(a.BBox.MinLat, 'g', -1, 64),
			strconv.FormatFloat(a.BBox.MaxLon, 'g', -1, 64), strconv.FormatFloat(a.BBox.MaxLat, 'g', -1, 64),
		}, ","))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// suggestionStep is one statement that prepares the final query.
type suggestionStep struct {
	sql  string
	args []any
}

// suggestionSteps returns the statements that fill the temporary tables
// of the final query.
func suggestionSteps(regionIDs, polys, coverPolys []string, ws, ss, es, ns []float64) []suggestionStep {
	return []suggestionStep{
		{`SET LOCAL statement_timeout = '` + suggestionTimeout + `'`, nil},
		{suggestionPtsSQL, []any{suggestionCellDeg}},
		{`ANALYZE suggestion_pts`, nil},
		{suggestionRegionSQL, []any{regionIDs, polys}},
		{suggestionPieceSQL, []any{suggestionPieceVertices, nonNil(coverPolys), nonNil(ws), nonNil(ss), nonNil(es), nonNil(ns)}},
		{`ANALYZE suggestion_piece`, nil},
		{suggestionSpanSQL, []any{suggestionCellDeg}},
		{`ANALYZE suggestion_span`, nil},
		{suggestionTouchSQL, []any{suggestionCellDeg}},
		{`ANALYZE suggestion_touch`, nil},
		{suggestionCellSQL, nil},
		{`ANALYZE suggestion_cell`, nil},
	}
}

// nonNil returns s, or an empty slice for nil, so that the array parameter
// is '{}' rather than NULL.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
