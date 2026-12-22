package osm

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The BRouter router reads a segment file only when the major format version
// in the file's header equals the lookup version of the lookups.dat it
// routes with; any other file fails every route through its cell with a
// "lookup version mismatch". The router's TCP port stays open meanwhile, so
// only a check of the files themselves finds the mismatch.

// LookupsFile is the name of the lookup table in the BRouter profiles
// directory.
const LookupsFile = "lookups.dat"

const lookupVersionPrefix = "---lookupversion:"

// The index contains 25 cumulative end positions. The first entry also
// carries the signed major lookup version in its upper 16 bits.
const segmentHeaderBytes = 25 * 8
const segmentPositionMask uint64 = (1 << 48) - 1

// errNotASegment is the error of a body whose header carries no plausible
// format version.
var errNotASegment = errors.New("not a segment file")

// IsDamagedSegment reports whether err, returned by SegmentFileVersion or
// CheckSegmentFile, means that the content of the file is no whole segment.
// Every other error (I/O, permission) says nothing about the content: the
// file may be fine.
func IsDamagedSegment(err error) bool {
	return errors.Is(err, errNotASegment) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// SegmentVersionError reports a segment file whose format version differs
// from the lookup version of lookups.dat.
type SegmentVersionError struct {
	Got, Want int
}

func (e *SegmentVersionError) Error() string {
	return fmt.Sprintf("segment format version %d does not match lookup version %d of %s", e.Got, e.Want, LookupsFile)
}

// ReadLookupVersion returns the lookup version of the lookups.dat in
// profilesDir.
func ReadLookupVersion(profilesDir string) (int, error) {
	if profilesDir == "" {
		return 0, errors.New("brouter profiles directory not configured")
	}
	path := filepath.Join(profilesDir, LookupsFile)
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if v, ok := strings.CutPrefix(line, lookupVersionPrefix); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || n <= 0 || n > math.MaxInt16 {
				return 0, fmt.Errorf("%s: invalid lookup version %q", path, v)
			}
			return n, nil
		}
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	return 0, fmt.Errorf("%s: no %s line", path, strings.TrimSuffix(lookupVersionPrefix, ":"))
}

// segmentHeaderVersion returns the format version in a segment header of at
// least segmentHeaderBytes bytes: the top 16 bits of the first big-endian
// index entry, read as a signed short like the router does.
func segmentHeaderVersion(header []byte) int {
	return int(int16(binary.BigEndian.Uint16(header[:2])))
}

// readSegmentHeader reads the header of a segment file from r and returns it
// with the format version it carries. A header without a plausible version
// is errNotASegment.
func readSegmentHeader(r io.Reader) ([]byte, int, error) {
	header := make([]byte, segmentHeaderBytes)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, 0, fmt.Errorf("read segment header: %w", err)
	}
	v := segmentHeaderVersion(header)
	if v <= 0 || v > math.MaxInt16 {
		return nil, 0, fmt.Errorf("%w (header version %d)", errNotASegment, v)
	}
	previous := uint64(segmentHeaderBytes)
	for i := 0; i < segmentHeaderBytes; i += 8 {
		end := binary.BigEndian.Uint64(header[i:i+8]) & segmentPositionMask
		if end < previous {
			return nil, 0, fmt.Errorf("%w (invalid index position)", errNotASegment)
		}
		previous = end
	}
	return header, v, nil
}

// SegmentFileVersion returns the format version of the segment file at path.
func SegmentFileVersion(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	header, v, err := readSegmentHeader(f)
	if err != nil {
		return 0, err
	}
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if err := checkSegmentLength(header, info.Size()); err != nil {
		return 0, err
	}
	return v, nil
}

// checkSegmentLength checks that the index does not point beyond the file.
// An optional footer needs at least 112 bytes. Cell contents and footer
// checksums are not validated here.
func checkSegmentLength(header []byte, size int64) error {
	end := binary.BigEndian.Uint64(header[segmentHeaderBytes-8:]) & segmentPositionMask
	if size < 0 || end > uint64(size) {
		return fmt.Errorf("%w (index exceeds file length)", errNotASegment)
	}
	remaining := size - int64(end)
	if remaining > 0 && remaining < 112 {
		return fmt.Errorf("%w (incomplete footer)", errNotASegment)
	}
	return nil
}

// CheckSegmentFile returns nil when the segment file at path carries format
// version want, a *SegmentVersionError when it carries another one, and the
// read error when its header cannot be read.
func CheckSegmentFile(path string, want int) error {
	got, err := SegmentFileVersion(path)
	if err != nil {
		return err
	}
	if got != want {
		return &SegmentVersionError{Got: got, Want: want}
	}
	return nil
}

// SegmentVersionReport is the result of CheckSegmentVersions.
type SegmentVersionReport struct {
	// LookupVersion is the lookup version of lookups.dat.
	LookupVersion int
	// Segments is the number of segment files checked. A file whose name is
	// not one of a tile is none: the router never opens it.
	Segments int
	// Incompatible names the tiles (file name without ".rd5") whose format
	// version differs from LookupVersion or whose header cannot be read
	// (the router cannot read them either), sorted.
	Incompatible []string
}

// CheckSegmentVersions compares the format version of every segment file in
// segmentsDir with the lookup version of the lookups.dat in profilesDir. A
// missing segments directory counts as no segments. The error is set when
// lookups.dat or the directory cannot be read; the router cannot route with
// either.
func CheckSegmentVersions(segmentsDir, profilesDir string) (SegmentVersionReport, error) {
	var rep SegmentVersionReport
	want, err := ReadLookupVersion(profilesDir)
	if err != nil {
		return rep, err
	}
	rep.LookupVersion = want
	if segmentsDir == "" {
		return rep, nil
	}
	entries, err := os.ReadDir(segmentsDir)
	if errors.Is(err, os.ErrNotExist) {
		return rep, nil
	}
	if err != nil {
		return rep, err
	}
	for _, e := range entries {
		tile, ok := segmentFileTile(e.Name())
		if !ok || e.IsDir() {
			continue
		}
		rep.Segments++
		if CheckSegmentFile(filepath.Join(segmentsDir, e.Name()), want) != nil {
			rep.Incompatible = append(rep.Incompatible, tile)
		}
	}
	slices.Sort(rep.Incompatible)
	return rep, nil
}
