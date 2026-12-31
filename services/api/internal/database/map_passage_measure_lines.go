package database

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var errMapPassageBoundary = errors.New("passage boundaries do not match the visible recording")

// Stream indices include invalid and duplicate rows. Locate the stored edge
// without scanning or copying the part of the recording outside the passage.
func (r CheckpointRecording) mapPassageMark(b CheckpointBoundary) (checkpointMark, bool) {
	right, ok := slices.BinarySearchFunc(r.points, b.RightIndex, func(p checkpointFix, index int) int {
		return cmp.Compare(p.Index, index)
	})
	if !ok || right == 0 || !checkpointFinite(b.Fraction) || b.Fraction < 0 || b.Fraction > 1 {
		return checkpointMark{}, false
	}
	mark := checkpointMark{right: right, fraction: b.Fraction}
	return mark, mark.boundary(r.points) == b
}

func (recording CheckpointRecording) mapPassageBounds(passage CheckpointPassage) (checkpointMark, checkpointMark, error) {
	hits := passage.ControlHits
	if len(hits) < 2 || hits[0].Role != model.CheckpointControlStart || hits[len(hits)-1].Role != model.CheckpointControlFinish {
		return checkpointMark{}, checkpointMark{}, errMapPassageBoundary
	}
	first, last := hits[0].Boundary, hits[len(hits)-1].Boundary
	start, startOK := recording.mapPassageMark(first)
	end, endOK := recording.mapPassageMark(last)
	if !startOK || !endOK || !first.At.Equal(passage.StartedAt) || !last.At.Equal(passage.FinishedAt) || !first.At.Before(last.At) {
		return checkpointMark{}, checkpointMark{}, errMapPassageBoundary
	}
	return start, end, nil
}

// Call only for a passage remeasured on this recording. Check visibility
// on the complete support edges before interpolating either endpoint.
func mapPassageLines(ctx context.Context, recording CheckpointRecording, passage CheckpointPassage, allowEdge func(from, to CheckpointPosition) bool) ([][][2]float64, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if allowEdge == nil {
		return nil, errMapPassageFilter
	}
	start, end, err := recording.mapPassageBounds(passage)
	if err != nil {
		return nil, err
	}

	return recording.visiblePassageLines(ctx, start, end, allowEdge)
}

func (recording CheckpointRecording) visiblePassageLines(ctx context.Context, start, end checkpointMark, allowEdge func(from, to CheckpointPosition) bool) ([][][2]float64, error) {
	var lines [][][2]float64
	var line [][2]float64
	for i := start.right; i <= end.right; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a, b := recording.points[i-1], recording.points[i]
		gap, split := checkpointEdgeBreak(a, b, allowEdge)
		if split && len(line) > 0 {
			lines = append(lines, line)
			line = nil
		}
		if gap {
			if i == start.right || i == end.right {
				return nil, errMapPassageBoundary
			}
			continue
		}
		from, to := checkpointEdgeFractions(i, start, end)
		left, right := mapPassagePoint(a, b, from), mapPassagePoint(a, b, to)
		if left == right {
			continue
		}
		if len(line) == 0 {
			line = append(line, left)
		}
		line = append(line, right)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(line) > 0 {
		lines = append(lines, line)
	}
	return lines, nil
}

// Spherical linear interpolation along the same short arc as circleSpans.
// The common divisor sin(angle) cancels when converting back to angles.
// Work relative to the first meridian to retain the side of the date line.
func mapPassagePoint(a, b checkpointFix, fraction float64) [2]float64 {
	if fraction == 0 || b.meters == 0 {
		return [2]float64{a.Lng, a.Lat}
	}
	if fraction == 1 {
		return [2]float64{b.Lng, b.Lat}
	}
	angle := b.meters / checkpointEarthRadiusM
	u, v := math.Sin((1-fraction)*angle), math.Sin(fraction*angle)
	sa, ca := math.Sincos(checkpointRadians(a.Lat))
	sb, cb := math.Sincos(checkpointRadians(b.Lat))
	sd, cd := math.Sincos(checkpointRadians(b.Lng - a.Lng))
	x, y, z := u*ca+v*cb*cd, v*cb*sd, u*sa+v*sb
	lng := a.Lng + math.Atan2(y, x)*180/math.Pi
	lat := math.Atan2(z, math.Hypot(x, y)) * 180 / math.Pi
	return [2]float64{min(180, max(-180, lng)), lat}
}
