package osm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
				if err := os.WriteFile(filepath.Join(out, c+".rd5"), []byte("built-"+c), 0o644); err != nil {
					return err
				}
			}
		}
		return nil
	}
	t.Cleanup(func() { runJava = old })
	return &got, &in
}

func noWorkDirs(t *testing.T, dir string) {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, SegmentBuildWorkPrefix+"*"))
	if len(m) > 0 {
		t.Errorf("work dirs left: %v", m)
	}
}

var segClip = ExtractBBox{MinLon: 9.9, MinLat: 44.9, MaxLon: 15.1, MaxLat: 50.1}

func TestBuildSegmentCellKeepsOnlyTheTargetCell(t *testing.T) {
	osmium := recordOsmium(t, "")
	java, input := fakeJava(t, "", "E10_N45", "E5_N45", "E15_N45")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "E10_N45.rd5"), []byte("downloaded full cell, much larger"), 0o644); err != nil {
		t.Fatal(err)
	}
	var last [2]int64
	res, err := BuildSegmentCell(context.Background(), SegmentCellBuild{
		Cell: "E10_N45", Clip: segClip, Sources: []string{"/osm/a-latest.osm.pbf", "/osm/b-latest.osm.pbf"},
		SegmentsDir: dir, Paths: BRouterPaths{ProfilesDir: "/profiles", DEMDir: t.TempDir()},
		Progress: func(d, n int64) { last = [2]int64{d, n} },
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if res.NoData || res.Bytes != int64(len("built-E10_N45")) {
		t.Fatalf("result %+v", res)
	}
	// The smaller local build replaces the existing file (no size guard).
	if b, _ := os.ReadFile(filepath.Join(dir, "E10_N45.rd5")); string(b) != "built-E10_N45" {
		t.Fatalf("segment content %q", b)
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
	if _, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Clip: segClip,
		Sources: []string{"/osm/x.osm.pbf"}, SegmentsDir: dir, Paths: BRouterPaths{DEMDir: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if len(*osmium) != 1 || (*osmium)[0][0] != "extract" || filepath.Base(*input) != "clip-0.osm.pbf" {
		t.Fatalf("osmium %v, input %s", *osmium, *input)
	}
}

func TestBuildSegmentCellWithoutDataInTheCell(t *testing.T) {
	recordOsmium(t, "")
	fakeJava(t, "", "E5_N45")
	dir := t.TempDir()
	res, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Clip: segClip,
		Sources: []string{"/osm/x.osm.pbf"}, SegmentsDir: dir, Paths: BRouterPaths{DEMDir: t.TempDir()}})
	if err != nil || !res.NoData {
		t.Fatalf("result %+v, %v", res, err)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.rd5")); len(m) != 0 {
		t.Fatalf("segments written: %v", m)
	}
	noWorkDirs(t, dir)
}

func TestBuildSegmentCellFailureKeepsTheExistingFile(t *testing.T) {
	recordOsmium(t, "")
	fakeJava(t, "PosUnifier", "E10_N45")
	dir := t.TempDir()
	old := filepath.Join(dir, "E10_N45.rd5")
	if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := BuildSegmentCell(context.Background(), SegmentCellBuild{Cell: "E10_N45", Clip: segClip,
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
		{Cell: "../E10_N45", Sources: []string{"/x"}, SegmentsDir: dir},
	} {
		if _, err := BuildSegmentCell(context.Background(), b); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
}
