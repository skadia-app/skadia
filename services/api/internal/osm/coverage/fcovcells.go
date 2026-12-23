package coverage

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The grid of an FCOV file.
//
// Version 1 stores one byte per cell. Version 2 starts with four bytes, the
// encoding and, for encodingConstant, the value of every cell; the other two
// are zero. With encodingBlocks a table with one entry per block of
// blockSide × blockSide cells follows, then the data of the blocks. A block
// of one value needs only its table entry, a block of up to 16 values a
// palette and 1, 2 or 4 bits per cell.
//
// Coverage grids are piecewise constant, so this takes a small part of
// version 1. Every cell can still be read from the mapped file on its own,
// without unpacking the grid into memory first.
const (
	encodingConstant = 0
	encodingBlocks   = 1

	blockSide  = 16
	blockCells = blockSide * blockSide

	// fcovPrefixSize is the size of the version 2 fields before the table.
	fcovPrefixSize = 4
	// maxGridCells bounds the grid a header may claim, far above real ones.
	// It also keeps every block offset within the 29 bits of a table entry.
	maxGridCells = 1 << 28
)

// A table entry holds the block kind in its lowest three bits. Above them
// lies the value of the block (blockConstant) or the offset of its data
// behind the table.
const (
	blockConstant = 0
	blockRaw      = 4 // one byte per cell
	// 1, 2 and 3 are palettes with 1, 2 and 4 bits per cell.

	blockKindBits = 3
	blockKindMask = 1<<blockKindBits - 1
)

// paletteBits returns the bits per cell of a palette kind.
func paletteBits(kind uint32) int { return 1 << (kind - 1) }

// blockDataSize returns the size of the data of a block, false for an
// unknown kind.
func blockDataSize(kind uint32) (int, bool) {
	switch {
	case kind == blockConstant:
		return 0, true
	case kind < blockRaw:
		bits := paletteBits(kind)
		return 1<<bits + blockCells*bits/8, true
	case kind == blockRaw:
		return blockCells, true
	}
	return 0, false
}

// gridCells reads the cells of an FCOV file from its contents.
type gridCells struct {
	rows, cols int
	raw        []byte // version 1: all cells, nil otherwise
	table      []byte // encodingBlocks: the block table, nil otherwise
	blocks     []byte // data of the blocks behind the table
	blockCols  int
	value      uint8 // encodingConstant
}

func checkGridSize(h FCOVHeader) error {
	// An empty side must not let the other one through.
	if max(1, uint64(h.Rows))*max(1, uint64(h.Cols)) > maxGridCells {
		return fmt.Errorf("fcov: implausible grid of %d × %d cells", h.Rows, h.Cols)
	}
	return nil
}

// newGridCells checks payload, the bytes behind the header, so that at never
// reads outside of it.
func newGridCells(h FCOVHeader, payload []byte) (*gridCells, error) {
	if err := checkGridSize(h); err != nil {
		return nil, err
	}
	c := &gridCells{rows: int(h.Rows), cols: int(h.Cols)}
	if h.Version == fcovVersionRaw {
		if size := c.rows * c.cols; len(payload) < size {
			return nil, fmt.Errorf("fcov: truncated file: have %d data bytes, need %d", len(payload), size)
		}
		c.raw = payload[:c.rows*c.cols]
		return c, nil
	}

	if len(payload) < fcovPrefixSize {
		return nil, errors.New("fcov: truncated file: no grid")
	}
	encoding := payload[0]
	c.value = payload[1]
	payload = payload[fcovPrefixSize:]
	switch encoding {
	case encodingConstant:
		return c, nil
	case encodingBlocks:
	default:
		return nil, fmt.Errorf("fcov: unknown grid encoding %d", encoding)
	}
	blockRows := blocksFor(c.rows)
	c.blockCols = blocksFor(c.cols)
	tableSize := 4 * blockRows * c.blockCols
	if len(payload) < tableSize {
		return nil, fmt.Errorf("fcov: truncated file: have %d bytes, need %d for the block table", len(payload), tableSize)
	}
	c.table, c.blocks = payload[:tableSize], payload[tableSize:]
	for i := 0; i < tableSize; i += 4 {
		entry := binary.LittleEndian.Uint32(c.table[i:])
		size, ok := blockDataSize(entry & blockKindMask)
		if !ok {
			return nil, fmt.Errorf("fcov: block %d has unknown kind %d", i/4, entry&blockKindMask)
		}
		if size > 0 && int(entry>>blockKindBits)+size > len(c.blocks) {
			return nil, fmt.Errorf("fcov: truncated file: block %d lies outside of the data", i/4)
		}
	}
	return c, nil
}

func blocksFor(cells int) int { return (cells + blockSide - 1) / blockSide }

// at returns the value of a cell; row and col must lie in the grid.
func (c *gridCells) at(row, col int) uint8 {
	if c.raw != nil {
		return c.raw[row*c.cols+col]
	}
	if c.table == nil {
		return c.value
	}
	entry := binary.LittleEndian.Uint32(c.table[4*(row/blockSide*c.blockCols+col/blockSide):])
	kind := entry & blockKindMask
	if kind == blockConstant {
		return uint8(entry >> blockKindBits)
	}
	data := c.blocks[entry>>blockKindBits:]
	i := row%blockSide*blockSide + col%blockSide
	if kind == blockRaw {
		return data[i]
	}
	bits := paletteBits(kind)
	packed := data[1<<bits+i*bits/8] >> (i * bits % 8)
	return data[packed&(1<<bits-1)]
}

// decode returns all cells, row by row.
func (c *gridCells) decode() []uint8 {
	out := make([]uint8, 0, c.rows*c.cols)
	for row := range c.rows {
		for col := range c.cols {
			out = append(out, c.at(row, col))
		}
	}
	return out
}

// encodeGridCells returns the version 2 payload of a grid.
func encodeGridCells(rows, cols int, cells []uint8) []byte {
	blockCols := blocksFor(cols)
	table := make([]byte, 4*blocksFor(rows)*blockCols)
	var blocks []byte
	constant := true
	var block [blockCells]uint8
	for i := 0; i < len(table); i += 4 {
		readBlock(&block, rows, cols, cells, i/4/blockCols*blockSide, i/4%blockCols*blockSide)
		offset := uint32(len(blocks))
		kind, value := uint32(0), uint8(0)
		kind, value, blocks = appendBlock(blocks, &block)
		if kind == blockConstant {
			offset = uint32(value)
		}
		if kind != blockConstant || value != cells[0] {
			constant = false
		}
		binary.LittleEndian.PutUint32(table[i:], offset<<blockKindBits|kind)
	}
	if constant && len(cells) > 0 {
		return []byte{encodingConstant, cells[0], 0, 0}
	}
	out := make([]byte, 0, fcovPrefixSize+len(table)+len(blocks))
	out = append(out, encodingBlocks, 0, 0, 0)
	out = append(out, table...)
	return append(out, blocks...)
}

// readBlock copies the block whose first cell is (row, col). Its cells
// outside of the grid repeat the first cell, so they add no value.
func readBlock(block *[blockCells]uint8, rows, cols int, cells []uint8, row, col int) {
	first := cells[row*cols+col]
	width := min(blockSide, cols-col)
	for r := range blockSide {
		line := block[r*blockSide : (r+1)*blockSide]
		n := 0
		if row+r < rows {
			start := (row+r)*cols + col
			n = copy(line, cells[start:start+width])
		}
		for ; n < blockSide; n++ {
			line[n] = first
		}
	}
}

// appendBlock appends the data of a block and returns its kind, and its
// value if it has only one.
func appendBlock(dst []byte, block *[blockCells]uint8) (kind uint32, value uint8, out []byte) {
	const maxPalette = 16
	var palette [maxPalette]uint8
	var index [256]uint8 // position in the palette + 1
	n := 0
	for _, v := range block {
		if index[v] != 0 {
			continue
		}
		if n == maxPalette {
			return blockRaw, 0, append(dst, block[:]...)
		}
		palette[n] = v
		n++
		index[v] = uint8(n)
	}
	switch {
	case n == 1:
		return blockConstant, palette[0], dst
	case n == 2:
		kind = 1
	case n <= 4:
		kind = 2
	default:
		kind = 3
	}
	bits := paletteBits(kind)
	dst = append(dst, palette[:1<<bits]...)
	for i := 0; i < blockCells; i += 8 / bits {
		var packed uint8
		for j := range 8 / bits {
			packed |= (index[block[i+j]] - 1) << (j * bits)
		}
		dst = append(dst, packed)
	}
	return kind, 0, dst
}
