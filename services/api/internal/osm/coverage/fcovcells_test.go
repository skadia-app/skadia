package coverage

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/paulmach/orb"
	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// testCells returns a grid with cells of n values in patches, as rasterised
// areas give them.
func testCells(rows, cols, n int) []uint8 {
	rng := rand.New(rand.NewPCG(1, uint64(n)))
	cells := make([]uint8, rows*cols)
	for range rows * cols / 40 {
		v := uint8(rng.IntN(n) * 255 / max(1, n-1))
		row, col := rng.IntN(rows), rng.IntN(cols)
		for r := row; r < min(rows, row+7); r++ {
			for c := col; c < min(cols, col+9); c++ {
				cells[r*cols+c] = v
			}
		}
	}
	return cells
}

func TestGridCellsRoundTrip(t *testing.T) {
	blockWith := func(n int) []uint8 {
		cells := make([]uint8, blockCells)
		for i := range cells {
			cells[i] = uint8(i % n)
		}
		return cells
	}
	for name, grid := range map[string]struct {
		rows, cols int
		cells      []uint8
		maxBytes   int
	}{
		"constant":             {100, 80, bytes.Repeat([]byte{9}, 8000), fcovPrefixSize},
		"one cell":             {1, 1, []uint8{255}, fcovPrefixSize},
		"2 values":             {16, 16, blockWith(2), 4 + 4 + 2 + 32},
		"3 values":             {16, 16, blockWith(3), 4 + 4 + 4 + 64},
		"5 values":             {16, 16, blockWith(5), 4 + 4 + 16 + 128},
		"16 values":            {16, 16, blockWith(16), 4 + 4 + 16 + 128},
		"17 values":            {16, 16, blockWith(17), 4 + 4 + 256},
		"256 values":           {16, 16, blockWith(256), 4 + 4 + 256},
		"partial blocks":       {101, 83, testCells(101, 83, 4), 101 * 83},
		"many values":          {130, 47, testCells(130, 47, 200), 130*47*2 + 200},
		"empty":                {0, 0, nil, fcovPrefixSize},
		"constant blocks only": {16, 32, slices.Concat(bytes.Repeat(slices.Concat(bytes.Repeat([]byte{1}, 16), bytes.Repeat([]byte{2}, 16)), 16)), 4 + 8},
	} {
		t.Run(name, func(t *testing.T) {
			payload := encodeGridCells(grid.rows, grid.cols, grid.cells)
			if len(payload) > grid.maxBytes {
				t.Errorf("payload takes %d bytes, want at most %d", len(payload), grid.maxBytes)
			}
			h := FCOVHeader{Version: fcovVersion, Rows: uint32(grid.rows), Cols: uint32(grid.cols)}
			c, err := newGridCells(h, payload)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(c.decode(), grid.cells) {
				t.Error("decoded cells differ")
			}
		})
	}
}

// writeRawFCOV writes a file as earlier releases did, one byte per cell.
func writeRawFCOV(t *testing.T, path string, h FCOVHeader, cells []uint8) {
	t.Helper()
	h.Version = fcovVersionRaw
	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, &h); err != nil {
		t.Fatal(err)
	}
	buf.Write(cells)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Files of earlier releases stay readable and give the same results as the
// files written today.
func TestDiskCoverageReaderReadsBothVersions(t *testing.T) {
	core := orb.Bound{Min: orb.Point{8, 47}, Max: orb.Point{9, 48}}
	g := NewGrid(core, 500)
	copy(g.Data, testCells(g.Rows, g.Cols, 5))
	h := fcovHeaderFromGrid(g)

	oldDir, newDir := t.TempDir(), t.TempDir()
	for _, layer := range slices.Concat(allVisLayers, internalTrafficLayers) {
		writeRawFCOV(t, filepath.Join(oldDir, layer, "47_8.bin"), h, g.Data)
		if err := WriteFCOV(filepath.Join(newDir, layer, "47_8.bin"), h, g.Data); err != nil {
			t.Fatal(err)
		}
	}
	oldReader, _ := NewDiskCoverageReader(oldDir, 16)
	defer oldReader.Close()
	newReader, _ := NewDiskCoverageReader(newDir, 16)
	defer newReader.Close()

	tile := graphpkg.TileIDFromCoord(47.5, 8.5)
	oldGrid, err := oldReader.LoadLayer(LayerForest, tile)
	if err != nil {
		t.Fatal(err)
	}
	newGrid, err := newReader.LoadLayer(LayerForest, tile)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(oldGrid.cells.decode(), g.Data) || !slices.Equal(newGrid.cells.decode(), g.Data) {
		t.Fatal("cells differ from the written grid")
	}
	for i := range 50 {
		d := float64(i) / 60
		line := orb.LineString{{8.01 + d, 47.02}, {8.05 + d, 47.5}, {8.02 + d, 47.97}}
		if a, b := oldReader.SampleWay(line), newReader.SampleWay(line); a != b {
			t.Fatalf("line %d: %+v from the old file, %+v from the new one", i, a, b)
		}
	}
}

// Damaged files are refused when they are opened; reading a cell must never
// leave the mapping.
func TestNewGridCellsRejectsDamagedFiles(t *testing.T) {
	const rows, cols = 40, 40
	h := FCOVHeader{Version: fcovVersion, Rows: rows, Cols: cols}
	valid := encodeGridCells(rows, cols, testCells(rows, cols, 5))
	if _, err := newGridCells(h, valid); err != nil {
		t.Fatal(err)
	}
	changed := func(i int, v byte) []byte {
		p := slices.Clone(valid)
		p[i] = v
		return p
	}
	raw := h
	raw.Version = fcovVersionRaw
	huge := h
	huge.Rows, huge.Cols = 1<<15, 1<<13+1
	for name, c := range map[string]struct {
		h       FCOVHeader
		payload []byte
	}{
		"no payload":       {h, nil},
		"unknown encoding": {h, changed(0, 7)},
		"no block table":   {h, valid[:10]},
		"cut block data":   {h, valid[:len(valid)-1]},
		"unknown kind":     {h, changed(fcovPrefixSize, 7)},
		"offset outside":   {h, changed(fcovPrefixSize+3, 0xFF)},
		"huge grid":        {huge, []byte{encodingConstant, 1, 0, 0}},
		"cut old file":     {raw, make([]byte, rows*cols-1)},
	} {
		if _, err := newGridCells(c.h, c.payload); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A grid as the coverage build produces it: large areas of one value with
// irregular borders.
func TestGridCellsCompressAreas(t *testing.T) {
	const side = 1200
	cells := make([]uint8, side*side)
	for row := range side {
		for col := range side {
			wave := 60 * math.Sin(float64(row)/37) * math.Cos(float64(col)/53)
			cells[row*side+col] = uint8((float64(row)+wave)/200) * 40
		}
	}
	if size, limit := len(encodeGridCells(side, side, cells)), side*side*15/100; size > limit {
		t.Errorf("grid takes %d bytes, want at most %d", size, limit)
	}
}

func TestWriteFCOVRejectsWrongCellCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "47_8.bin")
	if err := WriteFCOV(path, FCOVHeader{Magic: fcovMagic, Rows: 4, Cols: 4}, make([]uint8, 15)); err == nil {
		t.Fatal("want an error for 15 cells in a grid of 4 × 4")
	}
}
