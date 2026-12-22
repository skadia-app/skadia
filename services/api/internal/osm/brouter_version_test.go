package osm

import (
	"errors"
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
		"E15_N45.rd5":     {0, 10},                   // truncated header
		"E25_N45.rd5":     []byte("<!DOCTYPE html>"), // no segment
		"E20_N45.rd5.tmp": osmtest.SegmentBody(testLookupVersion+1, 300, 'd'),
		"notes.txt":       []byte("x"),
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(segs, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(segs, "old.rd5"), 0o755); err != nil {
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
