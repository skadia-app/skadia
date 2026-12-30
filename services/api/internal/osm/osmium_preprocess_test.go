package osm

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"google.golang.org/protobuf/encoding/protowire"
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
if [ "$1" = "tags-filter" ]; then
  printf '%s\n' "$@" > "$2.args"
fi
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
	if _, _, err := OsmiumPreprocess(context.Background(), dir, []string{raw}, nopProgress{}); err == nil {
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
	got, _, err := OsmiumPreprocess(context.Background(), dir, []string{raw}, nopProgress{})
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

// Several sources are merged into one file with one version per object. The
// merge gets a name of its own and the cleanup removes only that file: a
// file of the earlier fixed name and the merge of another call stay.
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
	foreign := filepath.Join(dir, "import-ready.osm.pbf")
	if err := os.WriteFile(foreign, []byte("foreign"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, cleanup, err := OsmiumPreprocess(context.Background(), dir, raws, nopProgress{})
	if err != nil {
		t.Fatal(err)
	}
	other, cleanupOther, err := OsmiumPreprocess(context.Background(), dir, raws, nopProgress{})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupOther()
	if got == foreign || got == other || filepath.Dir(got) != dir || filepath.Dir(other) != dir {
		t.Fatalf("merged files %q and %q, want two names of their own in %q", got, other, dir)
	}
	if b, _ := os.ReadFile(got); string(b) != "filtered" {
		t.Fatalf("merged file = %q", b)
	}
	if _, err := os.Stat(got + ".merge.tmp"); !os.IsNotExist(err) {
		t.Fatalf("merge temp left behind (stat err %v)", err)
	}
	cleanup()
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("merged file left behind (stat err %v)", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("merged file of the other call: %v", err)
	}
	if b, _ := os.ReadFile(foreign); string(b) != "foreign" {
		t.Fatalf("file of the earlier fixed name = %q, want it untouched", b)
	}
}

// A merge that fails part-way leaves no file behind.
func TestOsmiumPreprocessFailedMergeLeavesNoFile(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	// Every call writes its output; the last step of the merge fails.
	script := `#!/bin/sh
cmd="$1"
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
printf partial > "$out"
if [ "$cmd" = "time-filter" ]; then exit 1; fi
`
	if err := os.WriteFile(filepath.Join(bin, "osmium"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var raws []string
	for _, n := range []string{"a", "b"} {
		raw := filepath.Join(dir, n+"-latest.osm.pbf")
		if err := os.WriteFile(raw, []byte("raw"), 0o644); err != nil {
			t.Fatal(err)
		}
		raws = append(raws, raw)
	}
	if _, _, err := OsmiumPreprocess(context.Background(), dir, raws, nopProgress{}); err == nil || !strings.Contains(err.Error(), "osmium time-filter") {
		t.Fatalf("want an error from the last step of the merge, got %v", err)
	}
	// Only the sources and their filtered copies are left.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"a-latest-filtered.osm.pbf", "a-latest.osm.pbf", "b-latest-filtered.osm.pbf", "b-latest.osm.pbf"}
	if !slices.Equal(names, want) {
		t.Fatalf("data directory after the failed merge: %v, want %v", names, want)
	}
}

func TestOsmiumPreprocessChecksFilterAndTime(t *testing.T) {
	dir := t.TempDir()
	fakeOsmium(t, filepath.Join(dir, "fail"))
	raw := filepath.Join(dir, "area.osm.pbf")
	if err := os.WriteFile(raw, []byte("raw"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	if err := os.Chtimes(raw, now, now); err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("skadia-%x", sha256.Sum256([]byte(osmiumFilterExpressions)))
	header := func(generator string) []byte {
		block := protowire.AppendTag(nil, 4, protowire.BytesType)
		block = protowire.AppendString(block, "OsmSchema-V0.6")
		if generator != "" {
			block = protowire.AppendTag(block, 16, protowire.BytesType)
			block = protowire.AppendString(block, generator)
		}
		return pbfFile("OSMHeader", lz4Blob(block))
	}
	for _, tc := range []struct {
		name  string
		data  []byte
		age   time.Duration
		reuse bool
	}{
		{"older", header(marker), -time.Minute, false},
		{"same time", header(marker), 0, false},
		{"current", header(marker), time.Minute, true},
		{"other filter", header("skadia-old"), time.Minute, false},
		{"no generator", header(""), time.Minute, false},
		{"unreadable", []byte("broken header"), time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := FilteredPath(raw)
			if err := os.WriteFile(path, tc.data, 0600); err != nil {
				t.Fatal(err)
			}
			mod := now.Add(tc.age)
			if err := os.Chtimes(path, mod, mod); err != nil {
				t.Fatal(err)
			}
			if got, _, err := OsmiumPreprocess(t.Context(), dir, []string{raw}, nopProgress{}); err != nil || got != path {
				t.Fatalf("got %q, %v", got, err)
			}
			if b, err := os.ReadFile(path); err != nil || (string(b) == "filtered") == tc.reuse {
				t.Errorf("want reuse %t, got %d bytes, err %v", tc.reuse, len(b), err)
			}
		})
	}
	args, err := os.ReadFile(raw + ".args")
	if err != nil || !strings.Contains(string(args), "--output-header=generator="+marker+"\n") {
		t.Errorf("filter ID missing in %q: %v", args, err)
	}
}

func TestOsmiumPreprocessOwnsExpressions(t *testing.T) {
	dir := t.TempDir()
	failFlag := filepath.Join(dir, "fail")
	fakeOsmium(t, failFlag)
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	var previous string
	for i := range 2 {
		raw := filepath.Join(dir, fmt.Sprintf("area%d.osm.pbf", i))
		if err := os.WriteFile(raw, []byte("raw"), 0600); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if err := os.WriteFile(failFlag, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := OsmiumPreprocess(t.Context(), dir, []string{raw}, nopProgress{}); (err != nil) != (i == 1) {
			t.Fatalf("run %d: %v", i, err)
		}
		args, err := os.ReadFile(raw + ".args")
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(string(args), "--expressions\n")
		path, _, _ := strings.Cut(rest, "\n")
		if !ok || path == "" || path == previous {
			t.Errorf("expected a separate filter file, got %q", path)
		}
		if filepath.Dir(path) != temp {
			t.Errorf("filter stored with durable input: %q", path)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("filter %q not cleaned up: %v", path, err)
		}
		previous = path
	}
}

// Stop at the importer and check which file it received.
func TestRunPerRegionWithoutOsmium(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("IMPORT_INPUT", filepath.Join(dir, "input"))
	raw := filepath.Join(dir, "raw.osm.pbf")
	if err := os.WriteFile(raw, testPBF(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "osm2pgsql"), []byte(`#!/bin/sh
for last do :; done
printf '%s' "$last" > "$IMPORT_INPUT"
exit 1
`), 0700); err != nil {
		t.Fatal(err)
	}
	pool := testdb.Open(t)
	reg := Region{ID: "test-source-only", Label: "Test"}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM osm_import_regions WHERE region_id=$1", reg.ID)
	})
	p := Pipeline{Pool: pool, DataDir: dir}
	p.RunPerRegion(t.Context(), reg, PipelineConfig{LocalPBFOnly: true, SourcePath: raw, Categories: []string{"summits"}}, nopProgress{})
	if data, err := os.ReadFile(os.Getenv("IMPORT_INPUT")); err != nil || string(data) != raw {
		t.Fatalf("importer read %q, want %q, err %v", data, raw, err)
	} else {
		root := fstest.MapFS{
			"proc/meminfo":     {Data: []byte("MemAvailable: 8388608 kB")},
			"proc/self/cgroup": {},
		}
		plan := planImportFile(root, string(data), pgTuningInput{PGSharedBuffersBytes: gib})
		if want := int64(1280*mib + (7*len(testPBF())+3)/4); plan.dataLimit != want {
			t.Fatalf("limit for unfiltered file = %d, want %d", plan.dataLimit, want)
		}
	}
}

// A single source needs no merge: the import removes nothing from the data
// directory that it did not create, also not a file with the name the merge
// of several sources once had.
func TestRunPerRegionKeepsFilesItDidNotCreate(t *testing.T) {
	dir := t.TempDir()
	fakeOsmium(t, filepath.Join(dir, "fail"))
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "osm2pgsql"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	raw := filepath.Join(dir, "raw.osm.pbf")
	if err := os.WriteFile(raw, testPBF(), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(dir, "import-ready.osm.pbf")
	if err := os.WriteFile(foreign, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := testdb.Open(t)
	reg := Region{ID: "test-keeps-foreign", Label: "Test"}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM osm_import_regions WHERE region_id=$1", reg.ID)
	})
	p := Pipeline{Pool: pool, DataDir: dir}
	p.RunPerRegion(t.Context(), reg, PipelineConfig{LocalPBFOnly: true, SourcePath: raw, Categories: []string{"summits"}}, nopProgress{})
	// The filter ran, so the import took the path that used to clean up.
	if b, _ := os.ReadFile(FilteredPath(raw)); string(b) != "filtered" {
		t.Fatalf("filtered copy = %q, want the filter's output", b)
	}
	if b, err := os.ReadFile(foreign); err != nil || string(b) != "foreign" {
		t.Fatalf("file the import did not create = %q, %v; want it untouched", b, err)
	}
}
