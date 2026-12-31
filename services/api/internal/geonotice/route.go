package geonotice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

const (
	// MaxRouteLengthM and MaxRoutePoints bound a route that is compared.
	MaxRouteLengthM = 1_000_000
	MaxRoutePoints  = 100_000
	// samplesPerBox is how much of a route one search box covers.
	samplesPerBox = 25
)

// ErrRoute: the lines are no route that can be compared.
var ErrRoute = errors.New("unusable route")

// Route is what is compared with the closures.
type Route struct {
	// Lines are the connected parts, as longitude and latitude. What lies
	// between two of them is unknown.
	Lines []orb.LineString
	// Cycling: closures that concern cycling alone count, too.
	Cycling bool
}

// RouteClosures are the closures on a route and how current they are.
type RouteClosures struct {
	ServerTime time.Time `json:"server_time"`
	// TileState is the state of the notices that were compared.
	TileState   string         `json:"tile_state"`
	LastSuccess *time.Time     `json:"last_success"` // of the oldest source; null: one was never loaded
	Stale       bool           `json:"stale"`
	Closures    []RouteClosure `json:"closures"`
}

// RouteClosure is a closure and where the route runs on it, in the order of
// the route. It applies now or later.
type RouteClosure struct {
	Detail
	Stretches []Stretch `json:"stretches"`
}

// Stretch is a part of a route. A place the route passes has one point and no
// length.
type Stretch struct {
	Line  int            `json:"line"` // number of the connected part, from 0
	FromM float64        `json:"from_m"`
	ToM   float64        `json:"to_m"`
	Path  orb.LineString `json:"path"`
}

// routePart is one line of a route, cut into samples.
type routePart struct {
	line    orb.LineString
	at      []float64
	samples []sample
}

// box is where one part of a route is searched.
type box struct {
	part, first int // number of the part and of its first sample
	orb.Bound
}

// Check returns ErrRoute if the lines cannot be compared.
func (r Route) Check() error {
	if len(r.Lines) == 0 {
		return fmt.Errorf("%w: no lines", ErrRoute)
	}
	points, length := 0, 0.0
	for _, line := range r.Lines {
		points += len(line)
		if len(line) < 2 || points > MaxRoutePoints {
			return fmt.Errorf("%w: a line needs two points, all together at most %d", ErrRoute, MaxRoutePoints)
		}
		if slices.ContainsFunc(line, func(p orb.Point) bool { return math.Abs(p.Lon()) > 180 || math.Abs(p.Lat()) > maxLatitude }) {
			return fmt.Errorf("%w: a point is outside the map", ErrRoute)
		}
		for i := 1; i < len(line); i++ {
			// Across the edge of the map a line would run around the world.
			if math.Abs(line[i].Lon()-line[i-1].Lon()) > 180 {
				return fmt.Errorf("%w: a line crosses the edge of the map", ErrRoute)
			}
			length += metresBetween(line[i-1], line[i])
		}
	}
	if length > MaxRouteLengthM {
		return fmt.Errorf("%w: longer than %d km", ErrRoute, MaxRouteLengthM/1000)
	}
	return nil
}

func (r Route) parts() ([]routePart, []box, error) {
	if err := r.Check(); err != nil {
		return nil, nil, err
	}
	parts := make([]routePart, len(r.Lines))
	var boxes []box
	for i, line := range r.Lines {
		at := lengthsAlong(line, metresBetween)
		samples := divide(line, at)
		parts[i] = routePart{line, at, samples}
		for first := 0; first < len(samples); first += samplesPerBox {
			b := box{part: i, first: first, Bound: samples[first].a.Bound()}
			for _, s := range samples[first:min(first+samplesPerBox, len(samples))] {
				b.Bound = b.Extend(s.a).Extend(s.b)
			}
			boxes = append(boxes, b)
		}
	}
	return parts, boxes, nil
}

func metresBetween(a, b orb.Point) float64 {
	return geo.DistanceHaversine(a.Lat(), a.Lon(), b.Lat(), b.Lon())
}

// pad returns the bounds with a margin in metres on each side.
func pad(b orb.Bound, metres float64) orb.Bound {
	y := metres / metresPerDegree
	x := y / math.Cos(math.Max(math.Abs(b.Min.Lat()), math.Abs(b.Max.Lat()))*math.Pi/180)
	return orb.Bound{Min: orb.Point{b.Min[0] - x, b.Min[1] - y}, Max: orb.Point{b.Max[0] + x, b.Max[1] + y}}
}

// boxArgs returns the bounds as parameters of searchBoxes.
func boxArgs(boxes []box, metres float64) []any {
	out := [4][]float64{}
	for _, b := range boxes {
		p := pad(b.Bound, metres)
		for i, v := range []float64{p.Min[0], p.Min[1], p.Max[0], p.Max[1]} {
			out[i] = append(out[i], v)
		}
	}
	return []any{out[0], out[1], out[2], out[3]}
}

// searchBoxes numbers the boxes of four parameters from 1.
func searchBoxes(first int) string {
	return fmt.Sprintf(`SELECT n, ST_MakeEnvelope(x1, y1, x2, y2, 4326) AS envelope
		FROM unnest($%d::float8[], $%d::float8[], $%d::float8[], $%d::float8[]) WITH ORDINALITY AS b(x1, y1, x2, y2, n)`,
		first, first+1, first+2, first+3)
}

// candidate is a closure near a route.
type candidate struct {
	id       int64
	oneWay   bool
	boxes    []int64 // numbers of the boxes it is near, from 1
	areas    []orb.Geometry
	sections []wayShare
}

type wayShare struct {
	way        int64
	start, end float64
}

// OnRoute returns the closures the route runs on that have not ended. It reads
// one state of the notices and stores nothing.
func (r Reader) OnRoute(ctx context.Context, route Route, now time.Time) (RouteClosures, error) {
	out := RouteClosures{ServerTime: now.UTC(), Closures: []RouteClosure{}}
	parts, boxes, err := route.parts()
	if err != nil {
		return RouteClosures{}, err
	}
	var (
		candidates []candidate
		ways       surroundings
		details    []Detail
	)
	// Comparing a long route takes seconds and needs no connection.
	err = pgx.BeginTxFunc(ctx, r.DB, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if out.TileState, out.LastSuccess, out.Stale, err = r.freshness(ctx, tx, now); err != nil || len(boxes) == 0 {
			return err
		}
		if candidates, err = r.candidates(ctx, tx, route, boxes, now); err != nil || len(candidates) == 0 {
			return err
		}
		if ways, err = waysAround(ctx, tx, candidates, boxes); err != nil {
			return err
		}
		ids := make([]int64, len(candidates))
		for i, c := range candidates {
			ids[i] = c.id
		}
		details, err = r.details(ctx, tx, ids, now)
		return err
	})
	if err != nil {
		return RouteClosures{}, fmt.Errorf("compare a route with the closures: %w", err)
	}
	stretches := map[int64][]Stretch{}
	for _, c := range candidates {
		if stretches[c.id], err = c.stretches(ctx, parts, boxes, ways); err != nil {
			return RouteClosures{}, fmt.Errorf("compare a route with the closures: %w", err)
		}
	}
	for _, d := range details {
		if on := stretches[d.ID]; len(on) > 0 {
			out.Closures = append(out.Closures, RouteClosure{d, on})
		}
	}
	slices.SortFunc(out.Closures, func(a, b RouteClosure) int {
		return cmp.Or(a.Stretches[0].compare(b.Stretches[0]), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (s Stretch) compare(o Stretch) int {
	return cmp.Or(cmp.Compare(s.Line, o.Line), cmp.Compare(s.FromM, o.FromM))
}

// freshness returns the state of the notices and that of their oldest source.
func (r Reader) freshness(ctx context.Context, tx pgx.Tx, now time.Time) (state string, oldest *time.Time, stale bool, err error) {
	var stored string
	success := map[string]*time.Time{}
	rows, err := tx.Query(ctx, `SELECT `+revisions+`, key, last_success_at FROM geo_notice_sources WHERE key = ANY($1::text[])`,
		r.keys())
	if err != nil {
		return "", nil, false, err
	}
	var key string
	var at *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&stored, &key, &at}, func() error { success[key] = at; return nil }); err != nil {
		return "", nil, false, err
	}
	for i, s := range r.Sources {
		at := success[s.Key]
		if at == nil {
			return tileState(stored), nil, false, nil
		}
		stale = stale || s.stale(at, now)
		if i == 0 || at.Before(*oldest) {
			oldest = at
		}
	}
	return tileState(stored), oldest, stale, nil
}

// candidates returns the closures near the route that concern it.
func (r Reader) candidates(ctx context.Context, tx pgx.Tx, route Route, boxes []box, now time.Time) ([]candidate, error) {
	concerned := []string{ActivityAccess}
	if route.Cycling {
		concerned = append(concerned, ActivityCycling)
	}
	// A route is at most this far from the geometry of a closure it runs on,
	// except where a point stands for a whole way.
	args := r.allowedArgs(append([]any{concerned, now}, boxArgs(boxes, sameWay+maxBeside+sampleStep)...)...)
	rows, err := tx.Query(ctx, `
		WITH allowed AS (`+allowed+`), box AS MATERIALIZED (`+searchBoxes(6)+`),
		current AS (
			SELECT n.id, n.one_way FROM geo_notices n JOIN allowed USING (source_key, license_name, license_uri)
			WHERE n.kind = '`+KindClosure+`' AND n.activities && $4::text[] AND (n.end_provisional OR n.valid_until > $5)
		),
		near AS (
			SELECT a.notice_id, b.n FROM box b
			JOIN geo_notice_areas a ON a.geom && b.envelope AND ST_Intersects(a.geom, b.envelope)
			UNION
			SELECT a.notice_id, b.n FROM geo_notice_areas a
			JOIN geo_notice_ways s USING (notice_id)
			JOIN osm_ways w ON w.osm_id = s.way_id
			JOIN box b ON w.geom && b.envelope AND ST_Intersects(w.geom, b.envelope)
			WHERE ST_Dimension(a.geom) = 0
		)
		SELECT c.id, c.one_way, array_agg(n.n ORDER BY n.n)
		FROM current c JOIN near n ON n.notice_id = c.id
		GROUP BY c.id, c.one_way ORDER BY c.id`, args...)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c candidate, err error) {
		return c, row.Scan(&c.id, &c.oneWay, &c.boxes)
	})
	if err != nil || len(found) == 0 {
		return nil, err
	}
	number, ids := map[int64]int{}, make([]int64, len(found))
	for i, c := range found {
		number[c.id], ids[i] = i, c.id
	}
	rows, err = tx.Query(ctx, `SELECT notice_id, ST_AsBinary(geom) FROM geo_notice_areas WHERE notice_id = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, err
	}
	var id int64
	var wkb []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &wkb}, func() error {
		g, err := geo.UnmarshalWKB(wkb)
		found[number[id]].areas = append(found[number[id]].areas, g)
		return err
	}); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT notice_id, way_id, start_share, end_share FROM geo_notice_ways WHERE notice_id = ANY($1) ORDER BY notice_id, position`, ids)
	if err != nil {
		return nil, err
	}
	var s wayShare
	_, err = pgx.ForEachRow(rows, []any{&id, &s.way, &s.start, &s.end}, func() error {
		found[number[id]].sections = append(found[number[id]].sections, s)
		return nil
	})
	return found, err
}

// surroundings are OSM ways as they lie today.
type surroundings struct {
	lines map[int64]orb.LineString
	near  map[int64][]int64 // the ways near each box, by the number of the box from 1
}

// waysAround returns the ways the closures name and those next to the route
// near them.
func waysAround(ctx context.Context, tx pgx.Tx, candidates []candidate, boxes []box) (surroundings, error) {
	s := surroundings{map[int64]orb.LineString{}, map[int64][]int64{}}
	wanted := map[int64]bool{}
	for _, c := range candidates {
		for _, n := range c.boxes {
			s.near[n] = nil
		}
		for _, section := range c.sections {
			wanted[section.way] = true
		}
	}
	numbers := slices.Sorted(maps.Keys(s.near))
	searched := make([]box, len(numbers))
	for i, n := range numbers {
		searched[i] = boxes[n-1]
	}
	// A closed line is moved by at most maxSnap onto the way next to it. All
	// ways that far from it must be known, not only those next to the route.
	rows, err := tx.Query(ctx, `WITH box AS MATERIALIZED (`+searchBoxes(1)+`)
		SELECT b.n, w.osm_id FROM box b JOIN osm_ways w ON w.geom && b.envelope WHERE w.osm_id IS NOT NULL`,
		boxArgs(searched, 2*maxSnap+maxBeside+sampleStep)...)
	if err != nil {
		return surroundings{}, err
	}
	var n, id int64
	if _, err := pgx.ForEachRow(rows, []any{&n, &id}, func() error {
		number := numbers[n-1]
		s.near[number] = append(s.near[number], id)
		wanted[id] = true
		return nil
	}); err != nil {
		return surroundings{}, err
	}
	// On its own, because together with the search it would read the whole table.
	rows, err = tx.Query(ctx, `SELECT osm_id, ST_AsBinary(geom) FROM osm_ways WHERE osm_id = ANY($1)`, slices.Collect(maps.Keys(wanted)))
	if err != nil {
		return surroundings{}, err
	}
	var wkb []byte
	_, err = pgx.ForEachRow(rows, []any{&id, &wkb}, func() error {
		g, err := geo.UnmarshalWKB(wkb)
		if line, ok := g.(orb.LineString); ok && len(line) > 1 {
			s.lines[id] = line
		}
		return err
	})
	return s, err
}

// stretches returns where the route runs on the closure.
func (c candidate) stretches(ctx context.Context, parts []routePart, boxes []box, ways surroundings) (out []Stretch, err error) {
	f := flatAt(boxes[c.boxes[0]-1].Center())
	around := pieces{}
	added := map[int64]bool{}
	for _, n := range c.boxes {
		for _, id := range ways.near[n] {
			if !added[id] {
				added[id] = true
				around.addLine(f.line(ways.lines[id]))
			}
		}
	}
	var sections []section
	// Some notices name a section several times.
	named := map[wayShare]bool{}
	for _, s := range c.sections {
		share := s
		if !c.oneWay {
			share.start, share.end = min(s.start, s.end), max(s.start, s.end)
		}
		if line, ok := ways.lines[s.way]; ok && !named[share] {
			named[share] = true
			sections = append(sections, section{f.line(line), s.start, s.end})
		}
	}
	closed := closedBy(f.published(c.areas), sections, c.oneWay, around)
	// The boxes are in the order of the route.
	for i := 0; i < len(c.boxes); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		number := boxes[c.boxes[i]-1].part
		part := parts[number]
		var samples []sample
		for ; i < len(c.boxes) && boxes[c.boxes[i]-1].part == number; i++ {
			first := boxes[c.boxes[i]-1].first
			samples = append(samples, part.samples[first:min(first+samplesPerBox, len(part.samples))]...)
		}
		for _, s := range closed.spansOn(f, samples, around) {
			out = append(out, Stretch{Line: number, FromM: s.from, ToM: s.to, Path: cut(part.line, part.at, s.from, s.to)})
		}
	}
	slices.SortFunc(out, Stretch.compare)
	return out, nil
}
