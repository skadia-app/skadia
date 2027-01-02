package routing

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The tests here follow map data from the imported ways in the database
// through the graph build to a route. Their map lies in the open ocean.

const mapDataLat, mapDataLng = -46.5, -120.5

// mapPlace is a place in metres east and north of the middle of the test map.
type mapPlace struct{ east, north float64 }

func (p mapPlace) at() (lat, lng float64) {
	return mapDataLat + p.north/111_195, mapDataLng + p.east/(111_195*math.Cos(mapDataLat*math.Pi/180))
}

// mapWay is an imported way: its columns in osm_ways and its line.
type mapWay struct {
	id      int64
	columns map[string]any
	line    []mapPlace
}

// terrain is an elevation model that gives the height in metres of a place, or
// NaN where it has no measurement.
type terrain func(p mapPlace) float64

func (h terrain) ElevationAt(lat, lng float64) int32 {
	height := h(mapPlace{
		east:  (lng - mapDataLng) * 111_195 * math.Cos(mapDataLat*math.Pi/180),
		north: (lat - mapDataLat) * 111_195,
	})
	if math.IsNaN(height) {
		return dem.NoData
	}
	return int32(math.Round(10 * height))
}

func (h terrain) ElevationBatch(lats, lngs []int32) []int32 {
	out := make([]int32, len(lats))
	for i := range lats {
		out[i] = h.ElevationAt(float64(lats[i])/1e7, float64(lngs[i])/1e7)
	}
	return out
}

func (terrain) Close() {}

// testMap is the routing graph built from ways in the database.
type testMap struct {
	*graph.Graph
	router *UnifiedRouter
}

// buildTestMap builds the graph of the given ways. Without ground the area is
// flat.
func buildTestMap(t *testing.T, ground terrain, ways ...mapWay) testMap {
	t.Helper()
	seed, ctx := testdb.Open(t), context.Background()
	ids := make([]int64, len(ways))
	for i, w := range ways {
		ids[i] = w.id
	}
	defer func() {
		if _, err := seed.Exec(ctx, `DELETE FROM osm_ways WHERE osm_id = ANY($1)`, ids); err != nil {
			t.Errorf("remove ways: %v", err)
		}
	}()
	for _, w := range ways {
		line := make([]string, len(w.line))
		for i, p := range w.line {
			lat, lng := p.at()
			line[i] = fmt.Sprintf("%.7f %.7f", lng, lat)
		}
		names := slices.Sorted(maps.Keys(w.columns))
		args := []any{w.id, "LINESTRING(" + strings.Join(line, ",") + ")"}
		columns, values := "osm_id, geom", "$1, ST_GeomFromText($2, 4326)"
		for _, name := range names {
			args = append(args, w.columns[name])
			columns += ", " + name
			values += fmt.Sprintf(", $%d", len(args))
		}
		if _, err := seed.Exec(ctx, "INSERT INTO osm_ways ("+columns+") VALUES ("+values+")", args...); err != nil {
			t.Fatalf("insert way %d: %v", w.id, err)
		}
	}
	if ground == nil {
		ground = func(mapPlace) float64 { return 500 }
	}
	pool, _ := strict.Open(t)
	bbox := [4]float64{mapDataLat - 0.4, mapDataLng - 0.4, mapDataLat + 0.4, mapDataLng + 0.4}
	g, err := graph.Build(dbaccount.System(t.Context(), dbaccount.Maps), pool, "", &bbox, ground, nil, nil)
	if err != nil {
		t.Fatalf("build graph: %v", err)
	}
	return testMap{g, NewUnifiedRouter(&SingleGraphReader{G: g}, 1, 1, nil)}
}

// route calculates a route and fails the test when there is none.
func (m testMap) route(t *testing.T, p ProfileConfig, from, to mapPlace) *RouteResult {
	t.Helper()
	result, err := m.tryRoute(t, p, from, to)
	if err != nil {
		t.Fatalf("%s route: %v", p.Profile, err)
	}
	return result
}

func (m testMap) tryRoute(t *testing.T, p ProfileConfig, from, to mapPlace) (*RouteResult, error) {
	t.Helper()
	cfg, err := BuildCostConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	var req RouteRequest
	req.FromLat, req.FromLon = from.at()
	req.ToLat, req.ToLon = to.at()
	return m.router.Route(t.Context(), req, cfg)
}

// A valley 80 m deep lies under a bridge of three parts, and a ridge 200 m high
// over a tunnel. A branch of the bridge ends in the middle of the slope, and
// steps lead from its deck to the ground.
func TestBuildLevelsBridgesAndTunnels(t *testing.T) {
	ground := terrain(func(p mapPlace) float64 {
		switch {
		case p.east > 0 && p.east < 600: // valley
			return 500 - 80*math.Sin(p.east/600*math.Pi)
		case p.east > 1000 && p.east < 2000: // ridge
			return 500 + 200*math.Sin((p.east-1000)/1000*math.Pi)
		}
		return 500
	})
	way := func(id int64, structure string, line ...mapPlace) mapWay {
		w := mapWay{id: id, columns: map[string]any{"highway": "cycleway"}, line: line}
		if structure != "" {
			w.columns[structure] = true
		}
		return w
	}
	steps := way(-7000107, "", mapPlace{200, 0}, mapPlace{200, 20})
	steps.columns["highway"] = "steps"
	m := buildTestMap(t, ground,
		way(-7000101, "", mapPlace{-500, 0}, mapPlace{0, 0}),
		way(-7000102, "bridge", mapPlace{0, 0}, mapPlace{100, 0}, mapPlace{200, 0}),
		way(-7000103, "bridge", mapPlace{200, 0}, mapPlace{450, 0}),
		way(-7000104, "bridge", mapPlace{450, 0}, mapPlace{600, 0}),
		way(-7000105, "", mapPlace{600, 0}, mapPlace{800, 0}, mapPlace{1000, 0}),
		way(-7000106, "tunnel", mapPlace{1000, 0}, mapPlace{1300, 0}, mapPlace{1500, 0}, mapPlace{2000, 0}),
		steps,
		way(-7000108, "", mapPlace{2000, 0}, mapPlace{2500, 0}),
	)
	hiking := ProfileConfig{Profile: "hiking"}
	r := m.route(t, hiking, mapPlace{-400, 0}, mapPlace{2400, 0})
	if r.AscentM > 1 || r.DescentM > 1 {
		t.Errorf("ascent %.1f m, descent %.1f m over the bridge and through the tunnel, want none", r.AscentM, r.DescentM)
	}
	for _, p := range *r.ElevationProfile {
		if math.Abs(*p.EleM-500) > 0.2 {
			t.Fatalf("height %.1f m at %.0f m, want 500", *p.EleM, p.DistM)
		}
	}
	// The steps climb from the slope to the deck.
	r = m.route(t, hiking, mapPlace{200, 20}, mapPlace{-400, 0})
	if want := 80 * math.Sin(math.Pi/3); math.Abs(r.AscentM-want) > 1 {
		t.Errorf("ascent from the foot of the steps = %.1f m, want %.1f", r.AscentM, want)
	}
}

// profileOf returns the heights in metres along a way, from west to east, and
// checks that its ends agree with the nodes there.
func (m testMap) profileOf(t *testing.T, wayID int64) []float64 {
	t.Helper()
	for from := range m.NodeCount {
		for ei := m.Offsets[from]; ei < m.Offsets[from+1]; ei++ {
			to := m.Targets[ei]
			if m.EdgeOSMID(ei) != wayID || m.NodeLon[from] > m.NodeLon[to] {
				continue
			}
			profile := m.EdgeElevProf[m.EdgeElevOff[ei]:m.EdgeElevOff[ei+1]]
			if profile[0] != m.NodeEle[from] || profile[len(profile)-1] != m.NodeEle[to] {
				t.Errorf("way %d: profile %v between nodes at %d and %d", wayID, profile, m.NodeEle[from], m.NodeEle[to])
			}
			heights := make([]float64, len(profile))
			for i, h := range profile {
				heights[i] = float64(h) / 10
			}
			return heights
		}
	}
	t.Fatalf("way %d is not in the graph", wayID)
	return nil
}

// A bridge of 300 m crosses a valley. The elevation model lacks some places.
func TestBuildLevelsBridgesWithoutMeasurements(t *testing.T) {
	const before, bridge, after, crossing = -7000121, -7000122, -7000123, -7000124
	line := func(id int64, line ...mapPlace) mapWay {
		return mapWay{id: id, columns: map[string]any{"highway": "cycleway"}, line: line}
	}
	deck := line(bridge, mapPlace{0, 0}, mapPlace{100, 0}, mapPlace{200, 0}, mapPlace{300, 0})
	deck.columns["bridge"] = true
	ways := []mapWay{
		line(before, mapPlace{-200, 0}, mapPlace{-100, 0}, mapPlace{0, 0}),
		deck,
		line(after, mapPlace{300, 0}, mapPlace{400, 0}, mapPlace{500, 0}),
		// Passes the eastern end of the bridge.
		line(crossing, mapPlace{299, -100}, mapPlace{300, 0}, mapPlace{301, 100}),
	}
	none := math.NaN()
	for _, tc := range []struct {
		name string
		// from -200 m to 500 m, every 100 m
		ground                [8]float64
		before, bridge, after []float64
	}{
		{
			"the end is at sea level",
			[8]float64{30, 30, 30, 5, 5, 0, 0, 0},
			[]float64{30, 30, 30}, []float64{30, 20, 10, 0}, []float64{0, 0, 0},
		},
		{
			"an end is missing",
			[8]float64{500, 500, 500, 450, 460, none, 490, 490},
			[]float64{500, 500, 500}, []float64{500, 500, 500, 500}, []float64{500, 490, 490},
		},
		{
			"an end and everything beyond are missing",
			[8]float64{500, 500, 500, 450, 460, none, none, none},
			[]float64{500, 500, 500}, []float64{500, 500, 500, 0}, []float64{0, 0, 0},
		},
		{
			"both ends are missing",
			[8]float64{500, 500, none, 450, 460, none, 490, 490},
			[]float64{500, 500, 0}, []float64{0, 450, 460, 0}, []float64{0, 490, 490},
		},
		{
			"a place in between is missing",
			[8]float64{500, 500, 500, none, 460, 530, 530, 530},
			[]float64{500, 500, 500}, []float64{500, 510, 520, 530}, []float64{530, 530, 530},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildTestMap(t, func(p mapPlace) float64 {
				return tc.ground[int(math.Round((p.east+200)/100))]
			}, ways...)
			for id, want := range map[int64][]float64{before: tc.before, bridge: tc.bridge, after: tc.after} {
				got := m.profileOf(t, id)
				if !slices.EqualFunc(got, want, func(a, b float64) bool { return math.Abs(a-b) < 0.2 }) {
					t.Errorf("way %d: heights %v, want %v", id, got, want)
				}
			}
			// The deck must not lift a way that only passes its end.
			flat := tc.ground[5] == tc.ground[6] || math.IsNaN(tc.ground[5]) && math.IsNaN(tc.ground[6])
			r := m.route(t, ProfileConfig{Profile: "hiking"}, mapPlace{299, -90}, mapPlace{301, 90})
			if flat && r.AscentM+r.DescentM > 1 {
				t.Errorf("ascent %.1f m, descent %.1f m past the end of the bridge, want none", r.AscentM, r.DescentM)
			}
		})
	}
}

// A ferry passes an island between two piers. The elevation model may lack a pier.
func TestBuildLevelsFerries(t *testing.T) {
	const before, crossing, after = -7000131, -7000132, -7000133
	line := func(id int64, highway string, line ...mapPlace) mapWay {
		return mapWay{id: id, columns: map[string]any{"highway": highway}, line: line}
	}
	ways := []mapWay{
		line(before, "cycleway", mapPlace{-200, 0}, mapPlace{-100, 0}, mapPlace{0, 0}),
		line(crossing, "ferry", mapPlace{0, 0}, mapPlace{100, 0}, mapPlace{200, 0}, mapPlace{300, 0}),
		line(after, "cycleway", mapPlace{300, 0}, mapPlace{400, 0}, mapPlace{500, 0}),
	}
	none := math.NaN()
	for _, tc := range []struct {
		name string
		// from -200 m to 500 m, every 100 m
		ground                  [8]float64
		before, crossing, after []float64
	}{
		{
			"both piers are measured",
			[8]float64{400, 400, 400, 460, 450, 403, 405, 405},
			[]float64{400, 400, 400}, []float64{400, 401, 402, 403}, []float64{403, 405, 405},
		},
		{
			"a pier is missing",
			[8]float64{400, 400, 400, 460, 450, none, 405, 405},
			[]float64{400, 400, 400}, []float64{400, 400, 400, 400}, []float64{400, 405, 405},
		},
		{
			"a pier at sea level is not missing",
			[8]float64{2, 2, 0, 60, 50, none, 5, 5},
			[]float64{2, 2, 0}, []float64{0, 0, 0, 0}, []float64{0, 5, 5},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildTestMap(t, func(p mapPlace) float64 {
				return tc.ground[int(math.Round((p.east+200)/100))]
			}, ways...)
			for id, want := range map[int64][]float64{before: tc.before, crossing: tc.crossing, after: tc.after} {
				got := m.profileOf(t, id)
				if !slices.EqualFunc(got, want, func(a, b float64) bool { return math.Abs(a-b) < 0.2 }) {
					t.Errorf("way %d: heights %v, want %v", id, got, want)
				}
			}
		})
	}
}

// usedWays returns the ways of a route by their id.
func (m testMap) usedWays(r *RouteResult) map[int64]bool {
	used := map[int64]bool{}
	for _, h := range r.EdgeHandles {
		used[m.router.Reader().EdgeOSMID(h)] = true
	}
	return used
}

func TestBuildKeepsTheCyclingRules(t *testing.T) {
	bike := ProfileConfig{Profile: "trekking"}
	const direct, around = -7000111, -7000112
	start, end := mapPlace{-500, 0}, mapPlace{900, 0}
	ends := []mapWay{
		{id: -7000113, columns: map[string]any{"highway": "cycleway"}, line: []mapPlace{{-600, 0}, {0, 0}}},
		{id: -7000114, columns: map[string]any{"highway": "cycleway"}, line: []mapPlace{{400, 0}, {1000, 0}}},
	}
	detour := mapWay{id: around, columns: map[string]any{"highway": "cycleway"}, line: []mapPlace{{0, 0}, {0, 60}, {400, 60}, {400, 0}}}
	for name, columns := range map[string]map[string]any{
		"a cycle path alongside has to be used": {"highway": "residential", "surface": "asphalt", "bicycle": "use_sidepath"},
		"cyclists have to dismount":             {"highway": "cycleway", "bicycle": "dismount"},
	} {
		t.Run(name, func(t *testing.T) {
			way := mapWay{id: direct, columns: columns, line: []mapPlace{{0, 0}, {400, 0}}}
			m := buildTestMap(t, nil, append(ends, way, detour)...)
			if used := m.usedWays(m.route(t, bike, start, end)); used[direct] || !used[around] {
				t.Errorf("bike uses %v, want the cycle path %d", used, around)
			}
			if used := m.usedWays(m.route(t, ProfileConfig{Profile: "hiking"}, start, end)); !used[direct] {
				t.Errorf("walker uses %v, want the direct way %d", used, direct)
			}
			// Without another way the bike still gets through.
			m = buildTestMap(t, nil, append(ends, way)...)
			if used := m.usedWays(m.route(t, bike, start, end)); !used[direct] {
				t.Errorf("bike uses %v, want the direct way %d", used, direct)
			}
		})
	}
}

// Against a one-way path, walkers may go and bikes only where it is released.
func TestBuildKeepsBothDirectionsOfOnewayPaths(t *testing.T) {
	const passage = -7000121
	east, west := mapPlace{500, 0}, mapPlace{-500, 0}
	for _, highway := range []string{"path", "footway", "bridleway", "pedestrian", "track"} {
		for _, released := range []bool{false, true} {
			m := buildTestMap(t, nil,
				mapWay{id: -7000122, columns: map[string]any{"highway": "path"}, line: []mapPlace{{-600, 0}, {-200, 0}}},
				mapWay{id: -7000123, columns: map[string]any{"highway": "path"}, line: []mapPlace{{200, 0}, {600, 0}}},
				mapWay{id: passage, columns: map[string]any{
					"highway": highway, "oneway": true, "oneway_bicycle": !released,
				}, line: []mapPlace{{-200, 0}, {200, 0}}},
			)
			for _, tc := range []struct {
				profile  string
				from, to mapPlace
				want     bool
			}{
				{"hiking", west, east, true}, {"hiking", east, west, true},
				{"trekking", west, east, true}, {"trekking", east, west, released},
			} {
				_, err := m.tryRoute(t, ProfileConfig{Profile: tc.profile}, tc.from, tc.to)
				if got := err == nil; got != tc.want {
					t.Errorf("one-way %s, released for bikes %v: %s from %v to %v = %v (%v), want %v",
						highway, released, tc.profile, tc.from, tc.to, got, err, tc.want)
				}
			}
		}
	}
}

// Only ways of a route for mountain bikes get the mark, and only when route and
// member come from the same source.
func TestBuildMarksMountainBikeRoutes(t *testing.T) {
	seed, ctx := testdb.Open(t), context.Background()
	const mtb, bicycle, foreign = -7000131, -7000132, -7000133
	for id, route := range map[int64][3]string{
		mtb: {"mtb", "west", "west"}, bicycle: {"bicycle", "west", "west"}, foreign: {"mtb", "west", "east"},
	} {
		if _, err := seed.Exec(ctx, `
			INSERT INTO osm_routes (osm_id, name, route, source_region, geom)
			VALUES ($1, 'Test route', $2, $3, ST_GeomFromText('MULTILINESTRING((-120.51 -46.5, -120.49 -46.5))', 4326))`,
			id, route[0], route[1]); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.Exec(ctx, `INSERT INTO osm_route_members (route_osm_id, way_osm_id, source_region) VALUES ($1, $1, $2)`,
			id, route[2]); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ids := []int64{mtb, bicycle, foreign}
		_, _ = seed.Exec(ctx, `DELETE FROM osm_route_members WHERE route_osm_id = ANY($1)`, ids)
		_, _ = seed.Exec(ctx, `DELETE FROM osm_routes WHERE osm_id = ANY($1)`, ids)
	})
	path := map[string]any{"highway": "path"}
	m := buildTestMap(t, nil,
		mapWay{id: mtb, columns: path, line: []mapPlace{{0, 0}, {100, 0}}},
		mapWay{id: bicycle, columns: path, line: []mapPlace{{100, 0}, {200, 0}}},
		mapWay{id: foreign, columns: path, line: []mapPlace{{200, 0}, {300, 0}}},
	)
	for e := range m.EdgeCount {
		id := m.OSMIDPool[m.EdgeOSMIdx[e]]
		if got := graph.DecodeIsMtbRoute(m.EdgeTags1[e]); got != (id == mtb) {
			t.Errorf("way %d: mountain bike route = %v", id, got)
		}
	}
}
