package graph

import (
	"slices"
	"testing"
)

func TestSelectTiles(t *testing.T) {
	a := TileIDFromCoord(46.5, 10.5) // 46_10
	b := TileIDFromCoord(46.5, 11.5) // 46_11
	c := TileIDFromCoord(47.5, 11.5) // 47_11
	far := TileIDFromCoord(52.5, 13.5)
	ids := []uint32{a, b, c, far}
	cellBBox := [4]float64{10, 46, 11, 47} // the whole-degree box of 46_10
	tests := []struct {
		name string
		opts TileBuildOptions
		want []uint32
	}{
		{"no filter", TileBuildOptions{}, ids},
		// The bbox filter is inclusive: a whole-degree box also selects the
		// tiles that only touch it.
		{"bbox touching", TileBuildOptions{FilterBBox: cellBBox}, []uint32{a, b, c}},
		{"cells exact", TileBuildOptions{Cells: []uint32{a}}, []uint32{a}},
		{"cells without data", TileBuildOptions{Cells: []uint32{a, TileIDFromCoord(-30.5, 20.5)}}, []uint32{a}},
		{"empty cell list builds nothing", TileBuildOptions{Cells: []uint32{}}, []uint32{}},
		{"cells and bbox", TileBuildOptions{Cells: []uint32{a, far}, FilterBBox: cellBBox}, []uint32{a}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := selectTiles(ids, tt.opts); !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
