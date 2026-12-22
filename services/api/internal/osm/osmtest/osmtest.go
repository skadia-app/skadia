// Package osmtest builds BRouter fixtures for tests: a profiles directory
// with a lookups.dat of a given lookup version, and segment file bodies of a
// given format version.
package osmtest

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// ProfilesDir returns a new profiles directory whose lookups.dat has lookup
// version v.
func ProfilesDir(t testing.TB, v int) string {
	t.Helper()
	dir := t.TempDir()
	body := "---lookupversion:" + strconv.Itoa(v) + "\n---minorversion:1\n\n---context:way\n"
	if err := os.WriteFile(filepath.Join(dir, "lookups.dat"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// SegmentBody returns n bytes (at least the 8-byte header) of a segment file
// of format version v: the version in the top 16 bits of the first
// big-endian index entry, the rest filled with fill.
func SegmentBody(v, n int, fill byte) []byte {
	b := bytes.Repeat([]byte{fill}, max(n, 8))
	binary.BigEndian.PutUint64(b[:8], uint64(v)<<48|4096)
	return b
}
