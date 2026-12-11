package osm

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

type nopProgress struct{}

func (nopProgress) SetPhase(string)   {}
func (nopProgress) SetProgress(int64) {}
func (nopProgress) SetTotal(int64)    {}
func (nopProgress) Fail(string)       {}
func (nopProgress) Complete()         {}

// fakeOsmium puts an "osmium" script first in PATH. It writes "partial" to
// the -o target and fails when failFlag exists, else writes "filtered".
func fakeOsmium(t *testing.T, failFlag string) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
if [ -e "` + failFlag + `" ]; then
  printf partial > "$out"
  exit 1
fi
printf filtered > "$out"
`
	if err := os.WriteFile(filepath.Join(bin, "osmium"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A filter that fails part-way leaves nothing under the cached name, so the
// next import filters again instead of reusing a truncated file.
func TestOsmiumPreprocessFailedFilterLeavesNoCachedFile(t *testing.T) {
	dir := t.TempDir()
	failFlag := filepath.Join(dir, "fail")
	fakeOsmium(t, failFlag)
	raw := filepath.Join(dir, "area-latest.osm.pbf")
	if err := os.WriteFile(raw, []byte("raw"), 0o644); err != nil {
		t.Fatal(err)
	}
	filtered := filepath.Join(dir, "area-latest-filtered.osm.pbf")

	if err := os.WriteFile(failFlag, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OsmiumPreprocess(context.Background(), dir, []string{raw}, nopProgress{}); err == nil {
		t.Fatal("want an error from the failing filter")
	}
	if _, err := os.Stat(filtered); !os.IsNotExist(err) {
		t.Fatalf("cached filtered file exists after a failed filter (stat err %v)", err)
	}
	if _, err := os.Stat(FilteredTempPath(filtered)); !os.IsNotExist(err) {
		t.Fatalf("temporary filter output left behind (stat err %v)", err)
	}

	if err := os.Remove(failFlag); err != nil {
		t.Fatal(err)
	}
	got, err := OsmiumPreprocess(context.Background(), dir, []string{raw}, nopProgress{})
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if got != filtered {
		t.Fatalf("result = %q, want %q", got, filtered)
	}
	if b, _ := os.ReadFile(filtered); string(b) != "filtered" {
		t.Fatalf("filtered file = %q", b)
	}
}

// Several sources are merged into one file with one version per object.
func TestOsmiumPreprocessMergesSeveralSources(t *testing.T) {
	dir := t.TempDir()
	fakeOsmium(t, filepath.Join(dir, "fail"))
	var raws []string
	for _, n := range []string{"a", "b"} {
		raw := filepath.Join(dir, n+"-latest.osm.pbf")
		if err := os.WriteFile(raw, []byte("raw"), 0o644); err != nil {
			t.Fatal(err)
		}
		raws = append(raws, raw)
	}
	got, err := OsmiumPreprocess(context.Background(), dir, raws, nopProgress{})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "import-ready.osm.pbf"); got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
	if _, err := os.Stat(got); err != nil {
		t.Fatalf("merged file: %v", err)
	}
	if _, err := os.Stat(got + ".merge.tmp"); !os.IsNotExist(err) {
		t.Fatalf("merge temp left behind (stat err %v)", err)
	}
}
