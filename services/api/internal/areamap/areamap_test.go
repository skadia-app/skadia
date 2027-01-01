package areamap

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/relief"
)

// The fixtures lie in an empty part of the ocean.
const west, south = -30.0, 10.0

func viewOf(degrees float64) relief.View {
	return relief.View{Bounds: dem.Bounds{West: west, South: south, East: west + degrees, North: south + degrees/2}, Width: 1000, Height: 500}
}

func seed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	clean := func() {
		for _, sql := range []string{
			`DELETE FROM osm_forests WHERE osm_id BETWEEN -9200099 AND -9200000`,
			`DELETE FROM osm_landuse WHERE osm_id BETWEEN -9200099 AND -9200000`,
			`DELETE FROM osm_ways WHERE osm_id BETWEEN -9200099 AND -9200000`,
			`DELETE FROM osm_waterways WHERE osm_id BETWEEN -9200099 AND -9200000`,
			`DELETE FROM osm_pois WHERE osm_id BETWEEN -9200099 AND -9200000`,
		} {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Error(err)
			}
		}
	}
	clean()
	t.Cleanup(clean)
	box := `ST_MakeEnvelope(-30 + $1::float8, 10 + $2::float8, -30 + $3::float8, 10 + $4::float8, 4326)`
	line := `ST_SetSRID(ST_MakeLine(ST_MakePoint(-30 + $1::float8, 10 + $2::float8), ST_MakePoint(-30 + $3::float8, 10 + $4::float8)), 4326)`
	for _, row := range []struct {
		sql  string
		args []any
	}{
		// A large forest, stored twice for two regions, and a tiny one.
		{`INSERT INTO osm_forests (osm_id, landuse, geom) VALUES (-9200001, 'forest', ` + box + `)`, []any{.1, .05, .2, .1}},
		{`INSERT INTO osm_forests (osm_id, landuse, geom) VALUES (-9200001, 'forest', ` + box + `)`, []any{.1, .05, .2, .1}},
		{`INSERT INTO osm_forests (osm_id, landuse, geom) VALUES (-9200002, 'forest', ` + box + `)`, []any{.3, .05, .3001, .0501}},
		{`INSERT INTO osm_landuse (osm_id, landuse, geom) VALUES (-9200003, 'residential', ` + box + `)`, []any{.25, .05, .3, .1}},
		{`INSERT INTO osm_landuse (osm_id, landuse, geom) VALUES (-9200004, 'military', ` + box + `)`, []any{.25, .15, .3, .2}},
		// A shop area within the residential one, drawn the other way round.
		{`INSERT INTO osm_landuse (osm_id, landuse, geom) VALUES (-9200009, 'retail', ST_Reverse(` + box + `))`, []any{.27, .07, .28, .08}},
		{`INSERT INTO osm_ways (osm_id, highway, geom) VALUES (-9200005, 'motorway', ` + line + `)`, []any{0., 0., .4, .2}},
		{`INSERT INTO osm_ways (osm_id, highway, geom) VALUES (-9200006, 'secondary', ` + line + `)`, []any{0., .1, .4, .1}},
		{`INSERT INTO osm_ways (osm_id, highway, geom) VALUES (-9200007, 'track', ` + line + `)`, []any{0., .2, .4, .2}},
		{`INSERT INTO osm_waterways (osm_id, waterway, geom) VALUES (-9200008, 'stream', ` + line + `)`, []any{0., .1, .4, .2}},
	} {
		if _, err := pool.Exec(ctx, row.sql, row.args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, p := range []struct {
		name, category, subtype string
		ele                     any
		x, y                    float64
	}{
		{"Wzdorf", "settlement", "village", nil, .1, .1},
		{"Wzstadt", "settlement", "city", nil, .2, .1},
		{"Wzstadt", "settlement", "city", nil, .2, .1}, // the same object of another region
		{"Wzviertel", "settlement", "suburb", nil, .2, .15},
		{"Wzspitze", "summit", "", 2100.0, .3, .1},
		{"Wzkuppe", "summit", "", nil, .3, .1},
	} {
		id := -9200010 - i
		if i == 2 {
			id++
		}
		if _, err := pool.Exec(ctx, `INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom)
			VALUES ($1, 'N', $2, $3, 'place', $4, $5, ST_SetSRID(ST_MakePoint($6, $7), 4326))`,
			id, p.name, p.category, p.subtype, p.ele, west+p.x, south+p.y); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRead(t *testing.T) {
	seed(t, testdb.Open(t))
	pool, _ := strict.Open(t)
	r := NewReader(pool)
	ctx := dbaccount.Authenticated(t.Context(), "00000000-0000-0000-0000-000000000001", false, false)

	m, err := r.Read(ctx, "user", viewOf(.4))
	if err != nil {
		t.Fatal(err)
	}
	if m.Width != 2000 || m.Height != 1000 {
		t.Errorf("size %d x %d", m.Width, m.Height)
	}
	// From a quarter to half of the width, and the upper half of the lower half.
	if m.Forest != "M 1000 500 l -500 0 0 250 500 0 z" {
		t.Errorf("forest %q", m.Forest)
	}
	if strings.Count(m.BuiltUp, "M") != 2 || strings.Count(m.MainRoad, "M") != 1 || strings.Count(m.Road, "M") != 1 || m.River != "" || m.Water != "" {
		t.Errorf("other shapes: %+v", m)
	}
	// Otherwise the smaller area would be a hole in the larger one.
	for path := range strings.SplitSeq(m.BuiltUp, " M ") {
		if area := turn(t, path); area >= 0 {
			t.Errorf("outline %q turns the other way: %v", path, area)
		}
	}
	if len(m.Places) != 2 || m.Places[0].Name != "Wzstadt" || m.Places[1].Name != "Wzdorf" || m.Places[0].X != 1000 {
		t.Errorf("places %+v", m.Places)
	}
	if len(m.Summits) != 1 || m.Summits[0].ElevationM != 2100 {
		t.Errorf("summits %+v", m.Summits)
	}

	// A large area has neither small roads nor villages.
	m, err = r.Read(ctx, "user", viewOf(2))
	if err != nil {
		t.Fatal(err)
	}
	if m.Road != "" || m.MainRoad == "" || len(m.Places) != 1 {
		t.Errorf("large area: %+v", m)
	}
	// Only names are no map.
	v := viewOf(.01)
	v.Bounds.West, v.Bounds.East, v.Bounds.South, v.Bounds.North = west+.199, west+.201, south+.149, south+.151
	if _, err := r.Read(ctx, "user", v); !errors.Is(err, ErrNoMap) {
		t.Errorf("only names: %v", err)
	}
	if _, err := r.Read(ctx, "user", viewOf(3.1)); !errors.Is(err, ErrInvalidView) {
		t.Errorf("too large: %v", err)
	}
}

// turn returns twice the area of the relative path of a polygon, negative if it
// runs counterclockwise on the screen.
func turn(t *testing.T, path string) float64 {
	t.Helper()
	_, steps, _ := strings.Cut(path, " l ")
	fields := strings.Fields(strings.TrimSuffix(strings.TrimSpace(steps), "z"))
	var x, y, sum float64
	for i := 0; i+1 < len(fields); i += 2 {
		dx, errX := strconv.ParseFloat(fields[i], 64)
		dy, errY := strconv.ParseFloat(fields[i+1], 64)
		if errX != nil || errY != nil {
			t.Fatalf("path %q", path)
		}
		sum += x*(y+dy) - (x+dx)*y
		x, y = x+dx, y+dy
	}
	return sum
}

// An import that holds a table makes the map busy, not wait.
func TestRead_TableReplaced(t *testing.T) {
	owner := testdb.Open(t)
	seed(t, owner)
	tx, err := owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `LOCK TABLE osm_forests IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	pool, _ := strict.Open(t)
	ctx := dbaccount.Authenticated(t.Context(), "00000000-0000-0000-0000-000000000001", false, false)
	start := time.Now()
	if _, err := NewReader(pool).Read(ctx, "user", viewOf(.4)); !errors.Is(err, ErrBusy) {
		t.Errorf("error %v", err)
	}
	if waited := time.Since(start); waited > 3*time.Second {
		t.Errorf("waited %v", waited)
	}
}

type failing struct{}

func (failing) Begin(ctx context.Context) (pgx.Tx, error) { <-ctx.Done(); return nil, ctx.Err() }

func TestRead_NobodyWaits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	r := NewReader(failing{})
	if _, err := r.Read(ctx, "user", viewOf(.4)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v", err)
	}
	if !r.places.Idle() {
		t.Error("a place is still taken")
	}
}

// A request that gets no connection in its time does not keep its place longer.
func TestRead_NoConnection(t *testing.T) {
	view := viewOf(.4)
	r := &reading{db: failing{}, view: view, until: time.Now().Add(10 * time.Millisecond)}
	if _, err := r.read(t.Context(), detailOf(view)); !errors.Is(err, ErrBusy) {
		t.Errorf("error %v", err)
	}
}

// One account reads one map at a time, and all accounts together two.
func TestRead_Limits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewReader(failing{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		results := make(chan error, 2)
		for _, user := range []string{"a", "b"} {
			go func() { _, err := r.Read(ctx, user, viewOf(.4)); results <- err }()
		}
		synctest.Wait()
		for _, user := range []string{"a", "c"} {
			if leave, err := r.places.Enter(shortly(t), user); err == nil {
				leave()
				t.Errorf("another map at once for %s", user)
			}
		}
		cancel()
		for range 2 {
			if err := <-results; !errors.Is(err, context.Canceled) {
				t.Errorf("error %v", err)
			}
		}
	})
}

func shortly(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}
