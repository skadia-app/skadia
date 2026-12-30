package coverage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The value grids of these tests have two blocks per side over tile 47_8.
const valueGridSide = 2 * blockSide

var valueGridHeader = FCOVHeader{
	Magic: fcovMagic, Version: fcovVersion, ResM: 100, Rows: valueGridSide, Cols: valueGridSide,
	MinLat: 47, MinLon: 8, MaxLat: 48, MaxLon: 9,
}

// valueGridPoint returns the centre of a cell of the value grid.
func valueGridPoint(row, col int) (lat, lon float64) {
	return 47 + (float64(row)+0.5)/valueGridSide, 8 + (float64(col)+0.5)/valueGridSide
}

func valueGridFile(dir, layer string) string {
	return filepath.Join(dir, layer, "47_8.bin")
}

// blockKindAt returns the kind of the block that holds a cell, -1 for a grid
// without a block table.
func blockKindAt(c *gridCells, row, col int) int {
	if c.table == nil {
		return -1
	}
	entry := binary.LittleEndian.Uint32(c.table[4*(row/blockSide*c.blockCols+col/blockSide):])
	return int(entry & blockKindMask)
}

// ValueAt answers with the cell value or with the reason why there is none,
// in every form a file stores a cell in. SamplePointByLayer keeps its answer:
// the cell value as read, and 0 for 255.
func TestValueAtInEveryCellEncoding(t *testing.T) {
	const row, col = 3, 4 // the cell asked for, in the first block
	type grid struct {
		cells   []uint8
		oldFile bool
		// stored reports whether the file holds the cell in the form the case is about.
		stored func(c *gridCells) bool
	}
	filled := func(v uint8) []uint8 { return bytes.Repeat([]byte{v}, valueGridSide*valueGridSide) }
	// A grid whose last block has two values, so that the grid as a whole
	// has several.
	mixed := func() []uint8 {
		cells := filled(0)
		for i := range blockSide {
			cells[(blockSide+i)*valueGridSide+blockSide+i] = 1
		}
		return cells
	}
	firstBlock := func(cells []uint8, value func(r, c int) uint8) []uint8 {
		for r := range blockSide {
			for c := range blockSide {
				cells[r*valueGridSide+c] = value(r, c)
			}
		}
		return cells
	}
	blockKind := func(want func(kind int) bool) func(c *gridCells) bool {
		return func(c *gridCells) bool { return want(blockKindAt(c, row, col)) }
	}
	grids := map[string]func(v uint8) grid{
		"one byte per cell, earlier format": func(v uint8) grid {
			cells := mixed()
			cells[row*valueGridSide+col] = v
			return grid{cells: cells, oldFile: true, stored: func(c *gridCells) bool { return c.raw != nil }}
		},
		"one value in the grid": func(v uint8) grid {
			return grid{cells: filled(v), stored: func(c *gridCells) bool { return c.raw == nil && c.table == nil }}
		},
		"one value in the block": func(v uint8) grid {
			cells := firstBlock(mixed(), func(int, int) uint8 { return v })
			return grid{cells: cells, stored: blockKind(func(kind int) bool { return kind == blockConstant })}
		},
		"block with a palette": func(v uint8) grid {
			cells := firstBlock(mixed(), func(r, c int) uint8 { return uint8((r + c) % 3 * 100) })
			cells[row*valueGridSide+col] = v
			return grid{cells: cells, stored: blockKind(func(kind int) bool { return kind >= 1 && kind < blockRaw })}
		},
		"block with one byte per cell": func(v uint8) grid {
			cells := firstBlock(mixed(), func(r, c int) uint8 { return uint8(10 + (r*blockSide+c)%20) })
			cells[row*valueGridSide+col] = v
			return grid{cells: cells, stored: blockKind(func(kind int) bool { return kind == blockRaw })}
		},
	}
	values := []struct {
		layer   string
		v       uint8
		inRange bool
	}{
		{LayerForest, 0, true}, {LayerForest, 1, true}, {LayerForest, 2, false}, {LayerForest, 255, false},
		{LayerProtected, 0, true}, {LayerProtected, 1, true}, {LayerProtected, 2, true}, {LayerProtected, 3, true},
		{LayerProtected, 4, false}, {LayerProtected, 255, false},
	}
	ctx := context.Background()
	lat, lon := valueGridPoint(row, col)
	for name, build := range grids {
		t.Run(name, func(t *testing.T) {
			for _, val := range values {
				g := build(val.v)
				dir := t.TempDir()
				if g.oldFile {
					writeRawFCOV(t, valueGridFile(dir, val.layer), valueGridHeader, g.cells)
				} else if err := WriteFCOV(valueGridFile(dir, val.layer), valueGridHeader, g.cells); err != nil {
					t.Fatal(err)
				}
				w := NewReloadable(dir, 16)
				defer w.Close()
				m, err := w.LoadLayer(val.layer, graphpkg.TileIDFromCoord(lat, lon))
				if err != nil {
					t.Fatal(err)
				}
				if !g.stored(m.cells) {
					t.Fatalf("%s %d: the file does not hold the cell in the form of this case (block kind %d)",
						val.layer, val.v, blockKindAt(m.cells, row, col))
				}

				got, err := w.ValueAt(val.layer, lat, lon)
				switch {
				case val.inRange && (err != nil || got != val.v):
					t.Errorf("ValueAt(%s) on cell value %d = %d, %v, want the value", val.layer, val.v, got, err)
				case !val.inRange && !errors.Is(err, ErrValueOutOfRange):
					t.Errorf("ValueAt(%s) on cell value %d = %d, %v, want ErrValueOutOfRange", val.layer, val.v, got, err)
				}

				want := val.v
				if want == OutOfBounds {
					want = 0
				}
				if got, err := w.SamplePointByLayer(ctx, val.layer, lat, lon); err != nil || got != want {
					t.Errorf("SamplePointByLayer(%s) on cell value %d = %d, %v, want %d", val.layer, val.v, got, err, want)
				}
			}
		})
	}
}

// Where the reader has no value, ValueAt says so and SamplePointByLayer
// answers as before: with an error where it cannot read, and with 0 for a
// point outside of the grid.
func TestValueAtWithoutValue(t *testing.T) {
	ctx := context.Background()
	const lat, lon = 47.75, 8.25
	ones := bytes.Repeat([]byte{1}, valueGridSide*valueGridSide)
	write := func(t *testing.T, dir string, h FCOVHeader, cells []uint8) {
		t.Helper()
		if err := WriteFCOV(valueGridFile(dir, LayerForest), h, cells); err != nil {
			t.Fatal(err)
		}
	}
	// check asks both for the forest value at a point of a new handle on dir.
	check := func(t *testing.T, dir string, lat, lon float64, wantErr error, sampleFails bool) {
		t.Helper()
		w := NewReloadable(dir, 16)
		defer w.Close()
		got, err := w.ValueAt(LayerForest, lat, lon)
		if err == nil || got != 0 || (wantErr != nil && !errors.Is(err, wantErr)) {
			t.Errorf("ValueAt = %d, %v, want no value (%v)", got, err, wantErr)
		}
		got, err = w.SamplePointByLayer(ctx, LayerForest, lat, lon)
		if got != 0 || (err != nil) != sampleFails || (wantErr != nil && sampleFails && !errors.Is(err, wantErr)) {
			t.Errorf("SamplePointByLayer = %d, %v, want 0 and an error: %v", got, err, sampleFails)
		}
	}

	t.Run("no coverage directory", func(t *testing.T) {
		check(t, filepath.Join(t.TempDir(), "coverage"), lat, lon, ErrNotLoaded, true)
	})
	t.Run("no file for the tile", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, valueGridHeader, ones)
		check(t, dir, lat+1, lon, os.ErrNotExist, true)
		// The file of the neighbouring tile is read all the same.
		w := NewReloadable(dir, 16)
		defer w.Close()
		if got, err := w.ValueAt(LayerForest, lat, lon); err != nil || got != 1 {
			t.Errorf("ValueAt in the tile with a file = %d, %v, want 1", got, err)
		}
	})
	t.Run("file the reader refuses", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, valueGridHeader, slices.Concat(ones[:len(ones)-1], []byte{0}))
		path := valueGridFile(dir, LayerForest)
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := func(i int, v byte) []byte {
			c := slices.Clone(contents)
			c[i] = v
			return c
		}
		// fileOf returns a file with another header in front of a payload.
		fileOf := func(h FCOVHeader, payload []byte) []byte {
			var buf bytes.Buffer
			if err := binary.Write(&buf, binary.LittleEndian, &h); err != nil {
				t.Fatal(err)
			}
			buf.Write(payload)
			return buf.Bytes()
		}
		raw, huge := valueGridHeader, valueGridHeader
		raw.Version = fcovVersionRaw
		huge.Rows, huge.Cols = 1<<15, 1<<13+1
		// The last block of the grid is the one with two values.
		const lastBlock = fcovHeaderSize + fcovPrefixSize + 12
		for name, broken := range map[string][]byte{
			"cut":                   contents[:len(contents)-1],
			"empty":                 {},
			"other magic":           changed(0, 'X'),
			"newer format":          changed(4, 99),
			"unknown encoding":      changed(fcovHeaderSize, 7),
			"unknown block":         changed(lastBlock, 7),
			"block table cut":       contents[:fcovHeaderSize+10],
			"block outside of file": changed(lastBlock+3, 0xFF),
			"grid above the limit":  fileOf(huge, []byte{encodingConstant, 1, 0, 0}),
			"first format, cut":     fileOf(raw, ones[:len(ones)-1]),
		} {
			if err := os.WriteFile(path, broken, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Run(name, func(t *testing.T) { check(t, dir, lat, lon, nil, true) })
		}
	})
	t.Run("point outside of the bounds in the header", func(t *testing.T) {
		dir := t.TempDir()
		h := valueGridHeader
		h.MaxLat = 47.5 // the grid covers the southern half of the tile
		write(t, dir, h, ones)
		check(t, dir, lat, lon, ErrOutsideGrid, false)
	})
	t.Run("easternmost longitude", func(t *testing.T) {
		// Longitude 180 is assigned to the tile one row up at the western
		// edge, whose grid does not hold the point.
		dir := t.TempDir()
		h := valueGridHeader
		h.MinLat, h.MaxLat, h.MinLon, h.MaxLon = 48, 49, -180, -179
		if err := WriteFCOV(filepath.Join(dir, LayerForest, "48_-180.bin"), h, ones); err != nil {
			t.Fatal(err)
		}
		check(t, dir, 47.5, 180, ErrOutsideGrid, false)
	})
	t.Run("northernmost latitude", func(t *testing.T) {
		dir := t.TempDir()
		h := valueGridHeader
		h.MinLat, h.MaxLat = 89, 90
		if err := WriteFCOV(filepath.Join(dir, LayerForest, "89_8.bin"), h, ones); err != nil {
			t.Fatal(err)
		}
		check(t, dir, 90, lon, os.ErrNotExist, true)
	})
	t.Run("grid without cells", func(t *testing.T) {
		dir := t.TempDir()
		h := valueGridHeader
		h.Rows, h.Cols = 0, 0
		write(t, dir, h, nil)
		check(t, dir, lat, lon, ErrOutsideGrid, false)
	})
}

// Only forest and protected have a range ValueAt can check.
func TestValueAtKnowsForestAndProtectedOnly(t *testing.T) {
	dir := t.TempDir()
	cells := bytes.Repeat([]byte{1}, valueGridSide*valueGridSide)
	for _, layer := range allVisLayers {
		if err := WriteFCOV(valueGridFile(dir, layer), valueGridHeader, cells); err != nil {
			t.Fatal(err)
		}
	}
	w := NewReloadable(dir, 16)
	defer w.Close()
	lat, lon := valueGridPoint(0, 0)
	for _, layer := range allVisLayers {
		got, err := w.ValueAt(layer, lat, lon)
		if known := layer == LayerForest || layer == LayerProtected; known != (err == nil) || (known && got != 1) {
			t.Errorf("ValueAt(%s) = %d, %v, want a value: %v", layer, got, err, known)
		}
		if got, err := w.SamplePointByLayer(context.Background(), layer, lat, lon); err != nil || got != 1 {
			t.Errorf("SamplePointByLayer(%s) = %d, %v, want 1", layer, got, err)
		}
	}
}

// The ranges ValueAt checks are the values the build writes.
func TestLayerValueRangesMatchTheBuild(t *testing.T) {
	if got := layerMaxValue[LayerForest]; got != forestCell || forestCell != 1 {
		t.Errorf("forest: highest value %d, the build writes %d, want 1 for both", got, forestCell)
	}
	var classes []uint8
	for _, pc := range protectedClasses {
		classes = append(classes, pc.val)
	}
	slices.Sort(classes)
	if !slices.Equal(classes, []uint8{1, 2, 3}) || layerMaxValue[LayerProtected] != 3 {
		t.Errorf("protected: the build writes the classes %v and ValueAt accepts up to %d, want 1 to 3",
			classes, layerMaxValue[LayerProtected])
	}
}
