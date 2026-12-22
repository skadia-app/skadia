package osm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

const testLookupVersion = 10

func TestReadLookupVersion(t *testing.T) {
	if v, err := ReadLookupVersion(osmtest.ProfilesDir(t, 11)); err != nil || v != 11 {
		t.Fatalf("version %d, err %v; want 11", v, err)
	}
	// The lookups.dat shipped with the stack must parse.
	if v, err := ReadLookupVersion(filepath.Join("..", "..", "..", "..", "config", "brouter", "profiles")); err != nil || v <= 0 {
		t.Fatalf("shipped lookups.dat: version %d, err %v", v, err)
	}
	for name, body := range map[string]string{
		"no version line": "---minorversion:3\n",
		"not a number":    "---lookupversion:x\n",
		"zero":            "---lookupversion:0\n",
		"above int16":     "---lookupversion:40000\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, LookupsFile), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadLookupVersion(dir); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := ReadLookupVersion(""); err == nil {
		t.Error("unset directory: no error")
	}
	if _, err := ReadLookupVersion(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing lookups.dat: err %v", err)
	}
}

func TestCheckSegmentVersions(t *testing.T) {
	profiles := osmtest.ProfilesDir(t, testLookupVersion)
	segs := t.TempDir()
	files := map[string][]byte{
		"E5_N45.rd5":      osmtest.SegmentBody(testLookupVersion, 300, 'a'),
		"E10_N45.rd5":     osmtest.SegmentBody(testLookupVersion+1, 300, 'b'),
		"W5_N40.rd5":      osmtest.SegmentBody(testLookupVersion-1, 300, 'c'),
		"E15_N45.rd5":     {0, 10},                                            // truncated header
		"E25_N45.rd5":     []byte("<!DOCTYPE html>"),                          // no segment
		"E5_N45.old.rd5":  osmtest.SegmentBody(testLookupVersion-1, 300, 'e'), // no tile
		"E20_N45.rd5.tmp": osmtest.SegmentBody(testLookupVersion+1, 300, 'd'),
		"notes.txt":       []byte("x"),
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(segs, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(segs, "E30_N45.rd5"), 0o755); err != nil {
		t.Fatal(err)
	}
	rep, err := CheckSegmentVersions(segs, profiles)
	if err != nil {
		t.Fatal(err)
	}
	if rep.LookupVersion != testLookupVersion || rep.Segments != 5 ||
		!slices.Equal(rep.Incompatible, []string{"E10_N45", "E15_N45", "E25_N45", "W5_N40"}) {
		t.Fatalf("report %+v", rep)
	}

	if rep, err := CheckSegmentVersions(filepath.Join(segs, "absent"), profiles); err != nil || rep.Segments != 0 || rep.Incompatible != nil {
		t.Errorf("missing segments dir: %+v, %v", rep, err)
	}
	if _, err := CheckSegmentVersions(segs, t.TempDir()); err == nil {
		t.Error("missing lookups.dat: no error")
	}
	notADir := filepath.Join(segs, "E5_N45.rd5")
	if _, err := CheckSegmentVersions(notADir, profiles); err == nil {
		t.Error("unreadable segment directory: no error")
	}
}

func TestSegmentHeaderBounds(t *testing.T) {
	for _, version := range []int{1, 10, 256, 32767} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			b := osmtest.SegmentBody(version, 200, 0)
			// The second index word can carry an independent minor version.
			binary.BigEndian.PutUint16(b[8:10], 42)
			_, got, err := readSegmentHeader(bytes.NewReader(b))
			if err != nil || got != version {
				t.Fatalf("version=%d, error=%v", got, err)
			}
		})
	}
	for _, size := range []int{0, 8, 64, 100, 199} {
		if _, _, err := readSegmentHeader(bytes.NewReader(osmtest.SegmentBody(10, 200, 0)[:size])); err == nil {
			t.Errorf("accepted %d-byte header", size)
		}
	}
	for _, version := range []int{0, 32768, 65535} {
		if _, _, err := readSegmentHeader(bytes.NewReader(osmtest.SegmentBody(version, 200, 0))); err == nil {
			t.Errorf("accepted version %d", version)
		}
	}
	for name, pos := range map[string]uint64{"before index": 199, "decreasing": 201} {
		b := osmtest.SegmentBody(10, 300, 0)
		binary.BigEndian.PutUint64(b[8:16], pos)
		if _, _, err := readSegmentHeader(bytes.NewReader(b)); err == nil {
			t.Errorf("accepted %s offset", name)
		}
	}
	path := filepath.Join(t.TempDir(), "E0_N0.rd5")
	b := osmtest.SegmentBody(10, 300, 0)[:250]
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckSegmentFile(path, 10); err == nil {
		t.Fatal("accepted index extending beyond file")
	}
}
