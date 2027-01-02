package osm

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// place is a place in metres east and north of the start of its scene.
type place struct{ east, north float64 }

type sceneWay struct {
	tags string // as in an OPL file
	line []place
}

// trip is a route of a scene and the places it has to pass or to avoid. Without
// any, there must be no route.
type trip struct {
	profile      string
	from, to     place
	over, around place
}

// scene is a small map of its own, with what the router has to make of it.
type scene struct {
	name         string
	ways         []sceneWay
	routes       []string // tags of route relations over the first way
	trips        []trip
	ignoringBans []trip
	check        func(t *testing.T, tags1, tags2 uint64) // of the first way
}

var (
	west, east = place{0, 0}, place{1000, 0}
	// Every direct way has a detour that is about 120 m longer. Both bend here,
	// because a route leaves out points on a straight line.
	direct, aside, far = place{500, -10}, place{500, 70}, place{500, 410}
)

// directOrAround is a map with a way from west to east and a detour on a cycle
// path, which everybody may use.
func directOrAround(tags string) []sceneWay {
	return []sceneWay{
		{tags, []place{{300, 0}, direct, {700, 0}}},
		{"highway=cycleway", []place{west, {300, 0}, {300, 60}, aside, {700, 60}, {700, 0}, east}},
	}
}

// twoBanks is a map with a ferry that is the only link between west and east.
func twoBanks(tags string) []sceneWay {
	return []sceneWay{
		{"route=ferry," + tags, []place{{300, 0}, direct, {700, 0}}},
		{"highway=cycleway", []place{west, {300, 0}}},
		{"highway=cycleway", []place{{700, 0}, east}},
	}
}

func importScenes() []scene {
	mtbRoute := func(t *testing.T, tags1, _ uint64) {
		if !graph.DecodeIsMtbRoute(tags1) {
			t.Error("the way is not marked as a mountain bike route")
		}
	}
	ring := []place{{400, 0}, {500, -60}, {600, 0}, {500, 60}, {400, 0}}
	return []scene{
		{
			name: "roundabout",
			ways: []sceneWay{
				{"highway=tertiary,junction=roundabout", ring},
				{"highway=tertiary", []place{west, {400, 0}}},
				{"highway=tertiary", []place{{600, 0}, east}},
			},
			trips: []trip{
				{"trekking", west, east, place{500, -60}, place{500, 60}},
				{"trekking", east, west, place{500, 60}, place{500, -60}},
			},
		},
		{
			name: "one-way via ferrata",
			ways: directOrAround("highway=via_ferrata,via_ferrata_scale=1,oneway=true"),
			check: func(t *testing.T, tags1, _ uint64) {
				if !graph.DecodeOneway(tags1) {
					t.Error("the via ferrata is open in both directions")
				}
			},
		},
		{
			name: "viaduct",
			ways: []sceneWay{
				{"highway=cycleway,bridge=viaduct", []place{{300, 0}, {700, 0}}},
				{"highway=cycleway", []place{west, {300, 0}}},
				{"highway=cycleway", []place{{700, 0}, east}},
			},
			check: func(t *testing.T, tags1, _ uint64) {
				if !graph.DecodeBool(tags1, 38) {
					t.Error("the viaduct is no bridge")
				}
			},
		},
		{
			// The detour is three times as long.
			name: "road for motor traffic only",
			ways: []sceneWay{
				{"highway=tertiary,surface=asphalt,motorroad=yes,sidewalk=both,bicycle=yes,foot=yes", []place{{300, 0}, direct, {700, 0}}},
				{"highway=cycleway", []place{west, {300, 0}, {300, 400}, far, {700, 400}, {700, 0}, east}},
			},
			trips: []trip{
				{"trekking", west, east, far, direct},
				{"hiking", west, east, far, direct},
			},
		},
		{
			name:         "closed to vehicles",
			ignoringBans: []trip{{"trekking", west, east, direct, aside}},
			ways:         directOrAround("highway=track,tracktype=grade1,vehicle=no,motor_vehicle=no,lit=no,horse=no,check_date=2024-01-02"),
			trips: []trip{
				{"trekking", west, east, aside, direct},
				{"hiking", west, east, direct, aside},
			},
		},
		{
			name:         "explicit bicycle ban on a private path",
			ways:         directOrAround("highway=cycleway,vehicle=private,bicycle=no"),
			ignoringBans: []trip{{"trekking", west, east, aside, direct}},
		},
		{
			name:         "motor road marked as a path",
			ways:         directOrAround("highway=cycleway,motorroad=yes,bicycle=no"),
			ignoringBans: []trip{{"trekking", west, east, aside, direct}},
		},
		{
			name:         "one-way path with a ban",
			ways:         directOrAround("highway=cycleway,oneway=-1,access=no,foot=yes"),
			ignoringBans: []trip{{"trekking", west, east, aside, direct}, {"trekking", east, west, direct, aside}},
		},
		{
			name:  "closed to vehicles but not to bikes",
			ways:  directOrAround("highway=track,tracktype=grade1,vehicle=no,bicycle=yes"),
			trips: []trip{{"trekking", west, east, direct, aside}},
		},
		{
			name: "one-way for bikes only",
			ways: directOrAround("highway=cycleway,oneway:bicycle=yes"),
			trips: []trip{
				{"trekking", west, east, direct, aside},
				{"trekking", east, west, aside, direct},
				{"hiking", east, west, direct, aside},
			},
		},
		{
			name: "one-way for mountain bikes",
			ways: directOrAround("highway=path,oneway:mtb=yes"),
			trips: []trip{
				{"mtb", west, east, direct, aside},
				{"mtb", east, west, aside, direct},
				{"hiking", east, west, direct, aside},
			},
		},
		{
			name: "one-way street with mountain bikes the other way",
			ways: directOrAround("highway=residential,surface=asphalt,oneway=yes,oneway:mtb=-1"),
			trips: []trip{
				{"trekking", west, east, direct, aside},
				{"trekking", east, west, aside, direct},
			},
		},
		{
			name: "one-way for walkers",
			ways: directOrAround("highway=path,oneway:foot=reverse"),
			trips: []trip{
				{"hiking", west, east, aside, direct},
				{"hiking", east, west, direct, aside},
			},
		},
		{
			name: "bike trail against the walkers",
			ways: directOrAround("highway=path,bicycle=designated,oneway:bicycle=yes,oneway:foot=-1"),
			trips: []trip{
				{"mtb", west, east, direct, aside},
				{"mtb", east, west, aside, direct},
				{"hiking", east, west, aside, direct},
			},
		},
		{
			name: "one-way street with bikes both ways",
			ways: directOrAround("highway=residential,surface=asphalt,oneway=yes,oneway:bicycle=no"),
			trips: []trip{
				{"trekking", west, east, direct, aside},
				{"trekking", east, west, direct, aside},
			},
		},
		{
			name: "one-way street with bikes the other way",
			ways: directOrAround("highway=residential,surface=asphalt,oneway=yes,oneway:bicycle=-1"),
			trips: []trip{
				{"trekking", west, east, aside, direct},
				{"trekking", east, west, direct, aside},
			},
		},
		{
			name: "one-way ferry",
			ways: twoBanks("oneway=yes"),
			trips: []trip{
				{"trekking", west, east, direct, aside},
				{profile: "trekking", from: east, to: west},
				{"hiking", west, east, direct, aside},
				{profile: "hiking", from: east, to: west},
			},
		},
		{
			name: "one-way ferry against the line",
			ways: twoBanks("oneway=-1,oneway:bicycle=no"),
			trips: []trip{
				{profile: "trekking", from: west, to: east},
				{"trekking", east, west, direct, aside},
				{profile: "hiking", from: west, to: east},
			},
		},
		{
			name: "ferry closed to vehicles",
			ways: twoBanks("vehicle=no"),
			trips: []trip{
				{profile: "trekking", from: west, to: east},
				{"hiking", west, east, direct, aside},
				{"hiking", east, west, direct, aside},
			},
		},
		{
			name:  "ferry closed to vehicles but not to bikes",
			ways:  twoBanks("vehicle=no,bicycle=yes"),
			trips: []trip{{"trekking", east, west, direct, aside}},
		},
		{
			name:  "ferry for bikes that are pushed aboard",
			ways:  twoBanks("bicycle=dismount"),
			trips: []trip{{"trekking", west, east, direct, aside}, {"hiking", west, east, direct, aside}},
		},
		{
			name:  "motorway on a ferry",
			ways:  twoBanks("highway=motorway"),
			trips: []trip{{profile: "trekking", from: west, to: east}, {profile: "hiking", from: west, to: east}},
		},
		{
			name: "square",
			ways: []sceneWay{
				{"highway=pedestrian,area=yes", []place{{400, 0}, {400, 100}, {600, 100}, {600, 0}, {400, 0}}},
				{"highway=living_street", []place{west, {400, 0}}},
				{"highway=living_street", []place{{600, 100}, {1000, 100}}},
			},
			trips: []trip{{"hiking", west, place{1000, 100}, place{600, 100}, place{500, 500}}},
		},
		{
			name:   "nameless mountain bike route",
			ways:   directOrAround("highway=path"),
			routes: []string{"route=mtb"},
			check:  mtbRoute,
		},
		{
			name:   "nameless cycle route",
			ways:   directOrAround("highway=track"),
			routes: []string{"route=bicycle,network=rcn"},
			check: func(t *testing.T, _, tags2 uint64) {
				if !graph.DecodeIsCycleroute(tags2) {
					t.Error("the way is not marked as a cycle route")
				}
			},
		},
		{name: "trail for mountain bikes", ways: directOrAround("highway=path,mtb=designated"), check: mtbRoute},
		{name: "trail built for mountain bikes", ways: directOrAround("highway=path,mtb:scale:imba=2"), check: mtbRoute},
	}
}

// at places the scenes below each other in the open ocean, 1 km apart.
func (p place) at(scene int) (lat, lng float64) {
	const midLat, midLng = 1.0, 1.0
	return midLat + (p.north+1000*float64(scene))/111_195, midLng + p.east/(111_195*math.Cos(midLat*math.Pi/180))
}

// mapFile writes the scenes as OPL. Way ids are 1000*(scene+1) and up.
func mapFile(scenes []scene) string {
	type node struct {
		scene int
		place
	}
	nodes := map[node]int{}
	var ways, relations strings.Builder
	for i, s := range scenes {
		first := 1000 * (i + 1)
		for k, w := range s.ways {
			refs := make([]string, len(w.line))
			for j, p := range w.line {
				key := node{i, p}
				if nodes[key] == 0 {
					nodes[key] = len(nodes) + 1
				}
				refs[j] = fmt.Sprintf("n%d", nodes[key])
			}
			fmt.Fprintf(&ways, "w%d v1 T%s N%s\n", first+k, w.tags, strings.Join(refs, ","))
		}
		for k, tags := range s.routes {
			fmt.Fprintf(&relations, "r%d v1 Ttype=route,%s Mw%d@\n", first+k, tags, first)
		}
	}
	var file strings.Builder
	for _, n := range slices.SortedFunc(maps.Keys(nodes), func(a, b node) int { return cmp.Compare(nodes[a], nodes[b]) }) {
		lat, lng := n.at(n.scene)
		fmt.Fprintf(&file, "n%d v1 T x%.7f y%.7f\n", nodes[n], lng, lat)
	}
	return file.String() + ways.String() + relations.String()
}

// The import, the build of the routing graph and the router have to agree on
// what the tags of the map mean.
func TestRoutingFollowsImportedTags(t *testing.T) {
	osmtest.RequireTools(t, "osmium", "osm2pgsql")
	if _, err := routing.LoadBuiltinProfiles("../../../../config/badrouter"); err != nil {
		t.Fatal(err)
	}
	dsn := installation.DSN(t)
	login, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	pool, _ := bindMaps(t, login, 4)
	ctx := dbaccount.System(t.Context(), dbaccount.Maps)
	scenes, dir := importScenes(), t.TempDir()
	noException := func(t *testing.T, word, _ uint64) {
		t.Helper()
		if graph.DecodePlainBan(word) {
			t.Error("unsafe path marked as eligible")
		}
	}
	for _, tag := range []string{"military=danger_area", "construction=yes", "hazard=rockfall", "abandoned=yes", "ladder=yes", "tunnel=yes", "motor_vehicle=private", "bicycle:conditional=yes", "unknown_key=yes", "surface=unknown", "note=closure", "horse=private", "bridge=yes", "access=customers", "access=destination", "foot=customers", "foot=destination"} {
		scenes = append(scenes, scene{name: tag, check: noException, ways: directOrAround("highway=track,tracktype=grade1,bicycle=no," + tag), ignoringBans: []trip{{"trekking", west, east, aside, direct}}})
	}
	for _, tag := range []string{"access=no", "access=no,name=Closed", "bicycle=no,foot=no", "vehicle=no,foot=private"} {
		scenes = append(scenes, scene{name: tag, ways: directOrAround("highway=track,tracktype=grade1," + tag), ignoringBans: []trip{{"trekking", west, east, aside, direct}}})
	}
	p := Pipeline{Pool: pool, DataDir: dir, DBURL: dsn}
	cfg := PipelineConfig{Categories: CategoryIDs(), LocalPBFOnly: true, SourcePath: writeExtractSource(t, dir, "scenes", mapFile(scenes))}
	if err := p.RunPerRegionErr(ctx, Region{ID: "sample", Label: "Sample", Continent: "test"}, cfg, &phaseRecorder{}); err != nil {
		t.Fatal(err)
	}
	if err := p.RunEnrichmentAndSplittingErr(ctx, "sample", EnrichmentOptions{NoGlobalFallback: true}, &phaseRecorder{}); err != nil {
		t.Fatal(err)
	}

	g, err := graph.Build(ctx, pool, "", &[4]float64{0.5, 0.5, 1.5, 1.5}, flatGround{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	router := routing.NewUnifiedRouter(&routing.SingleGraphReader{G: g}, 1, 1, nil)
	for i, s := range scenes {
		t.Run(s.name, func(t *testing.T) {
			if s.check != nil {
				edge := uint32(0)
				for edge < g.EdgeCount && g.EdgeOSMID(edge) != int64(1000*(i+1)) {
					edge++
				}
				if edge == g.EdgeCount {
					t.Fatal("the way is missing")
				}
				s.check(t, g.EdgeTags1[edge], g.EdgeTags2[edge])
			}
			for _, trip := range s.trips {
				trip.run(t, router, i, false)
			}
			for _, trip := range s.ignoringBans {
				trip.run(t, router, i, true)
			}
		})
	}
}

func (tr trip) run(t *testing.T, router *routing.UnifiedRouter, scene int, ignorePathBans bool) {
	t.Helper()
	cfg, err := routing.RouteCosts(routing.ProfileConfig{Profile: tr.profile}, ignorePathBans)
	if err != nil {
		t.Fatal(err)
	}
	var req routing.RouteRequest
	req.FromLat, req.FromLon = tr.from.at(scene)
	req.ToLat, req.ToLon = tr.to.at(scene)
	result, err := router.Route(t.Context(), req, cfg)
	if tr.over == (place{}) {
		if !errors.Is(err, routing.ErrNoRoute) {
			t.Errorf("%s from %v to %v: a route or another error: %v", tr.profile, tr.from, tr.to, err)
		}
		return
	}
	if err != nil {
		t.Errorf("%s from %v to %v: %v", tr.profile, tr.from, tr.to, err)
		return
	}
	if ignorePathBans {
		got := *result.IgnoredPathBansM(cfg)
		if tr.over == direct && math.Abs(got-400) > 2 || tr.over != direct && got != 0 {
			t.Errorf("ignored bans for %.1f m on route over %v", got, tr.over)
		}
	}
	passes := func(p place) bool {
		lat, lng := p.at(scene)
		return slices.ContainsFunc(result.Coordinates, func(c routing.LatLonEle) bool {
			return math.Abs(c.Lon-lng) < 1e-5 && math.Abs(c.Lat-lat) < 1e-5
		})
	}
	if !passes(tr.over) || passes(tr.around) {
		t.Errorf("%s from %v to %v does not lead over %v", tr.profile, tr.from, tr.to, tr.over)
	}
}

// flatGround is an elevation model without any slope.
type flatGround struct{}

func (flatGround) ElevationAt(_, _ float64) int32 { return 5000 }
func (flatGround) ElevationBatch(lats, _ []int32) []int32 {
	out := make([]int32, len(lats))
	for i := range out {
		out[i] = 5000
	}
	return out
}
func (flatGround) Close() {}
