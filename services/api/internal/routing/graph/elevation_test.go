package graph

import (
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/dem"
)

// structureTestGraph connects nodes on a west-east line, given by their
// distance in meters, with one way per entry of ways. The map data is loaded
// from the first node up to loadedM (0 = all).
func structureTestGraph(elevations []int32, at []float64, ways map[[2]int]RawTags, loadedM float64) {
	coord := func(i int) Coord { return Coord{Lat: 0, Lon: at[i] / 111_195} }
	var raw []RawWay
	id := int64(0)
	for i := range at { // a fixed order gives the nodes their numbers
		for j := range at {
			if tags, ok := ways[[2]int{i, j}]; ok {
				id++
				raw = append(raw, RawWay{OSMID: id, Coords: []Coord{coord(i), coord(j)}, Tags: tags})
			}
		}
	}
	topo := BuildTopology(raw)
	g := BuildCSR(topo)
	for i := range at {
		c := coord(i)
		g.NodeEle[topo.NodeIndex[NewCoordKey(c.Lat, c.Lon)]] = elevations[i]
	}
	var loaded *[4]float64
	if loadedM > 0 {
		loaded = &[4]float64{-1, 0, 1, loadedM / 111_195}
	}
	finishElevations(g, loaded)
	for i := range at {
		c := coord(i)
		elevations[i] = g.NodeEle[topo.NodeIndex[NewCoordKey(c.Lat, c.Lon)]]
	}
}

func TestLevelStructureNodes(t *testing.T) {
	t.Parallel()
	road := RawTags{Highway: "residential"}
	bridge := RawTags{Highway: "residential", Bridge: true}
	oneway := RawTags{Highway: "residential", Bridge: true, Oneway: true}
	tunnel := RawTags{Highway: "residential", Tunnel: true}
	steps := RawTags{Highway: "steps"}
	ferry := RawTags{Highway: "ferry"}
	onewayFerry := RawTags{Highway: "ferry", Oneway: true}
	const none = dem.NoData
	for _, tc := range []struct {
		name    string
		at      []float64
		ele     []int32
		ways    map[[2]int]RawTags
		loadedM float64
		want    []int32
	}{
		{
			name: "several parts form one line by distance, whatever their direction",
			at:   []float64{0, 100, 200, 300, 500, 600},
			ele:  []int32{5000, 5000, 4100, 4000, 4600, 4600},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: oneway, {4, 3}: bridge, {4, 5}: road},
			want: []int32{5000, 5000, 4900, 4800, 4600, 4600},
		},
		{
			name: "a tunnel without a way at its end keeps the end",
			at:   []float64{0, 100, 200, 300},
			ele:  []int32{5000, 5000, 9000, 6000},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: tunnel, {2, 3}: tunnel},
			want: []int32{5000, 5000, 5500, 6000},
		},
		{
			name:    "a tunnel that leaves the loaded area does not climb to the mountain above",
			at:      []float64{0, 100, 200, 300},
			ele:     []int32{5000, 5000, 9000, 9500},
			ways:    map[[2]int]RawTags{{0, 1}: road, {1, 2}: tunnel, {2, 3}: tunnel},
			loadedM: 250,
			want:    []int32{5000, 5000, 5000, 5000},
		},
		{
			name: "a branch evens out between all its ends",
			at:   []float64{0, 100, 200, 300, 500, 600, 260, 350},
			ele:  []int32{5000, 5000, 4100, 4000, 5400, 5400, 4200, 5600},
			ways: map[[2]int]RawTags{
				{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: bridge, {4, 5}: road, {3, 6}: bridge, {6, 7}: bridge,
			},
			// The branch lies 200 m, 200 m and 130 m from its ends.
			want: []int32{5000, 5000, 5187, 5374, 5400, 5400, 5443, 5600},
		},
		{
			name: "a loop on a branch has its height",
			at:   []float64{0, 100, 200, 300, 400, 250, 260},
			ele:  []int32{5000, 5000, 4000, 5200, 5200, 4000, 4100},
			ways: map[[2]int]RawTags{
				{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: road, {2, 5}: bridge, {5, 6}: bridge, {6, 2}: bridge,
			},
			want: []int32{5000, 5000, 5100, 5200, 5200, 5100, 5100},
		},
		{
			name: "a street that joins on a bridge is a place on the ground, steps are not",
			at:   []float64{0, 100, 200, 300, 400, 210, 310},
			ele:  []int32{5000, 5000, 4700, 4000, 5000, 4700, 4000},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: bridge, {2, 5}: road, {3, 6}: steps},
			want: []int32{5000, 5000, 4700, 4850, 5000, 4700, 4000},
		},
		{
			name: "ways without a structure keep the terrain, without a measurement sea level",
			at:   []float64{0, 100, 200, 300},
			ele:  []int32{5000, 4000, none, 5000},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: road, {2, 3}: road},
			want: []int32{5000, 4000, 0, 5000},
		},
		{
			name: "an end at sea level is an end",
			at:   []float64{0, 100, 200, 300, 400},
			ele:  []int32{1000, 1000, 700, 0, 0},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: road},
			want: []int32{1000, 1000, 500, 0, 0},
		},
		{
			name: "an end without a measurement follows the other one",
			at:   []float64{0, 100, 200, 300, 400},
			ele:  []int32{5000, 5000, 4700, none, 4900},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: road},
			want: []int32{5000, 5000, 5000, 5000, 4900},
		},
		{
			name: "an end in a gap of the elevation data does not lift the other ways there",
			at:   []float64{0, 100, 200, 300, 400},
			ele:  []int32{5000, 5000, 4700, none, none},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: road},
			want: []int32{5000, 5000, 5000, 0, 0},
		},
		{
			name: "a loose end without a measurement follows the other one",
			at:   []float64{0, 100, 200, 300},
			ele:  []int32{5000, 5000, 9000, none},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: tunnel, {2, 3}: tunnel},
			want: []int32{5000, 5000, 5000, 5000},
		},
		{
			name: "without a known end the measurements in between stay",
			at:   []float64{0, 100, 200, 300, 400, 500},
			ele:  []int32{none, none, 4700, 4600, none, none},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: bridge, {4, 5}: road},
			want: []int32{0, 0, 4700, 4600, 0, 0},
		},
		{
			name: "a place without a measurement in between is on the line",
			at:   []float64{0, 100, 200, 300, 400},
			ele:  []int32{5000, 5000, none, 5200, 5200},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: road},
			want: []int32{5000, 5000, 5100, 5200, 5200},
		},
		{
			name: "a street that joins without a measurement is on the line",
			at:   []float64{0, 100, 200, 300, 400, 210},
			ele:  []int32{5000, 5000, none, 5200, 5200, 5100},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: road, {2, 5}: road},
			want: []int32{5000, 5000, 5100, 5200, 5200, 5100},
		},
		{
			name: "a branch evens out between its known ends",
			at:   []float64{0, 100, 200, 300, 400, 250, 260},
			ele:  []int32{5000, 5000, 4100, 5200, 5200, none, 5300},
			ways: map[[2]int]RawTags{
				{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: road, {2, 5}: bridge, {5, 6}: road,
			},
			want: []int32{5000, 5000, 5100, 5200, 5200, 5100, 5300},
		},
		{
			name:    "a tunnel that leaves the loaded area has no known end when the other one is missing",
			at:      []float64{0, 100, 200, 300},
			ele:     []int32{5000, none, 9000, 9500},
			ways:    map[[2]int]RawTags{{0, 1}: road, {1, 2}: tunnel, {2, 3}: tunnel},
			loadedM: 250,
			want:    []int32{5000, 0, 9000, 9500},
		},
		{
			name: "a pier without a measurement follows the other shore",
			at:   []float64{0, 100, 1100, 1200},
			ele:  []int32{4000, 4010, none, 4030},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: ferry, {2, 3}: road},
			want: []int32{4000, 4010, 4010, 4030},
		},
		{
			name: "a pier at sea level is a measured one",
			at:   []float64{0, 100, 1100, 1200},
			ele:  []int32{20, 0, none, 30},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: ferry, {2, 3}: road},
			want: []int32{20, 0, 0, 30},
		},
		{
			name: "measured piers and stops keep their heights, in both directions or one",
			at:   []float64{0, 100, 1100, 2100, 2200},
			ele:  []int32{4000, 4010, 4050, 4030, 4040},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: ferry, {2, 3}: onewayFerry, {3, 4}: road},
			want: []int32{4000, 4010, 4050, 4030, 4040},
		},
		{
			name: "a junction of ferries without a measurement is on the line",
			at:   []float64{0, 100, 1100, 2100, 2200},
			ele:  []int32{4000, 4010, none, 4030, 4040},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: ferry, {2, 3}: ferry, {3, 4}: road},
			want: []int32{4000, 4010, 4020, 4030, 4040},
		},
		{
			name: "a pier in a gap of the elevation data does not lift the ways there",
			at:   []float64{0, 100, 1100, 1200},
			ele:  []int32{4000, 4010, none, none},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: ferry, {2, 3}: road},
			want: []int32{4000, 4010, 0, 0},
		},
		{
			name: "a ferry without a measured pier counts as sea level",
			at:   []float64{0, 100, 1100, 1200},
			ele:  []int32{none, none, none, none},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: ferry, {2, 3}: road},
			want: []int32{0, 0, 0, 0},
		},
		{
			name: "a bridge to a measured pier ends there",
			at:   []float64{0, 100, 200, 300, 1300, 1400},
			ele:  []int32{4100, 4100, 3900, 4000, 4000, 4100},
			ways: map[[2]int]RawTags{{0, 1}: road, {1, 2}: bridge, {2, 3}: bridge, {3, 4}: ferry, {4, 5}: road},
			want: []int32{4100, 4100, 4050, 4000, 4000, 4100},
		},
	} {
		structureTestGraph(tc.ele, tc.at, tc.ways, tc.loadedM)
		for i := range tc.want {
			if d := tc.ele[i] - tc.want[i]; d < -1 || d > 1 {
				t.Errorf("%s: heights = %v, want %v", tc.name, tc.ele, tc.want)
				break
			}
		}
	}
}

// The height changes evenly through a tunnel of any number of parts.
func TestLevelLongStructure(t *testing.T) {
	t.Parallel()
	for _, parts := range []int{200, 500} {
		at, ele := make([]float64, parts+3), make([]int32, parts+3)
		ways := map[[2]int]RawTags{{0, 1}: {Highway: "residential"}, {parts + 1, parts + 2}: {Highway: "residential"}}
		for i := range at {
			at[i], ele[i] = float64(20*i), 9000
			if i > 0 && i <= parts {
				ways[[2]int{i, i + 1}] = RawTags{Highway: "residential", Tunnel: true}
			}
		}
		ele[1], ele[parts+1] = 0, 2000
		structureTestGraph(ele, at, ways, 0)
		for i := 1; i <= parts+1; i++ {
			if want := 2000 * float64(i-1) / float64(parts); math.Abs(float64(ele[i])-want) > 2 {
				t.Fatalf("%d parts: height of node %d = %d, want %.0f", parts, i, ele[i], want)
			}
		}
	}
}

// A ring that only steps reach has no known height to start from.
func TestLevelStructureWithoutGround(t *testing.T) {
	t.Parallel()
	bridge := RawTags{Highway: "footway", Bridge: true}
	ele := []int32{100, 200, 300}
	structureTestGraph(ele, []float64{0, 100, 200}, map[[2]int]RawTags{{0, 1}: bridge, {1, 2}: bridge, {2, 0}: bridge}, 0)
	if ele[0] != 100 || ele[1] != 200 || ele[2] != 300 {
		t.Errorf("heights = %v, want them unchanged", ele)
	}
}
