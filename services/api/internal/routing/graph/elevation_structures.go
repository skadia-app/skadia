package graph

import (
	"cmp"
	"log/slog"
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/dem"
)

// structureLink connects two nodes of a bridge, tunnel or ferry, seen from one of them.
type structureLink struct {
	from, to uint32
	dist     uint32 // centimeters
}

// isStructure reports whether an edge lies on a bridge or in a tunnel, where
// the terrain model shows the valley below or the mountain above, or is a ferry,
// where it shows islands and bridges on the line.
func isStructure(tags1 uint64) bool {
	return DecodeBool(tags1, 38) || DecodeBool(tags1, 39) || IsFerry(tags1)
}

// levelStructures replaces the terrain heights on bridges, in tunnels and on
// ferries by a straight line between their ends. Several connected parts, also
// branching ones, count as one structure.
//
// The terrain is right where a structure meets another way or ends. Steps do
// not count: they lead from the ground to a deck above it. An end outside
// loaded, the area whose ways are in the graph (nil = all), does not count
// either: the structure may go on there. Nor does an end without a measurement
// (dem.NoData). A ferry floats on the terrain: every measured place where it
// begins, ends or meets another one counts. A structure without any known end keeps its heights.
func levelStructures(g *Graph, loaded *[4]float64) {
	ground, links := structureLinks(g)
	if len(links) == 0 {
		return
	}
	isOutside := func(n uint32) bool {
		if loaded == nil {
			return false
		}
		lat, lon := float64(g.NodeLat[n])/1e7, float64(g.NodeLon[n])/1e7
		return lat < loaded[0] || lon < loaded[1] || lat > loaded[2] || lon > loaded[3]
	}
	heights := structureHeights(g, ground, isOutside, links)
	moved := 0
	for n, height := range heights {
		// An end in a gap of the elevation data stays in it. Otherwise, the
		// other ways there would climb to the structure and down again.
		if ground[n] == groundInGap || g.NodeEle[n] == height {
			continue
		}
		g.NodeEle[n] = height
		moved++
	}
	if len(g.EdgeElevProf) > 0 {
		levelStructureProfiles(g, heights)
	}
	slog.Info("leveled bridges, tunnels and ferries", "nodes", moved)
}

// groundContact tells what a node has to do with the ground.
type groundContact uint8

const (
	offGround   groundContact = iota // only structures and steps meet here
	onGround                         // another way passes, too
	groundInGap                      // like onGround, but without a measurement here or next to it on those ways
)

// structureLinks returns the links of all structures, sorted and in both
// directions, and for each node whether a structure may meet the ground there.
func structureLinks(g *Graph) (ground []groundContact, links []structureLink) {
	ground = make([]groundContact, g.NodeCount)
	touch := func(n uint32, next int32) {
		if g.NodeEle[n] != dem.NoData || next != dem.NoData {
			ground[n] = onGround
		} else if ground[n] == offGround {
			ground[n] = groundInGap
		}
	}
	for from := range g.NodeCount {
		for ei := g.Offsets[from]; ei < g.Offsets[from+1]; ei++ {
			to := g.Targets[ei]
			switch {
			case isStructure(g.EdgeTags1[ei]):
				links = append(links, structureLink{from, to, g.EdgeDist[ei]}, structureLink{to, from, g.EdgeDist[ei]})
				if IsFerry(g.EdgeTags1[ei]) {
					for _, pier := range []uint32{from, to} {
						if g.NodeEle[pier] != dem.NoData {
							ground[pier] = onGround
						}
					}
				}
			case DecodeHighway(g.EdgeTags1[ei]) != HighwaySteps:
				afterFrom, beforeTo := g.NodeEle[to], g.NodeEle[from]
				if len(g.EdgeElevProf) > 0 {
					if profile := g.EdgeElevProf[g.EdgeElevOff[ei]:g.EdgeElevOff[ei+1]]; len(profile) >= 2 {
						afterFrom, beforeTo = profile[1], profile[len(profile)-2]
					}
				}
				touch(from, afterFrom)
				touch(to, beforeTo)
			}
		}
	}
	// A one-way street has one edge, others have two: keep one link per pair
	// of nodes, the shortest.
	slices.SortFunc(links, func(a, b structureLink) int {
		return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to), cmp.Compare(a.dist, b.dist))
	})
	links = slices.CompactFunc(links, func(a, b structureLink) bool { return a.from == b.from && a.to == b.to })
	return ground, links
}

// structureHeights returns the height of every node on a structure with at
// least one known end.
func structureHeights(g *Graph, ground []groundContact, isOutside func(uint32) bool, links []structureLink) map[uint32]int32 {
	first := make(map[uint32]int) // node → index of its first link
	for i, l := range links {
		if i == 0 || links[i-1].from != l.from {
			first[l.from] = i
		}
	}
	linksOf := func(n uint32) []structureLink {
		i := first[n]
		j := i
		for j < len(links) && links[j].from == n {
			j++
		}
		return links[i:j]
	}

	all := make(map[uint32]int32, len(first))
	seen := make(map[uint32]bool, len(first))
	for _, l := range links {
		if seen[l.from] {
			continue
		}
		seen[l.from] = true
		structure := []uint32{l.from}
		heights := make(map[uint32]float64) // of the anchors
		for i := 0; i < len(structure); i++ {
			n := structure[i]
			next := linksOf(n)
			isEnd := ground[n] != offGround || len(next) == 1 && !isOutside(n)
			if isEnd && g.NodeEle[n] != dem.NoData {
				heights[n] = float64(g.NodeEle[n])
			}
			for _, l := range next {
				if !seen[l.to] {
					seen[l.to] = true
					structure = append(structure, l.to)
				}
			}
		}
		if len(heights) == 0 {
			continue // nothing to go by
		}
		interpolateHeights(heights, structure, linksOf)
		for _, n := range structure {
			all[n] = int32(math.Round(heights[n]))
		}
	}
	return all
}

// structureChain is an unbranched part of a structure between two knots:
// places with a known height, branches and loose ends.
type structureChain struct {
	from, to uint32
	inner    []uint32
	at       []float64 // distance of each inner node from the start
	length   float64
}

// interpolateHeights adds the height of every node of a structure to heights,
// which holds those of its anchors. Along a chain the height changes evenly. A
// branch gets the mean of the next knots, weighted by proximity, so that the
// heights change evenly through it as well.
func interpolateHeights(heights map[uint32]float64, structure []uint32, linksOf func(uint32) []structureLink) {
	isKnot := func(n uint32) bool {
		_, known := heights[n]
		return known || len(linksOf(n)) != 2
	}
	var anchorSum float64
	anchors := len(heights)
	var branches []uint32
	chains := make(map[uint32][]structureChain)
	for _, n := range structure {
		if !isKnot(n) {
			continue
		}
		if h, known := heights[n]; known {
			anchorSum += h
		} else {
			branches = append(branches, n)
		}
		for _, l := range linksOf(n) {
			chains[n] = append(chains[n], followChain(l, isKnot, linksOf))
		}
	}
	for _, n := range branches {
		heights[n] = anchorSum / float64(anchors)
	}

	const (
		precisionDm = 1e-7
		maxSweeps   = 50_000
	)
	for range maxSweeps {
		var change float64
		for _, n := range branches {
			var sum, weights float64
			for _, c := range chains[n] {
				if c.to != n { // a loop back to the branch says nothing about its height
					sum += heights[c.to] / c.length
					weights += 1 / c.length
				}
			}
			if weights == 0 {
				continue
			}
			change = max(change, math.Abs(sum/weights-heights[n]))
			heights[n] = sum / weights
		}
		if change < precisionDm {
			break
		}
	}
	for _, knot := range structure {
		for _, c := range chains[knot] {
			for i, n := range c.inner {
				heights[n] = heights[c.from] + (heights[c.to]-heights[c.from])*c.at[i]/c.length
			}
		}
	}
}

// followChain walks from a knot over its link l to the next knot.
func followChain(l structureLink, isKnot func(uint32) bool, linksOf func(uint32) []structureLink) structureChain {
	c := structureChain{from: l.from, length: float64(max(1, l.dist))}
	for !isKnot(l.to) {
		c.inner = append(c.inner, l.to)
		c.at = append(c.at, c.length)
		next := linksOf(l.to)
		back := l.from
		if l = next[0]; l.to == back {
			l = next[1]
		}
		c.length += float64(max(1, l.dist))
	}
	c.to = l.to
	return c
}

// levelStructureProfiles draws the profile of every structure edge as a line
// between the given heights of its nodes. At these nodes, all profiles take the
// height stored for the node. It needs the profile points at the unsimplified
// geometry.
func levelStructureProfiles(g *Graph, heights map[uint32]int32) {
	cosLat := math.Cos((g.BBox[0] + g.BBox[2]) / 2 * math.Pi / 180)
	for from := range g.NodeCount {
		for ei := g.Offsets[from]; ei < g.Offsets[from+1]; ei++ {
			start, end := g.EdgeElevOff[ei], g.EdgeElevOff[ei+1]
			if end-start < 2 {
				continue
			}
			to := g.Targets[ei]
			fromHeight, fromKnown := heights[from]
			toHeight, toKnown := heights[to]
			profile := g.EdgeElevProf[start:end]
			if isStructure(g.EdgeTags1[ei]) && fromKnown && toKnown {
				lats, lons := g.EdgeGeomLat[start:end], g.EdgeGeomLon[start:end]
				at := make([]int, len(profile)) // centimeters from the start
				for i := 1; i < len(at); i++ {
					at[i] = at[i-1] + equirectDistCm(lats[i-1], lons[i-1], lats[i], lons[i], cosLat)
				}
				low, rise := float64(fromHeight), float64(toHeight-fromHeight)
				for i := range profile {
					profile[i] = int32(math.Round(low + rise*float64(at[i])/float64(max(1, at[len(at)-1]))))
				}
			}
			if fromKnown {
				profile[0] = g.NodeEle[from]
			}
			if toKnown {
				profile[len(profile)-1] = g.NodeEle[to]
			}
		}
	}
}
