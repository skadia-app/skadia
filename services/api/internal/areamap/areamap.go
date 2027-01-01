// Package areamap returns a small map of an area, drawn from the map data of the
// installation: forest, built-up land, water, large roads and the names of
// places and summits. The shapes lie in the pixels of a picture in the
// projection of the maps (Web Mercator), so that a page can draw them in its own
// colours and lay a track or a relief with the same area over them.
package areamap

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/gate"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/relief"
)

const (
	// unitsPerPixel is the resolution of the shapes: they stay smooth on a screen
	// with two pixels per point.
	unitsPerPixel = 2
	// margin in units hides the cut edges of shapes outside the picture.
	margin = 16
	// maxShapeBytes bounds the answer.
	maxShapeBytes = 1 << 20
	maxPlaces     = 60
	maxSummits    = 12

	maxAtOnce         = 2
	maxWaiting        = 8
	maxWaitingPerUser = 2
	waitTimeout       = 8 * time.Second
	// queryBudget is for all queries of a map together.
	queryBudget = 5 * time.Second
	// lockTimeout is short, because an import replaces the tables.
	lockTimeout = 500 * time.Millisecond
)

var (
	// ErrInvalidView is returned for a view beyond the limits of a relief.
	ErrInvalidView = errors.New("areamap: invalid view")
	// ErrNoMap is returned if there are no shapes in the area, or too many.
	ErrNoMap = errors.New("areamap: no map of this view")
	// ErrBusy is returned if too many maps are being read, or if the map data
	// did not answer in time.
	ErrBusy = errors.New("areamap: busy")
)

// Map is a map of an area. The shapes are SVG paths and empty if there are none.
type Map struct {
	// Width and Height are the size of the coordinate system.
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	Forest   string   `json:"forest"`
	BuiltUp  string   `json:"built_up"`
	Water    string   `json:"water"`
	River    string   `json:"river"`
	MainRoad string   `json:"main_road"`
	Road     string   `json:"road"`
	Places   []Place  `json:"places"`
	Summits  []Summit `json:"summits"`
}

// Place is a city, town or village.
type Place struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	X    int    `json:"x"`
	Y    int    `json:"y"`
}

// Summit is a named summit.
type Summit struct {
	Name       string  `json:"name"`
	ElevationM float64 `json:"elevation_m"`
	X          int     `json:"x"`
	Y          int     `json:"y"`
}

// Beginner is the part of a connection pool that is needed here. The role of
// the connection must be allowed to read the map data, which that of an account
// request is not.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Reader reads maps. It is safe for concurrent use.
type Reader struct {
	db     Beginner
	places *gate.Shared
}

// NewReader returns a Reader.
func NewReader(db Beginner) *Reader {
	return &Reader{db: db, places: gate.NewShared(gate.SharedLimits{
		AtOnce: maxAtOnce, Waiting: maxWaiting, WaitingPerUser: maxWaitingPerUser, Timeout: waitTimeout,
	})}
}

// detail is what a map of an area up to a size shows. Larger areas show less,
// which bounds the time and the size and keeps the picture readable.
type detail struct {
	maxDegrees float64 // of the longer side of the area
	minSide    int     // the longer side of the smallest land or water, in pixels
	minRiver   int     // the longer side of the smallest piece of river, in pixels
	roads      []string
	placeKinds []string
}

var details = []detail{
	{0.6, 6, 0, []string{"primary", "secondary"}, []string{"city", "town", "village"}},
	{1, 10, 0, []string{"primary"}, []string{"city", "town"}},
	{relief.MaxSpanDegrees, 16, 6, nil, []string{"city", "town"}},
}

func detailOf(v relief.View) detail {
	side := max(v.Bounds.East-v.Bounds.West, v.Bounds.North-v.Bounds.South)
	for _, d := range details {
		if side <= d.maxDegrees {
			return d
		}
	}
	return details[len(details)-1]
}

// Read returns the map of a view, whose theme does not matter. A user gets one
// map at a time. The error is one of this package, or that of ctx, and never
// names the area.
func (r *Reader) Read(ctx context.Context, userID string, v relief.View) (*Map, error) {
	if !v.Valid() {
		return nil, ErrInvalidView
	}
	leave, err := r.places.Enter(ctx, userID)
	if errors.Is(err, gate.ErrBusy) {
		return nil, errors.Join(ErrBusy, err)
	}
	if err != nil {
		return nil, err
	}
	defer leave()

	reading := &reading{db: r.db, view: v, until: time.Now().Add(queryBudget)}
	m, err := reading.read(ctx, detailOf(v))
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return m, err
}

// reading is the work on one map.
type reading struct {
	db    Beginner
	view  relief.View
	until time.Time
}

func (r *reading) read(ctx context.Context, d detail) (*Map, error) {
	m := &Map{
		Width: r.view.Width * unitsPerPixel, Height: r.view.Height * unitsPerPixel,
		Places: []Place{}, Summits: []Summit{},
	}
	size := 0
	for _, s := range []struct {
		to          *string
		table, cond string
		kinds       []string
		minSide     int
	}{
		{&m.Forest, "osm_forests", "", nil, d.minSide},
		{&m.BuiltUp, "osm_landuse", "landuse", []string{"residential", "commercial", "retail", "industrial"}, d.minSide},
		{&m.Water, "osm_waters", "", nil, d.minSide},
		{&m.River, "osm_waterways", "waterway", []string{"river", "canal"}, d.minRiver},
		{&m.MainRoad, "osm_ways", "highway", []string{"motorway", "trunk"}, 0},
		{&m.Road, "osm_ways", "highway", d.roads, 0},
	} {
		if s.cond != "" && len(s.kinds) == 0 {
			continue
		}
		if err := r.shapes(ctx, s.to, s.table, s.cond, s.kinds, s.minSide); err != nil {
			return nil, err
		}
		if size += len(*s.to); size > maxShapeBytes {
			return nil, ErrNoMap
		}
	}
	if size == 0 {
		return nil, ErrNoMap
	}
	if err := r.names(ctx, m, d.placeKinds); err != nil {
		return nil, err
	}
	return m, nil
}

// shapes reads the objects of a table as one path. An object that two imported
// regions share is stored twice and read once. The id alone is not enough: a way
// and a relation can have the same one.
func (r *reading) shapes(ctx context.Context, to *string, table, column string, kinds []string, minSide int) error {
	b := r.view.Bounds
	degrees := (b.East - b.West) / float64(r.view.Width) // of a pixel
	args := []any{b.West, b.South, b.East, b.North, degrees, float64(minSide) * degrees,
		r.view.Width * unitsPerPixel, -float64(r.view.Height) / float64(r.view.Width),
		math.Cos((b.South + b.North) / 2 * math.Pi / 180)}
	cond := ""
	if column != "" {
		args = append(args, kinds)
		cond = ` AND ` + column + ` = ANY($10::text[])`
	}
	// The function for tiles cuts the shapes and takes them to a square grid. Its
	// rows are then as far apart as its columns. Steps that are whole numbers keep
	// the relative path free of rounding errors. All outlines turn the same way and
	// their holes the other, so that areas which overlap can be filled as one.
	sql := `
		WITH area AS MATERIALIZED (
			SELECT ST_MakeEnvelope($1::float8, $2::float8, $3::float8, $4::float8, 4326) AS box,
			       Box2D(ST_Transform(ST_MakeEnvelope($1::float8, $2::float8, $3::float8, $4::float8, 4326), 3857)) AS picture
		), objects AS (
			SELECT DISTINCT ON (osm_id, geom) geom
			FROM ` + table + `, area
			WHERE geom && area.box` + cond + `
			  AND greatest(ST_XMax(geom) - ST_XMin(geom), (ST_YMax(geom) - ST_YMin(geom)) / $9::float8) >= $6::float8
		), paths AS (
			SELECT ST_AsSVG(ST_SnapToGrid(ST_Scale(ST_ForcePolygonCW(ST_AsMVTGeom(
			       ST_Transform(ST_Simplify(geom, $5::float8), 3857), area.picture, $7::int, ` + fmt.Sprint(margin) + `, true)),
			       1, $8::float8), 1), 1, 0) AS path
			FROM objects, area
		)
		SELECT coalesce(string_agg(path, ' '), '') FROM paths WHERE path <> ''`
	return r.query(ctx, sql, args, func(row pgx.Row) error { return row.Scan(to) })
}

// names reads the most important places and the highest summits.
func (r *reading) names(ctx context.Context, m *Map, placeKinds []string) error {
	b := r.view.Bounds
	const inArea = ` AND geom && ST_MakeEnvelope($1::float8, $2::float8, $3::float8, $4::float8, 4326)`
	err := r.rows(ctx, geosearch.RankedPlacesSQL(` AND category = 'settlement' AND subtype = ANY($5::text[])`+inArea)+` LIMIT $6`,
		[]any{b.West, b.South, b.East, b.North, placeKinds, maxPlaces},
		func(rows pgx.Rows) error {
			var p Place
			var lat, lng float64
			if err := rows.Scan(&p.Name, &p.Kind, &lat, &lng); err != nil {
				return err
			}
			if x, y, ok := r.at(lat, lng); ok {
				p.X, p.Y = x, y
				m.Places = append(m.Places, p)
			}
			return nil
		})
	if err != nil {
		return err
	}
	return r.rows(ctx, `
		SELECT name, ele, ST_Y(point), ST_X(point)
		FROM (SELECT DISTINCT ON (osm_type, osm_id) name, ele, osm_id, ST_Centroid(geom) AS point
		      FROM osm_pois
		      WHERE category = 'summit' AND name <> '' AND ele IS NOT NULL`+inArea+`) summits
		ORDER BY ele DESC, osm_id LIMIT $5`,
		[]any{b.West, b.South, b.East, b.North, maxSummits},
		func(rows pgx.Rows) error {
			var s Summit
			var lat, lng float64
			if err := rows.Scan(&s.Name, &s.ElevationM, &lat, &lng); err != nil {
				return err
			}
			if x, y, ok := r.at(lat, lng); ok {
				s.X, s.Y = x, y
				m.Summits = append(m.Summits, s)
			}
			return nil
		})
}

// at returns where a position is in the coordinate system of the map.
func (r *reading) at(lat, lng float64) (x, y int, ok bool) {
	b := r.view.Bounds
	top, bottom := relief.Mercator(b.North), relief.Mercator(b.South)
	width, height := r.view.Width*unitsPerPixel, r.view.Height*unitsPerPixel
	x = int(math.Round((lng - b.West) / (b.East - b.West) * float64(width)))
	y = int(math.Round((top - relief.Mercator(lat)) / (top - bottom) * float64(height)))
	return x, y, x >= 0 && x <= width && y >= 0 && y <= height
}

func (r *reading) query(ctx context.Context, sql string, args []any, scan func(pgx.Row) error) error {
	return r.transaction(ctx, func(tx pgx.Tx) error { return scan(tx.QueryRow(ctx, sql, args...)) })
}

func (r *reading) rows(ctx context.Context, sql string, args []any, scan func(pgx.Rows) error) error {
	return r.transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

// transaction runs one query in a read-only transaction of its own, so that no
// table stays locked while the others are read. The area reaches the database
// only as parameters: a query that runs out of time is logged there.
func (r *reading) transaction(ctx context.Context, work func(pgx.Tx) error) error {
	waiting, cancel := context.WithDeadline(ctx, r.until)
	defer cancel()
	tx, err := r.db.Begin(waiting)
	if err != nil {
		if waiting.Err() != nil && ctx.Err() == nil {
			return ErrBusy // No connection became free in time.
		}
		return fmt.Errorf("areamap: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	left := time.Until(r.until)
	if left < time.Millisecond {
		return ErrBusy
	}
	// A generic plan does not know how large the area is.
	settings := fmt.Sprintf(`SET TRANSACTION READ ONLY; SET LOCAL statement_timeout = %d; SET LOCAL lock_timeout = %d;
		SET LOCAL plan_cache_mode = force_custom_plan; SET LOCAL jit = off`, left.Milliseconds(), lockTimeout.Milliseconds())
	if _, err := tx.Exec(ctx, settings); err != nil {
		return fmt.Errorf("areamap: settings: %w", err)
	}
	err = work(tx)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		// Only the code: a message could repeat a value.
		if code := pgErr.Code; code == "57014" || code == "55P03" {
			return ErrBusy
		}
		return errors.New("areamap: map data: SQLSTATE " + pgErr.Code)
	}
	return err
}
