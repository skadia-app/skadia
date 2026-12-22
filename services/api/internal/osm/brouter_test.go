package osm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

// fakeJava replaces runJava. The WayLinker step writes a segment for each
// of cells into its output directory (the argument before "rd5"); the step
// named fail fails. It returns the class names called and the input file of
// the first step.
func fakeJava(t *testing.T, fail string, cells ...string) (calls *[]string, input *string) {
	t.Helper()
	var got []string
	var in string
	old := runJava
	runJava = func(_ context.Context, dir string, args ...string) error {
		i := slices.IndexFunc(args, func(a string) bool { return strings.HasPrefix(a, "btools.mapcreator.") })
		class := strings.TrimPrefix(args[i], "btools.mapcreator.")
		got = append(got, class)
		if class == "OsmFastCutter" {
			in = args[len(args)-1]
		}
		if class == fail {
			return errors.New("java failed")
		}
		if class == "WayLinker" {
			out := args[len(args)-2]
			if filepath.Dir(out) != dir {
				t.Errorf("output %s outside the work dir %s", out, dir)
			}
			for _, c := range cells {
				if err := os.WriteFile(filepath.Join(out, c+".rd5"), builtSegment(c), 0o644); err != nil {
					return err
				}
			}
		}
		return nil
	}
	t.Cleanup(func() { runJava = old })
	return &got, &in
}

// builtSegment is the segment the fake builder writes for a cell.
func builtSegment(cell string) []byte {
	b := osmtest.SegmentBody(testLookupVersion, 300, 0)
	copy(b[200:], "built-"+cell)
	return b
}

func noWorkDirs(t *testing.T, dir string) {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, SegmentBuildWorkPrefix+"*"))
	if len(m) > 0 {
		t.Errorf("work dirs left: %v", m)
	}
}

var (
	segCell = ExtractBBox{MinLon: 10, MinLat: 45, MaxLon: 15, MaxLat: 50}
	segClip = ExtractBBox{MinLon: 9.9, MinLat: 44.9, MaxLon: 15.1, MaxLat: 50.1}
)

// fakeWayCount replaces osmiumOutput: the count of routable ways is out (or
// the call fails with err). It returns the arguments of the calls.
func fakeWayCount(t *testing.T, out string, err error) *[][]string {
	t.Helper()
	var calls [][]string
	old := osmiumOutput
	osmiumOutput = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		return []byte(out), err
	}
	t.Cleanup(func() { osmiumOutput = old })
	return &calls
}

func TestBuildSegmentCellKeepsOnlyTheTargetCell(t *testing.T) {
	osmium := recordOsmium(t, "")
	java, input := fakeJava(t, "", "E10_N45", "E5_N45", "E15_N45")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "E10_N45.rd5"), osmtest.SegmentBody(testLookupVersion, 900, 'd'), 0o644); err != nil {
		t.Fatal(err)
	}
	var last [2]int64
	res, err := BuildSegmentCell(context.Background(), SegmentCellBuild{
		Cell: "E10_N45", Bounds: segCell, Clip: segClip, Sources: []string{"/osm/a-latest.osm.pbf", "/osm/b-latest.osm.pbf"},
		SegmentsDir: dir, Paths: BRouterPaths{ProfilesDir: "/profiles", DEMDir: t.TempDir()},
		Progress: func(d, n int64) { last = [2]int64{d, n} },
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if res.NoData || res.Bytes != int64(len(builtSegment("E10_N45"))) {
		t.Fatalf("result %+v", res)
	}
	// The smaller local build replaces the existing file (no size guard).
	if b, _ := os.ReadFile(filepath.Join(dir, "E10_N45.rd5")); !bytes.Equal(b, builtSegment("E10_N45")) {
		t.Fatalf("segment content: %d bytes", len(b))
	}
	for _, other := range []string{"E5_N45.rd5", "E15_N45.rd5"} {
		if _, err := os.Stat(filepath.Join(dir, other)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s written", other)
		}
	}
	var subs []string
	for _, c := range *osmium {
		subs = append(subs, c[0])
	}
	if !slices.Equal(subs, []string{"extract", "extract", "merge", "time-filter"}) {
		t.Fatalf("osmium calls %v", subs)
	}
	clip := (*osmium)[0]
	if !slices.Contains(clip, "complete_ways") || !slices.Contains(clip, "9.9,44.9,15.1,50.1") || !slices.Contains(clip, "/osm/a-latest.osm.pbf") {
		t.Fatalf("clip args %q", clip)
	}
	if filepath.Base(*input) != "input.osm.pbf" || !strings.HasPrefix(filepath.Base(filepath.Dir(*input)), SegmentBuildWorkPrefix+"E10_N45-") {
		t.Fatalf("builder input %s", *input)
	}
	if !slices.Equal(*java, []string{"OsmFastCutter", "PosUnifier", "WayLinker"}) {
		t.Fatalf("java calls %v", *java)
	}
	if want := int64(SegmentCellCommands(2)); last != [2]int64{want, want} {
		t.Fatalf("progress %v, want %d", last, want)
	}
	noWorkDirs(t, dir)
}

func TestBuildSegmentCellOneSourceNeedsNoMerge(t *testing.T) {
	osmium := recordOsmium(t, "")
	_, input := fakeJava(t, "", "E10_N45")
	dir := t.TempDir()
	if _, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Bounds: segCell, Clip: segClip,
		Sources: []string{"/osm/x.osm.pbf"}, SegmentsDir: dir, Paths: BRouterPaths{DEMDir: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if len(*osmium) != 1 || (*osmium)[0][0] != "extract" || filepath.Base(*input) != "clip-0.osm.pbf" {
		t.Fatalf("osmium %v, input %s", *osmium, *input)
	}
}

// No segment for the cell and no routable way of the input inside the cell:
// the cell has no data, whether the builder wrote neighbour cells or none.
func TestBuildSegmentCellWithoutDataInTheCell(t *testing.T) {
	for _, neighbours := range [][]string{{"E5_N45"}, nil} {
		osmium := recordOsmium(t, "")
		_, input := fakeJava(t, "", neighbours...)
		counts := fakeWayCount(t, "0\n", nil)
		dir := t.TempDir()
		res, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Bounds: segCell, Clip: segClip,
			Sources: []string{"/osm/x.osm.pbf"}, SegmentsDir: dir, Paths: BRouterPaths{DEMDir: t.TempDir()}})
		if err != nil || !res.NoData {
			t.Fatalf("neighbours %v: result %+v, %v", neighbours, res, err)
		}
		if m, _ := filepath.Glob(filepath.Join(dir, "*.rd5")); len(m) != 0 {
			t.Fatalf("segments written: %v", m)
		}
		// The check cuts the cell itself (not the clip) out of the builder's
		// input and counts the routable ways.
		work := filepath.Dir(*input)
		want := CellCheckArgs(*input, filepath.Join(work, "cell.osm.pbf"), filepath.Join(work, "cell-ways.osm.pbf"), segCell)
		if got := *osmium; len(got) != 3 || !slices.Equal(got[1], want[0]) || !slices.Equal(got[2], want[1]) {
			t.Fatalf("osmium calls %q, want %q", got, want[:2])
		}
		if !slices.Contains(want[0], "10,45,15,50") || !slices.Contains(want[0], "simple") ||
			!slices.Contains(want[1], "w/highway") || !slices.Contains(want[1], "w/route") {
			t.Fatalf("check args %q", want)
		}
		if len(*counts) != 1 || !slices.Equal((*counts)[0], want[2]) {
			t.Fatalf("count calls %q", *counts)
		}
		noWorkDirs(t, dir)
	}
}

// The builder ends with status 0 but writes no segment for a cell whose
// input has routable ways (a worker thread died, e.g. out of heap): the
// build fails and the existing segment stays, with or without neighbours.
func TestBuildSegmentCellMissingOutputWithRoutableWaysFails(t *testing.T) {
	for _, neighbours := range [][]string{nil, {"E5_N45", "E15_N45"}} {
		recordOsmium(t, "")
		fakeJava(t, "", neighbours...)
		fakeWayCount(t, "1234\n", nil)
		dir := t.TempDir()
		old := filepath.Join(dir, "E10_N45.rd5")
		if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Bounds: segCell, Clip: segClip,
			Sources: []string{"/osm/x.osm.pbf"}, SegmentsDir: dir, Paths: BRouterPaths{DEMDir: t.TempDir()}})
		if err == nil || res.NoData || !strings.Contains(err.Error(), "segment build wrote no output for the cell") {
			t.Fatalf("neighbours %v: result %+v, err %v", neighbours, res, err)
		}
		if b, _ := os.ReadFile(old); string(b) != "old" {
			t.Fatalf("existing segment changed: %q", b)
		}
		noWorkDirs(t, dir)
	}
}

// A check that cannot count the ways proves nothing: the build fails.
func TestBuildSegmentCellMissingOutputFailedCheckFails(t *testing.T) {
	for name, stub := range map[string]func(t *testing.T){
		"cut fails":     func(t *testing.T) { recordOsmium(t, "tags-filter"); fakeWayCount(t, "0", nil) },
		"count fails":   func(t *testing.T) { recordOsmium(t, ""); fakeWayCount(t, "", errors.New("boom")) },
		"count garbled": func(t *testing.T) { recordOsmium(t, ""); fakeWayCount(t, "ways: none", nil) },
	} {
		stub(t)
		fakeJava(t, "")
		dir := t.TempDir()
		res, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Bounds: segCell, Clip: segClip,
			Sources: []string{"/osm/x.osm.pbf"}, SegmentsDir: dir, Paths: BRouterPaths{DEMDir: t.TempDir()}})
		if err == nil || res.NoData || !strings.Contains(err.Error(), "segment build wrote no output for the cell") {
			t.Fatalf("%s: result %+v, err %v", name, res, err)
		}
	}
}

// Every builder call ends the JVM on an out-of-memory error, with the
// default options and with BROUTER_JAVA_OPTS.
func TestBuilderJavaOptsExitOnOutOfMemory(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want []string
	}{
		{"", []string{"-Xmx4096m", "-Xms512m", "-Xmn256m", exitOnOOM}},
		{"-Xmx6g -Xms6g", []string{"-Xmx6g", "-Xms6g", exitOnOOM}},
		{"-Xmx6g -XX:+ExitOnOutOfMemoryError", []string{"-Xmx6g", exitOnOOM}},
		{"-XX:+ExitOnOutOfMemoryError -Xmx6g -XX:-ExitOnOutOfMemoryError",
			[]string{"-XX:+ExitOnOutOfMemoryError", "-Xmx6g", "-XX:-ExitOnOutOfMemoryError", exitOnOOM}},
	} {
		t.Setenv("BROUTER_JAVA_OPTS", tc.env)
		var calls [][]string
		old := runJava
		runJava = func(_ context.Context, _ string, args ...string) error {
			calls = append(calls, slices.Clone(args))
			return nil
		}
		_, err := runMapCreator(context.Background(), t.TempDir(), "/in.osm.pbf", BRouterPaths{DEMDir: t.TempDir()}, nil)
		runJava = old
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != mapCreatorSteps {
			t.Fatalf("%q: %d calls", tc.env, len(calls))
		}
		for _, args := range calls {
			if len(args) <= len(tc.want) || !slices.Equal(args[:len(tc.want)], tc.want) || args[len(tc.want)] != "-cp" {
				t.Fatalf("%q: args %q, want options %q", tc.env, args, tc.want)
			}
		}
	}
}

func TestBuildSegmentCellFailureKeepsTheExistingFile(t *testing.T) {
	recordOsmium(t, "")
	fakeJava(t, "PosUnifier", "E10_N45")
	dir := t.TempDir()
	old := filepath.Join(dir, "E10_N45.rd5")
	if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Bounds: segCell, Clip: segClip,
		Sources: []string{"/osm/x.osm.pbf"}, SegmentsDir: dir, Paths: BRouterPaths{DEMDir: t.TempDir()}})
	if err == nil || !strings.Contains(err.Error(), "PosUnifier") {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(old); string(b) != "old" {
		t.Fatalf("existing segment changed: %q", b)
	}
	noWorkDirs(t, dir)
}

func TestBuildSegmentCellRefusesBadInput(t *testing.T) {
	dir := t.TempDir()
	for _, b := range []SegmentCellBuild{
		{Cell: "E10_N45", SegmentsDir: dir},
		{Cell: "../E10_N45", Bounds: segCell, Sources: []string{"/x"}, SegmentsDir: dir},
		{Cell: "E10_N45", Sources: []string{"/x"}, SegmentsDir: dir},
	} {
		if _, err := BuildSegmentCell(context.Background(), b); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
}
