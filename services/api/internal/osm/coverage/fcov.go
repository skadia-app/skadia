package coverage

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

const (
	fcovHeaderSize = 32
	fcovVersion    = 1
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

// WriteFCOV writes header + data to path. Creates parent directories.
//
// The file is written to a temporary file in the target directory and renamed
// over path: readers that mapped the old file keep a valid mapping of the old
// contents, and a stopped write never leaves a truncated file at path.
func WriteFCOV(path string, h FCOVHeader, data []uint8) error {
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
	if _, err := f.Write(data); err != nil {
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

// ReadFCOV reads header + data from path (regular file I/O, no mmap).
func ReadFCOV(path string) (FCOVHeader, []uint8, error) {
	f, err := os.Open(path)
	if err != nil {
		return FCOVHeader{}, nil, err
	}
	defer f.Close()

	var h FCOVHeader
	if err := binary.Read(f, binary.LittleEndian, &h); err != nil {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: read header: %w", err)
	}
	if h.Magic != fcovMagic {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: invalid magic %q", h.Magic)
	}
	if h.Version != fcovVersion {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: unsupported version %d", h.Version)
	}

	size := int(h.Rows) * int(h.Cols)
	info, statErr := f.Stat()
	if statErr != nil {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: stat: %w", statErr)
	}
	fileDataSize := info.Size() - fcovHeaderSize
	if int64(size) > fileDataSize {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: header claims %d bytes but file has %d data bytes", size, fileDataSize)
	}
	data := make([]uint8, size)
	if _, err := io.ReadFull(f, data); err != nil {
		return FCOVHeader{}, nil, fmt.Errorf("fcov: read data: %w", err)
	}
	return h, data, nil
}

// MmapFCOV opens a FCOV file and returns the header, grid data slice, and a
// cleanup function. Call cleanup() when done (munmap + close).
func MmapFCOV(path string) (FCOVHeader, []byte, func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return FCOVHeader{}, nil, nil, err
	}
	return mmapFCOVFile(f, path)
}

// MmapFCOVFromRoot opens relPath inside root (kernel-confined via os.Root) and
// mmaps the FCOV file.
func MmapFCOVFromRoot(root *os.Root, relPath string) (FCOVHeader, []byte, func(), error) {
	f, err := root.Open(relPath)
	if err != nil {
		return FCOVHeader{}, nil, nil, err
	}
	return mmapFCOVFile(f, relPath)
}

func mmapFCOVFile(f *os.File, label string) (FCOVHeader, []byte, func(), error) {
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

	if len(fullData) < fcovHeaderSize {
		cleanup()
		return FCOVHeader{}, nil, nil, fmt.Errorf("fcov: file too small: %d bytes", len(fullData))
	}

	var h FCOVHeader
	h.Magic = [4]byte(fullData[0:4])
	h.Version = binary.LittleEndian.Uint16(fullData[4:6])
	h.ResM = binary.LittleEndian.Uint16(fullData[6:8])
	h.Rows = binary.LittleEndian.Uint32(fullData[8:12])
	h.Cols = binary.LittleEndian.Uint32(fullData[12:16])
	h.MinLat = math.Float32frombits(binary.LittleEndian.Uint32(fullData[16:20]))
	h.MinLon = math.Float32frombits(binary.LittleEndian.Uint32(fullData[20:24]))
	h.MaxLat = math.Float32frombits(binary.LittleEndian.Uint32(fullData[24:28]))
	h.MaxLon = math.Float32frombits(binary.LittleEndian.Uint32(fullData[28:32]))

	if h.Magic != fcovMagic {
		cleanup()
		return FCOVHeader{}, nil, nil, fmt.Errorf("fcov: invalid magic %q", h.Magic)
	}
	if h.Version != fcovVersion {
		cleanup()
		return FCOVHeader{}, nil, nil, fmt.Errorf("fcov: unsupported version %d", h.Version)
	}

	expectedSize := fcovHeaderSize + int(h.Rows)*int(h.Cols)
	if len(fullData) < expectedSize {
		cleanup()
		return FCOVHeader{}, nil, nil, fmt.Errorf("fcov: truncated file: have %d bytes, need %d", len(fullData), expectedSize)
	}

	return h, fullData[fcovHeaderSize:], cleanup, nil
}
