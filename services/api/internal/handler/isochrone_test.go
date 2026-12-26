package handler

import (
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"

	"github.com/skadia-app/skadia/services/api/internal/routing"
)

func TestPOIUsesDisplayedBand(t *testing.T) {
	var nodes []routing.ReachableNode
	for i := range 20 {
		for j := range 20 {
			if i < 4 || j < 4 {
				nodes = append(nodes, routing.ReachableNode{Lat: float64(j), Lon: float64(i), States: []routing.NodePareto{{Cost: 1}}})
			}
		}
	}
	bands, ring := isochroneBands(nodes, []int{20, 10}, 2)
	if len(bands) != 2 || ring == nil || planar.RingContains(ring, orb.Point{10, 10}) || !planar.RingContains(ring, orb.Point{1, 1}) {
		t.Fatalf("POI ring does not follow the concave band")
	}
}
