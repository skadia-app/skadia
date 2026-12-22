package osm

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// brouterStackDirEnv names the directory of the router smoke test
// (scripts/brouter_stack_internal/test.sh). It holds profiles/ as installed
// for the router; the test writes segments-match/ and segments-mismatch/.
const brouterStackDirEnv = "SKADIA_BROUTER_STACK_DIR"

// syntheticStreetGrid returns OSM XML of a square grid of size*size nodes
// around 2.5°/2.5°, in the open sea, so that it can never be mistaken for
// real map data. Rows are streets, columns are tracks.
func syntheticStreetGrid(size int) string {
	const origin, step = 2.5, 0.002
	const attrs = `version="1" timestamp="2026-01-01T00:00:00Z"`
	node := func(row, col int) int { return 1 + row*size + col }
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<osm version=\"0.6\" generator=\"synthetic\">\n")
	for row := range size {
		for col := range size {
			fmt.Fprintf(&b, "<node id=\"%d\" %s lat=\"%.6f\" lon=\"%.6f\"/>\n",
				node(row, col), attrs, origin+float64(row)*step, origin+float64(col)*step)
		}
	}
	way := func(id int, highway string, ref func(i int) int) {
		fmt.Fprintf(&b, "<way id=\"%d\" %s>", id, attrs)
		for i := range size {
			fmt.Fprintf(&b, "<nd ref=\"%d\"/>", ref(i))
		}
		fmt.Fprintf(&b, "<tag k=\"highway\" v=\"%s\"/><tag k=\"surface\" v=\"asphalt\"/></way>\n", highway)
	}
	// osmium wants the ways in order of their ids: all rows, then all columns.
	for row := range size {
		way(1000+row, "residential", func(col int) int { return node(row, col) })
	}
	for col := range size {
		way(2000+col, "track", func(row int) int { return node(row, col) })
	}
	b.WriteString("</osm>\n")
	return b.String()
}

// TestBRouterStackSegments builds the segments of the router smoke test with
// the segment builder of the API image: one with the installed lookups.dat
// and one with a copy that differs in the lookup version only, which the
// router must refuse. It runs inside the API image (osmium, java and the
// builder's jar); without the environment variable it is skipped.
func TestBRouterStackSegments(t *testing.T) {
	dir := os.Getenv(brouterStackDirEnv)
	if dir == "" {
		t.Skipf("%s not set", brouterStackDirEnv)
	}
	installed := filepath.Join(dir, "profiles")
	lookups, err := os.ReadFile(filepath.Join(installed, "lookups.dat"))
	if err != nil {
		t.Fatal(err)
	}
	version := regexp.MustCompile(`(?m)^---lookupversion:\d+`)
	if n := len(version.FindAll(lookups, -1)); n != 1 {
		t.Fatalf("lookups.dat has %d lookup version lines, want 1", n)
	}

	other := t.TempDir()
	for _, name := range []string{"all.brf", "trekking.brf", "softaccess.brf"} {
		b, err := os.ReadFile(filepath.Join(installed, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	changed := version.ReplaceAll(lookups, []byte("---lookupversion:10"))
	if bytes.Equal(changed, lookups) {
		t.Fatal("the installed lookups.dat has version 10 itself")
	}
	if err := os.WriteFile(filepath.Join(other, "lookups.dat"), changed, 0o644); err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(t.TempDir(), "grid.osm")
	if err := os.WriteFile(source, []byte(syntheticStreetGrid(6)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ segments, profiles string }{
		{"segments-match", installed},
		{"segments-mismatch", other},
	} {
		res, err := BuildSegmentCell(t.Context(), SegmentCellBuild{
			Cell:        "E0_N0",
			Bounds:      ExtractBBox{MinLon: 0, MinLat: 0, MaxLon: 5, MaxLat: 5},
			Clip:        ExtractBBox{MinLon: -0.1, MinLat: -0.1, MaxLon: 5.1, MaxLat: 5.1},
			Sources:     []string{source},
			SegmentsDir: filepath.Join(dir, c.segments),
			Paths:       BRouterPaths{ProfilesDir: c.profiles, DEMDir: t.TempDir()},
		})
		if err != nil {
			t.Fatalf("%s: %v", c.segments, err)
		}
		if res.NoData || res.Bytes == 0 {
			t.Fatalf("%s: no segment built: %+v", c.segments, res)
		}
	}
}
