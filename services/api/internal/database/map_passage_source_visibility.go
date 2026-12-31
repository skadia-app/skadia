package database

import (
	"context"
	"fmt"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// A timed chord must pass two independent checks. SQL tests the chord
// itself. Here its original map path must also be present, including any
// additional vertices between the two fixes: a jump can lie between them, and
// saved lines can lag behind a changed track.
func (in mapPassageInput) restrictEdges(ctx context.Context, recording CheckpointRecording, allowed []bool) error {
	points := recording.points
	if len(points) < 2 {
		clear(allowed)
		return nil
	}
	g, err := geo.UnmarshalWKB(in.track)
	if err != nil {
		return err
	}
	full, ok := g.(orb.LineString)
	if !ok {
		return fmt.Errorf("unexpected map track %T", g)
	}
	breaks, err := mapPassageBreaks(ctx, full, in.visible)
	if err != nil {
		return err
	}
	// The track can include positions outside the time window, positions
	// at ambiguous timestamps and sub-second samples. Match in both
	// directions: every possible alignment must stay in one visible run.
	first := make([]int, len(points))
	next := 0
	for i, fix := range points {
		if err := ctx.Err(); err != nil {
			return err
		}
		for next < len(full) && full[next] != (orb.Point{fix.Lng, fix.Lat}) {
			next++
		}
		if next == len(full) {
			clear(allowed)
			return nil
		}
		first[i] = next
		next++
	}
	if breaks == nil {
		return nil
	}
	last := len(full) - 1
	for i := len(points) - 1; i > 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		fix := points[i]
		for full[last] != (orb.Point{fix.Lng, fix.Lat}) {
			last--
		}
		if breaks[first[i-1]] != breaks[last] {
			allowed[fix.Index] = false
		}
		last--
	}
	return nil
}

// Number the connected runs of complete, directed map edges. When only
// some copies of a repeated edge survive, the geometry cannot identify
// their timestamps. Withhold all ambiguous copies. The common unchanged
// track needs neither an edge inventory nor a second copy of the line.
func mapPassageBreaks(ctx context.Context, full orb.LineString, visible []byte) ([]int, error) {
	if visible == nil {
		return nil, nil
	}
	g, err := geo.UnmarshalWKB(visible)
	if err != nil {
		return nil, err
	}
	lines, ok := g.(orb.MultiLineString)
	if !ok {
		return nil, fmt.Errorf("unexpected visible map lines %T", g)
	}
	type edge [2]orb.Point
	count := make(map[edge]int, len(full))
	for i := 1; i < len(full); i++ {
		count[edge{full[i-1], full[i]}]++
	}
	for _, line := range lines {
		for i := 1; i < len(line); i++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			count[edge{line[i-1], line[i]}]--
		}
	}
	breaks := make([]int, len(full))
	for i := 1; i < len(full); i++ {
		breaks[i] = breaks[i-1]
		if count[edge{full[i-1], full[i]}] != 0 {
			breaks[i]++
		}
	}
	return breaks, ctx.Err()
}
