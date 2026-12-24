package routing

import (
	"slices"
	"testing"
)

func TestPathTo(t *testing.T) {
	state := newSparseRouterState(8)
	for node, parent := range map[uint64]uint64{
		1: noParent, 0: 1, 3: 0, // a path from its start
		4: 5, 5: 6, 6: 5, // leads into a circle
		7: 99, // its parent is unknown
	} {
		state.nodes[node] = nodeState{Parent: parent}
	}
	for name, c := range map[string]struct {
		dst, from uint64
		want      []uint64
	}{
		"from the start":          {3, noParent, []uint64{1, 0, 3}},
		"from a node on the path": {3, 0, []uint64{0, 3}},
		"the start itself":        {1, noParent, []uint64{1}},
		"from a node beside it":   {3, 4, nil},
		"into a circle":           {4, noParent, nil},
		"with an unknown parent":  {7, noParent, nil},
		"to a node never reached": {8, noParent, nil},
	} {
		if got := state.pathTo(c.dst, c.from); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}
