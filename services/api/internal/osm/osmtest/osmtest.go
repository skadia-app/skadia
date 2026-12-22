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

// SegmentBody returns a file with a complete 25-entry index and synthetic
// cell content. It validates the header contract, not routing payloads.
func SegmentBody(v, n int, fill byte) []byte {
	b := bytes.Repeat([]byte{fill}, max(n, 200))
	for i := range 25 {
		end := uint64(len(b))
		if i == 0 {
			end |= uint64(v) << 48
		}
		binary.BigEndian.PutUint64(b[i*8:(i+1)*8], end)
	}
	return b
}
