package database

import (
	"slices"
	"strings"
	"testing"
)

func bboxContains(outer, inner [4]float64) bool {
	return outer[0] <= inner[0] && outer[1] <= inner[1] && outer[2] >= inner[2] && outer[3] >= inner[3]
}

// wantCovered fails unless every box of in lies within a box of out.
func wantCovered(t *testing.T, in, out [][4]float64) {
	t.Helper()
	for _, b := range in {
		if !slices.ContainsFunc(out, func(o [4]float64) bool { return bboxContains(o, b) }) {
			t.Fatalf("box %v lies in no box of %v", b, out)
		}
	}
}

// gridBoxes returns n small boxes on a grid of 0.5° steps from (lon, lat).
func gridBoxes(n int, lon, lat float64) [][4]float64 {
	out := make([][4]float64, 0, n)
	for i := range n {
		x, y := lon+float64(i%20)*0.5, lat+float64(i/20)*0.5
		out = append(out, [4]float64{x, y, x + 0.25, y + 0.25})
	}
	return out
}

func TestBoundBBoxes_WithinTheLimitUnchanged(t *testing.T) {
	in := gridBoxes(maxBBoxFilterBoxes, 5, 45)
	if got := boundBBoxes(in, maxBBoxFilterBoxes); !slices.Equal(got, in) {
		t.Fatalf("got %v, want the input", got)
	}
	if got := boundBBoxes(nil, maxBBoxFilterBoxes); got != nil {
		t.Fatalf("nil input: %v", got)
	}
}

// Above the limit the boxes merge down to it and the result still covers
// every input box.
func TestBoundBBoxes_MergesDownToTheLimitAndCoversEveryBox(t *testing.T) {
	for _, n := range []int{maxBBoxFilterBoxes + 1, 200, 1000} {
		in := gridBoxes(n, -10, 30)
		got := boundBBoxes(in, maxBBoxFilterBoxes)
		if len(got) != maxBBoxFilterBoxes {
			t.Fatalf("n=%d: %d boxes, want %d", n, len(got), maxBBoxFilterBoxes)
		}
		wantCovered(t, in, got)
	}
}

// Boxes close to each other merge first: two distant clusters bounded to two
// boxes give one envelope per cluster, not one over both.
func TestBoundBBoxes_MergesNearBoxesFirst(t *testing.T) {
	west := gridBoxes(10, 5, 45)
	east := gridBoxes(10, 100, 10)
	in := append(slices.Clone(west), east...)
	got := boundBBoxes(in, 2)
	want := [][4]float64{{5, 45, 9.75, 45.25}, {100, 10, 104.75, 10.25}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Contained and overlapping boxes merge before separate ones.
	in = [][4]float64{{0, 0, 10, 10}, {50, 50, 51, 51}, {2, 2, 3, 3}, {9, 9, 11, 11}}
	got = boundBBoxes(in, 2)
	if want := [][4]float64{{0, 0, 11, 11}, {50, 50, 51, 51}}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := boundBBoxes(in, 0); len(got) != 1 || got[0] != [4]float64{0, 0, 51, 51} {
		t.Fatalf("limit 0: %v", got)
	}
}

// The clause holds at most maxBBoxFilterBoxes boxes (four arguments each).
func TestBBoxActivityClause_BoundsTheBoxes(t *testing.T) {
	clause, args := bboxActivityClause(gridBoxes(300, 0, 0), 2)
	if len(args) != 4*maxBBoxFilterBoxes {
		t.Fatalf("%d arguments, want %d", len(args), 4*maxBBoxFilterBoxes)
	}
	// Each box's envelope appears twice: for the track and the start point.
	if n := strings.Count(clause, "ST_MakeEnvelope"); n != 2*maxBBoxFilterBoxes {
		t.Fatalf("%d envelopes in the clause, want %d", n, 2*maxBBoxFilterBoxes)
	}
}
