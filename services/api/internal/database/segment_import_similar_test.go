package database

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"
	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// similarByWholeLines decides for every pair of stored tracks whether they are
// similar, and compares the whole lines each time. The search for an import
// must find the same ones.
const similarByWholeLines = `
	SELECT imported.id, candidate.id, s.bidirectional, ST_AsBinary(imported.track), ST_AsBinary(candidate.track), limits.mercator
	FROM segment_versions imported
	JOIN segments i ON i.id = imported.segment_id AND NOT i.bidirectional
	CROSS JOIN segment_versions candidate
	JOIN segments s ON s.id = candidate.segment_id
	CROSS JOIN LATERAL (SELECT $2::float8 / cos(radians(ST_Y(ST_StartPoint(imported.track)))) AS mercator) limits
	WHERE i.created_by = ANY($1) AND s.created_by = ANY($1)
	  AND ST_DWithin(candidate.track::geography, imported.track::geography, 100)
	  AND abs(ST_Length(candidate.track::geography) - ST_Length(imported.track::geography)) <= $3 * ST_Length(imported.track::geography)
	  AND ST_HausdorffDistance(ST_Transform(candidate.track, 3857), ST_Transform(imported.track, 3857)) < limits.mercator
	  AND (s.bidirectional OR (
		ST_DistanceSphere(ST_StartPoint(candidate.track), ST_StartPoint(imported.track)) < $2
		AND ST_DistanceSphere(ST_EndPoint(candidate.track), ST_EndPoint(imported.track)) < $2
		AND (SELECT sum(ST_DistanceSphere(ST_LineInterpolatePoint(candidate.track, part), ST_LineInterpolatePoint(imported.track, part)))
		         <= sum(ST_DistanceSphere(ST_LineInterpolatePoint(candidate.track, part), ST_LineInterpolatePoint(imported.track, 1 - part)))
		     FROM unnest(ARRAY[0.1, 0.2, 0.3, 0.4, 0.6, 0.7, 0.8, 0.9]::float8[]) AS part)))`

// similarTestCourses returns courses as metres east and north of a start.
func similarTestCourses() map[string][][2]float64 {
	line := func(east, from, to, step float64) (out [][2]float64) {
		for north := from; north <= to; north += step {
			out = append(out, [2]float64{east, north})
		}
		return out
	}
	backwards := func(course [][2]float64) [][2]float64 {
		out := slices.Clone(course)
		slices.Reverse(out)
		return out
	}
	loop := [][2]float64{{0, 0}, {0, 200}, {0, 400}, {200, 400}, {400, 400}, {400, 200}, {400, 0}, {200, 0}, {0, 0}}
	elsewhere := append(slices.Clone(loop[4:]), loop[1:5]...)
	return map[string][][2]float64{
		"line":                      line(0, 0, 900, 30),
		"line backwards":            backwards(line(0, 0, 900, 30)),
		"line in one edge":          {{0, 0}, {0, 900}},
		"line in one edge back":     {{0, 900}, {0, 0}},
		"line 20 m beside":          line(20, 0, 900, 45),
		"line 29 m beside":          line(29, 0, 900, 30),
		"line 31 m beside":          line(31, 0, 900, 30),
		"line 60 m beside":          line(60, 0, 900, 30),
		"line 300 m beside":         line(300, 0, 900, 30),
		"line 25 m longer":          line(0, -25, 925, 25),
		"line 60 m longer":          line(0, 0, 960, 30),
		"line with a detour":        append(append(line(0, 0, 390, 30), [2]float64{150, 450}), line(0, 510, 900, 30)...),
		"line with a small detour":  append(append(line(0, 0, 420, 30), [2]float64{45, 435}), line(0, 450, 900, 30)...),
		"crossing":                  {{-450, 450}, {0, 450}, {450, 450}},
		"same start":                {{0, 0}, {450, 0}, {900, 0}},
		"short":                     {{0, 0}, {0, 50}},
		"loop":                      loop,
		"loop backwards":            backwards(loop),
		"loop from elsewhere":       elsewhere,
		"loop from elsewhere back":  backwards(elsewhere),
		"loop from within an edge":  {{0, 100}, {0, 400}, {400, 400}, {400, 0}, {0, 0}, {0, 100}},
		"loop with few points":      {{0, 0}, {0, 400}, {400, 400}, {400, 0}, {0, 0}},
		"loop without its way back": {{0, 0}, {0, 400}, {400, 400}, {400, 0}, {400, 400}, {0, 400}, {0, 0}},
		"loop twice":                append(slices.Clone(loop), loop[1:]...),
		"other loop, same start":    {{0, 0}, {0, -400}, {400, -400}, {400, 0}, {0, 0}},
		"there and back":            append(line(0, 0, 900, 30), backwards(line(0, 0, 870, 30))...),
		"long edge":                 {{0, 0}, {20000, 20000}},
		"long edge with points":     {{0, 0}, {5000, 5000}, {10000, 10000}, {20000, 20000}},
		"long edge with a turn":     {{0, 0}, {9000, 11000}, {20000, 20000}},
		// Only used 10 m from the pole. The projection stretches the limit so
		// much there that both are similar but for the distance on the ground.
		"pole":               {{0, 0}, {0, -42}},
		"pole, 105 m beyond": {{0, -147}, {0, -189}},
	}
}

func TestSimilarSegmentSearchFindsTheSameSegments(t *testing.T) {
	seed, _ := segmentPRTestDB(t)
	metre := 180 / (math.Pi * orb.EarthRadius)
	courses := similarTestCourses()

	// A private segment is found by its owner only, so every owner stands for
	// one candidate, both ways or one way.
	type candidate struct{ name, owner string }
	var owners []string
	var oneWay, bothWays []candidate
	for name := range courses {
		for _, list := range []*[]candidate{&oneWay, &bothWays} {
			owner := insertTestUser(t, seed)
			owners = append(owners, owner)
			*list = append(*list, candidate{name, owner})
		}
	}
	t.Cleanup(func() {
		if _, err := seed.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = ANY($1)`, owners); err != nil {
			t.Error(err)
		}
	})

	type pair struct {
		place, imported, candidate string
		bidirectional              bool
	}
	type version struct{ place, name string }
	versions := map[string]version{}
	imports := map[version]string{}
	places := map[string]orb.Point{
		"low latitude": {-41, -12},
		"89.5 degrees": {-41, 89.5},
		"antimeridian": {179.999, 12},
		"far south":    {-179.999, -75},
		"pole":         {-41, 90 - 10*metre},
	}
	for place, origin := range places {
		for _, c := range slices.Concat(oneWay, bothWays) {
			// At 89.5 degrees the long courses would lead past the pole.
			if (place == "pole") != strings.HasPrefix(c.name, "pole") ||
				place == "89.5 degrees" && strings.HasPrefix(c.name, "long edge") {
				continue
			}
			var points []string
			for _, p := range courses[c.name] {
				lat := origin[1] + p[1]*metre
				lng := math.Remainder(origin[0]+p[0]*metre/math.Cos(origin[1]*math.Pi/180), 360)
				points = append(points, fmt.Sprintf("[%.9f,%.9f]", lng, lat))
			}
			track := `{"type":"LineString","coordinates":[` + strings.Join(points, ",") + `]}`
			segment, id := uuid.NewString(), uuid.NewString()
			if _, err := seed.Pool.Exec(t.Context(), `
				INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility, bidirectional)
				VALUES ($1, $2, $3, 'bike', 'standard', 'private', $4)`,
				segment, c.owner, c.name, slices.Contains(bothWays, c)); err != nil {
				t.Fatal(err)
			}
			if _, err := seed.Pool.Exec(t.Context(), `
				INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
				VALUES ($1, $2, 1, ST_SetSRID(ST_GeomFromGeoJSON($3), 4326), CURRENT_DATE, $4)`,
				id, segment, track, c.owner); err != nil {
				t.Fatal(err)
			}
			versions[id] = version{place, c.name}
			imports[version{place, c.name}] = track
		}
	}

	want := map[pair]bool{}
	rows, err := seed.Pool.Query(t.Context(), similarByWholeLines, owners, float64(similarSegmentDistanceM), similarSegmentLengthDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var importedID, candidateID string
		var bidirectional bool
		var lines [2][]byte
		var limit float64
		if err := rows.Scan(&importedID, &candidateID, &bidirectional, &lines[0], &lines[1], &limit); err != nil {
			t.Fatal(err)
		}
		imported, err := storedLine(lines[0])
		if err != nil {
			t.Fatal(err)
		}
		existing, err := storedLine(lines[1])
		if err != nil {
			t.Fatal(err)
		}
		imported, existing = geo.LineStringToMercator(imported), geo.LineStringToMercator(existing)
		if geo.LineCoveredPlanar(existing, imported, limit) && geo.LineCoveredPlanar(imported, existing, limit) {
			i := versions[importedID]
			want[pair{i.place, i.name, versions[candidateID].name, bidirectional}] = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, place := range []string{"low latitude", "89.5 degrees", "antimeridian", "far south"} {
		for _, p := range []pair{
			{place, "line", "line 20 m beside", false},
			{place, "line", "line backwards", true},
			{place, "loop", "loop from elsewhere", true},
			{place, "line", "line in one edge", false},
		} {
			if !want[p] {
				t.Errorf("%+v is not similar, the test does not cover it", p)
			}
		}
		// Across the antimeridian the points of the two differ too much.
		if p := (pair{place, "loop", "loop from within an edge", true}); !want[p] && place != "antimeridian" {
			t.Errorf("%+v is not similar, the test does not cover it", p)
		}
		if p := (pair{place, "loop", "loop backwards", false}); want[p] {
			t.Errorf("%+v is similar", p)
		}
	}

	if p := (pair{"pole", "pole", "pole, 105 m beyond", true}); want[p] {
		t.Errorf("%+v is similar", p)
	}

	db := strictDB(t)
	var group errgroup.Group
	group.SetLimit(4)
	for i, list := range [][]candidate{oneWay, bothWays} {
		for _, c := range list {
			group.Go(func() error {
				ctx := dbaccount.As(t.Context(), c.owner)
				return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
					// Thousands of searches need not be planned one by one.
					if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
						return err
					}
					for imported, track := range imports {
						course, err := decodeSegmentCourse(track)
						if err != nil {
							return err
						}
						got, err := similarSegmentExistsTx(ctx, tx, c.owner, "bike", course)
						if err != nil {
							return err
						}
						if p := (pair{imported.place, imported.name, c.name, i == 1}); got != want[p] {
							t.Errorf("%+v: similar = %v, want %v", p, got, want[p])
						}
					}
					return nil
				})
			})
		}
	}
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
}

// explainTx returns the plan of a query instead of its rows.
type explainTx struct {
	pgx.Tx
	plan string
}

func (e *explainTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := e.Tx.Query(ctx, "EXPLAIN "+sql, args...)
	if err != nil {
		return nil, err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	e.plan = strings.Join(lines, "\n")
	return e.Tx.Query(ctx, "SELECT ''::bytea, 0::float8 WHERE false")
}

// The time to compare two whole lines grows with the product of their numbers
// of points. The search must not do that for courses that are not similar, and
// must find the courses nearby through the index.
func TestSimilarSegmentSearchSkipsWholeLines(t *testing.T) {
	seed, userID := segmentPRTestDB(t)
	// Waves along a parallel: moved north, turned at the start, or with a
	// detour between the same ends.
	const line = `(SELECT ST_SetSRID(ST_MakeLine(ST_MakePoint(-38 + i * 0.0001,
			-31 + 0.01 * sin(i / 100.0) + $1::float8 + $2::float8 * i + $3::float8 * sin(pi() * i / 600)) ORDER BY i), 4326)
		FROM generate_series(0, 600) i)`
	insert := func(t *testing.T, q Querier, shift, turn, detour float64, opposite bool) {
		t.Helper()
		id := uuid.NewString()
		if _, err := q.Exec(t.Context(), `INSERT INTO segments (id, created_by, name, sport_group, segment_type, bidirectional)
			VALUES ($1, $2, 'Neighbour', 'bike', 'standard', $3)`, id, userID, !opposite); err != nil {
			t.Fatal(err)
		}
		if _, err := q.Exec(t.Context(), `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, created_by)
			SELECT $4, 1, CASE WHEN $5 THEN ST_Reverse(track) ELSE track END, CURRENT_DATE, $6 FROM (SELECT `+line+` AS track) t`,
			shift, turn, detour, id, opposite, userID); err != nil {
			t.Fatal(err)
		}
	}
	others := insertTestUser(t, seed)
	t.Cleanup(func() {
		if _, err := seed.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = ANY($1)`, []string{userID, others}); err != nil {
			t.Error(err)
		}
	})
	insert(t, seed.Pool, 0.003, 0, 0, false)
	insert(t, seed.Pool, 0.0006, 0, 0, false)
	insert(t, seed.Pool, 0, 0.00003, 0, false)
	insert(t, seed.Pool, 0, 0, 0.003, false)
	insert(t, seed.Pool, 0, 0, 0, true)
	// Enough others far away that reading all of them is no alternative.
	for _, stmt := range []string{
		`INSERT INTO segments (created_by, name, sport_group, segment_type) SELECT $1, i::text, 'bike', 'standard' FROM generate_series(1, 3000) i`,
		`INSERT INTO segment_versions (segment_id, version_number, track, valid_from, created_by)
		 SELECT id, 1, ST_SetSRID(ST_MakeLine(ST_MakePoint(-120 + name::int * 0.02, 5), ST_MakePoint(-120 + name::int * 0.02, 5.01)), 4326), CURRENT_DATE, $1
		 FROM segments WHERE created_by = $1`,
	} {
		if _, err := seed.Pool.Exec(t.Context(), stmt, others); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := seed.Pool.Exec(t.Context(), `ANALYZE segments, segment_versions`); err != nil {
		t.Fatal(err)
	}
	var track string
	if err := seed.Pool.QueryRow(t.Context(), `SELECT ST_AsGeoJSON(`+line+`, 15)`, 0., 0., 0.).Scan(&track); err != nil {
		t.Fatal(err)
	}
	course, err := decodeSegmentCourse(track)
	if err != nil {
		t.Fatal(err)
	}

	ctx := dbaccount.As(t.Context(), userID)
	err = pgx.BeginFunc(ctx, strictDB(t).Pool, func(tx pgx.Tx) error {
		explained := &explainTx{Tx: tx}
		if _, err := similarSegmentExistsTx(ctx, explained, userID, "bike", course); err != nil {
			return err
		}
		if !strings.Contains(explained.plan, "segment_versions_track_idx") {
			t.Errorf("the search does not use the index on the tracks:\n%s", explained.plan)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Counting calls takes the rights of the database owner. It does not depend
	// on the speed of the machine.
	for _, similar := range []bool{false, true} {
		tx, err := seed.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck
		want := 0
		if similar {
			insert(t, tx, 0.00005, 0, 0, false)
			want = 1
		}
		if _, err := tx.Exec(t.Context(), `SET LOCAL track_functions = 'all'`); err != nil {
			t.Fatal(err)
		}
		if got, err := similarSegmentExistsTx(t.Context(), tx, userID, "bike", course); err != nil || got != similar {
			t.Fatalf("similar = %v, %v; want %v", got, err, similar)
		}
		for _, function := range []string{"st_hausdorffdistance(geometry,geometry)", "st_dwithin(geography,geography,double precision,boolean)"} {
			var calls int
			if err := tx.QueryRow(t.Context(), `SELECT coalesce(sum(calls), 0) FROM pg_stat_xact_user_functions WHERE funcid = $1::text::regprocedure`, function).Scan(&calls); err != nil {
				t.Fatal(err)
			}
			if calls != want {
				t.Errorf("%d calls of %s next to a similar course: %v, want %d", calls, function, similar, want)
			}
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
