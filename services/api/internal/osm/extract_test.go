package osm

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

func TestExtractArgs(t *testing.T) {
	b := ExtractBBox{MinLon: 6.33, MinLat: 49.48, MaxLon: 6.4, MaxLat: 49.54}
	if got, want := b.String(), "6.33,49.48,6.4,49.54"; got != want {
		t.Fatalf("bbox = %q, want %q", got, want)
	}
	cases := []struct {
		got, want []string
	}{
		{ExtractBBoxArgs("/d/src.osm.pbf", "/w/part-0.osm.pbf", b), []string{
			"extract", "--bbox", "6.33,49.48,6.4,49.54", "--strategy", "smart", "-S", "types=multipolygon,boundary",
			"/d/src.osm.pbf", "-o", "/w/part-0.osm.pbf", "--overwrite", "-f", "pbf"}},
		{CountryBoundaryArgs("/d/src.osm.pbf", "/w/country-0.osm.pbf"), []string{
			"tags-filter", "/d/src.osm.pbf", "r/admin_level=2", "-o", "/w/country-0.osm.pbf", "--overwrite", "-f", "pbf"}},
		{MergeArgs([]string{"/w/a", "/w/b"}, "/w/m", "pbf"), []string{
			"merge", "/w/a", "/w/b", "-o", "/w/m", "--overwrite", "-f", "pbf"}},
		{TimeFilterArgs("/w/m", "/d/x.tmp", "pbf,compress=lz4"), []string{
			"time-filter", "-F", "pbf", "/w/m", "-o", "/d/x.tmp", "--overwrite", "-f", "pbf,compress=lz4"}},
	}
	for i, c := range cases {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("case %d:\n got %q\nwant %q", i, c.got, c.want)
		}
	}
}

// recordOsmium replaces runOsmium with a recorder; fail makes the call whose
// subcommand equals it fail.
func recordOsmium(t *testing.T, fail string) *[][]string {
	t.Helper()
	var calls [][]string
	old := runOsmium
	runOsmium = func(_ context.Context, args ...string) error {
		calls = append(calls, slices.Clone(args))
		if args[0] == fail {
			return errors.New("boom")
		}
		return nil
	}
	t.Cleanup(func() { runOsmium = old })
	return &calls
}

func TestBuildExtractCommandOrder(t *testing.T) {
	calls := recordOsmium(t, "")
	b := ExtractBBox{MinLon: 1, MinLat: 2, MaxLon: 3, MaxLat: 4}
	srcs := []ExtractSource{{Path: "/d/country.osm.pbf", CountryBoundaries: true}, {Path: "/d/sub.osm.pbf"}}
	var progress [][2]int64
	err := BuildExtract(context.Background(), "/w", b, srcs, "/d/area-latest.osm.pbf.tmp", func(d, n int64) {
		progress = append(progress, [2]int64{d, n})
	})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		ExtractBBoxArgs("/d/country.osm.pbf", "/w/part-0.osm.pbf", b),
		CountryBoundaryArgs("/d/country.osm.pbf", "/w/country-0.osm.pbf"),
		ExtractBBoxArgs("/d/sub.osm.pbf", "/w/part-1.osm.pbf", b),
		MergeArgs([]string{"/w/part-0.osm.pbf", "/w/country-0.osm.pbf", "/w/part-1.osm.pbf"}, "/w/merged.osm.pbf", "pbf"),
		TimeFilterArgs("/w/merged.osm.pbf", "/d/area-latest.osm.pbf.tmp", "pbf"),
	}
	if !slices.EqualFunc(*calls, want, slices.Equal) {
		t.Fatalf("calls:\n%q\nwant\n%q", *calls, want)
	}
	if ExtractCommands(srcs) != 5 || len(progress) != 5 || progress[4] != [2]int64{5, 5} {
		t.Fatalf("progress = %v", progress)
	}
}

// The parts are removed once merged and the merge once filtered: at most two
// copies of the extract are on disk at any call.
func TestBuildExtractRemovesIntermediates(t *testing.T) {
	work, out := t.TempDir(), filepath.Join(t.TempDir(), "area-latest.osm.pbf.tmp")
	old := runOsmium
	t.Cleanup(func() { runOsmium = old })
	var seen [][]string // files in work per call, before the call writes
	runOsmium = func(_ context.Context, args ...string) error {
		entries, err := os.ReadDir(work)
		if err != nil {
			return err
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		seen = append(seen, names)
		dst := args[slices.Index(args, "-o")+1]
		return os.WriteFile(dst, []byte(args[0]), 0o644)
	}
	srcs := []ExtractSource{{Path: "/d/country.osm.pbf", CountryBoundaries: true}, {Path: "/d/sub.osm.pbf"}}
	if err := BuildExtract(context.Background(), work, ExtractBBox{MaxLon: 1, MaxLat: 1}, srcs, out, nil); err != nil {
		t.Fatal(err)
	}
	// Before the merge: the three parts; before the time-filter: the merge
	// alone.
	if got := seen[3]; !slices.Equal(got, []string{"country-0.osm.pbf", "part-0.osm.pbf", "part-1.osm.pbf"}) {
		t.Fatalf("before merge: %v", got)
	}
	if got := seen[4]; !slices.Equal(got, []string{"merged.osm.pbf"}) {
		t.Fatalf("before time-filter: %v", got)
	}
	if entries, _ := os.ReadDir(work); len(entries) != 0 {
		t.Fatalf("left in work dir: %v", entries)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("output: %v", err)
	}
}

func TestBuildExtractStopsAtFirstFailure(t *testing.T) {
	calls := recordOsmium(t, "tags-filter")
	err := BuildExtract(context.Background(), "/w", ExtractBBox{MaxLon: 1, MaxLat: 1},
		[]ExtractSource{{Path: "/d/c.osm.pbf", CountryBoundaries: true}, {Path: "/d/s.osm.pbf"}}, "/d/o.tmp", nil)
	if err == nil || !strings.Contains(err.Error(), "country boundaries of c.osm.pbf") {
		t.Fatalf("err = %v", err)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls = %q", *calls)
	}
	if err := BuildExtract(context.Background(), "/w", ExtractBBox{}, nil, "/d/o.tmp", nil); err == nil {
		t.Fatal("want an error without sources")
	}
}

func TestBuildExtractStopped(t *testing.T) {
	calls := recordOsmium(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := BuildExtract(ctx, "/w", ExtractBBox{}, []ExtractSource{{Path: "/d/s"}}, "/d/o", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("calls = %q", *calls)
	}
}

// The multi-file merge of the import filter keeps one version per object.
func TestMergeLatestRunsTimeFilter(t *testing.T) {
	calls := recordOsmium(t, "")
	if err := mergeLatest(context.Background(), []string{"/d/a", "/d/b"}, "/d/import-ready.osm.pbf", "pbf,compress=lz4"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		MergeArgs([]string{"/d/a", "/d/b"}, "/d/import-ready.osm.pbf.merge.tmp", "pbf"),
		TimeFilterArgs("/d/import-ready.osm.pbf.merge.tmp", "/d/import-ready.osm.pbf", "pbf,compress=lz4"),
	}
	if !slices.EqualFunc(*calls, want, slices.Equal) {
		t.Fatalf("calls:\n%q\nwant\n%q", *calls, want)
	}
}

// With the real tool: two parts that hold different versions of a shared
// way merge into a file with one version per object.
func TestMergeLatestWithOsmium(t *testing.T) {
	osmtest.RequireTools(t, "osmium")
	dir := t.TempDir()
	nodes := "n1 v1 dV c1 t2026-01-01T00:00:00Z i1 uu T x1 y1\nn2 v1 dV c1 t2026-01-01T00:00:00Z i1 uu T x1.1 y1\n"
	a := writeExtractSource(t, dir, "a", nodes+"w10 v22 dV c1 t2026-01-01T00:00:00Z i1 uu Thighway=track Nn1,n2\n")
	b := writeExtractSource(t, dir, "b", nodes+"w10 v23 dV c2 t2026-02-01T00:00:00Z i1 uu Thighway=track,surface=gravel Nn1,n2\n")
	out := filepath.Join(dir, "merged.osm.pbf")
	if err := mergeLatest(context.Background(), []string{a, b}, out, "pbf"); err != nil {
		t.Fatal(err)
	}
	got, err := exec.Command("osmium", "cat", out, "-f", "opl").Output()
	if err != nil {
		t.Fatal(err)
	}
	var ways []string
	for l := range strings.SplitSeq(string(got), "\n") {
		if strings.HasPrefix(l, "w10 ") {
			ways = append(ways, l)
		}
	}
	if len(ways) != 1 || !strings.HasPrefix(ways[0], "w10 v23 ") {
		t.Fatalf("ways = %q", ways)
	}
	if _, err := os.Stat(out + ".merge.tmp"); !os.IsNotExist(err) {
		t.Fatalf("merge temp left behind: %v", err)
	}
}

func writeExtractSource(t *testing.T, dir, name, opl string) string {
	t.Helper()
	src := filepath.Join(dir, name+".opl")
	if err := os.WriteFile(src, []byte(opl), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name+".osm.pbf")
	if b, err := exec.Command("osmium", "cat", src, "-o", out, "--overwrite").CombinedOutput(); err != nil {
		t.Fatalf("osmium cat: %v: %s", err, b)
	}
	return out
}
