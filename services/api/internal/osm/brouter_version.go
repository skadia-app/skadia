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

// segmentHeaderBytes is the part of a segment file that carries its format
// version: the first index entry, whose top 16 bits are the version.
const segmentHeaderBytes = 8

// maxPlausibleSegmentVersion bounds the format versions taken as such. A
// larger value (an error page served with status 200, for example) means
// the body is no segment file at all.
const maxPlausibleSegmentVersion = 255

// errNotASegment is the error of a body whose header carries no plausible
// format version.
var errNotASegment = errors.New("not a segment file")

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
	if v <= 0 || v > maxPlausibleSegmentVersion {
		return nil, 0, fmt.Errorf("%w (header version %d)", errNotASegment, v)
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
	_, v, err := readSegmentHeader(f)
	return v, err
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
