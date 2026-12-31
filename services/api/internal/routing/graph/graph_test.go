package graph

import "testing"

func TestEdgeOSMID(t *testing.T) {
	g := BuildFromWays([]RawWay{
		{OSMID: 71, Coords: []Coord{{Lat: -27.4, Lon: -112.001}, {Lat: -27.4, Lon: -112.0}}, Tags: RawTags{Highway: "path", Oneway: true}},
		{OSMID: 72, Coords: []Coord{{Lat: -27.4, Lon: -112.0}, {Lat: -27.4, Lon: -111.999}}, Tags: RawTags{Highway: "path", Oneway: true}},
	}, nil)
	if g.EdgeCount != 2 {
		t.Fatalf("edges = %d, want 2", g.EdgeCount)
	}
	seen := map[int64]bool{}
	for e := range g.EdgeCount {
		seen[g.EdgeOSMID(e)] = true
	}
	if !seen[71] || !seen[72] || len(seen) != 2 {
		t.Errorf("ways of the edges = %v, want 71 and 72", seen)
	}

	g.EdgeOSMIdx, g.OSMIDPool = nil, nil
	if got := g.EdgeOSMID(0); got != 0 {
		t.Errorf("way of an edge in a graph without way IDs = %d, want 0", got)
	}
}
