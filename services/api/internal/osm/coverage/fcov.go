package coverage

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

const (
	fcovHeaderSize = 32
	// fcovVersionRaw files hold one byte per cell. They are still read.
	fcovVersionRaw = 1
	// fcovVersion is the version WriteFCOV writes (see fcovcells.go).
	fcovVersion = 2
)

var fcovMagic = [4]byte{'F', 'C', 'O', 'V'}

// FCOVHeader is the 32-byte fixed header for FCOV binary files.
type FCOVHeader struct {
	Magic   [4]byte
	Version uint16
	ResM    uint16
	Rows    uint32
	Cols    uint32
	MinLat  float32
	MinLon  float32
	MaxLat  float32
	MaxLon  float32
}

// WriteFCOV writes a grid, given row by row, to path in the current version of
// the format, whatever version h names. Creates parent directories.
//
// The file is written to a temporary file in the target directory and renamed
// over path: readers that mapped the old file keep a valid mapping of the old
// contents, and a stopped write never leaves a truncated file at path.
func WriteFCOV(path string, h FCOVHeader, data []uint8) error {
	if err := checkGridSize(h); err != nil {
		return err
	}
	if len(data) != int(h.Rows)*int(h.Cols) {
		return fmt.Errorf("fcov: %d cells for a grid of %d × %d", len(data), h.Rows, h.Cols)
	}
	h.Version = fcovVersion
	payload := encodeGridCells(int(h.Rows), int(h.Cols), data)

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()

	if err := binary.Write(f, binary.LittleEndian, &h); err != nil {
		return fmt.Errorf("fcov: write header: %w", err)
	}
	if _, err := f.Write(payload); err != nil {
		return fmt.Errorf("fcov: write data: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("fcov: sync: %w", err)
	}
	if err := f.Chmod(0644); err != nil {
		return fmt.Errorf("fcov: chmod: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("fcov: close: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("fcov: rename: %w", err)
	}
	ok = true
	return nil
}

// ReadFCOV reads the header and all cells, row by row, from path (regular
// file I/O, no mmap).
func ReadFCOV(path string) (FCOVHeader, []uint8, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return FCOVHeader{}, nil, err
	}
	h, cells, err := parseFCOV(contents)
	if err != nil {
		return FCOVHeader{}, nil, err
	}
	return h, cells.decode(), nil
}

// parseFCOV checks the contents of an FCOV file. The cells refer to them.
func parseFCOV(contents []byte) (FCOVHeader, *gridCells, error) {
	if len(contents) < fcovHeaderSize {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: file too small: %d bytes", len(contents))
	}
	var h FCOVHeader
	h.Magic = [4]byte(contents[0:4])
	h.Version = binary.LittleEndian.Uint16(contents[4:6])
	h.ResM = binary.LittleEndian.Uint16(contents[6:8])
	h.Rows = binary.LittleEndian.Uint32(contents[8:12])
	h.Cols = binary.LittleEndian.Uint32(contents[12:16])
	h.MinLat = math.Float32frombits(binary.LittleEndian.Uint32(contents[16:20]))
	h.MinLon = math.Float32frombits(binary.LittleEndian.Uint32(contents[20:24]))
	h.MaxLat = math.Float32frombits(binary.LittleEndian.Uint32(contents[24:28]))
	h.MaxLon = math.Float32frombits(binary.LittleEndian.Uint32(contents[28:32]))
	if h.Magic != fcovMagic {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: invalid magic %q", h.Magic)
	}
	if h.Version != fcovVersion && h.Version != fcovVersionRaw {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: unsupported version %d", h.Version)
	}
	cells, err := newGridCells(h, contents[fcovHeaderSize:])
	if err != nil {
		return FCOVHeader{}, nil, err
	}
	return h, cells, nil
}

// mmapFCOVFromRoot opens relPath inside root (kernel-confined via os.Root) and
// maps the FCOV file. The cells are readable until cleanup is called.
func mmapFCOVFromRoot(root *os.Root, relPath string) (h FCOVHeader, cells *gridCells, cleanup func(), err error) {
	f, err := root.Open(relPath)
	if err != nil {
		return FCOVHeader{}, nil, nil, err
	}
	return mmapFCOVFile(f, relPath)
}

func mmapFCOVFile(f *os.File, label string) (FCOVHeader, *gridCells, func(), error) {
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return FCOVHeader{}, nil, nil, err
	}

	fullData, err := syscall.Mmap(int(f.Fd()), 0, int(info.Size()),
		syscall.PROT_READ, syscall.MAP_SHARED)
	// The mapping stays valid after the file is closed: no descriptor is
	// held for the lifetime of the mapping (readers keep many mappings, and
	// retired ones for a while).
	f.Close()
	if err != nil {
		return FCOVHeader{}, nil, nil, fmt.Errorf("fcov: mmap %s: %w", label, err)
	}

	cleanup := func() {
		// Munmap only fails for an invalid mapping; cleanup has no error path.
		_ = syscall.Munmap(fullData)
	}

	h, cells, err := parseFCOV(fullData)
	if err != nil {
		cleanup()
		return FCOVHeader{}, nil, nil, err
	}
	return h, cells, cleanup, nil
}
