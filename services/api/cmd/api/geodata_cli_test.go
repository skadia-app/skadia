package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

func TestGeodataAdoptCLI_RequiresDryRun(t *testing.T) {
	if code := runGeodataAdoptCLI(nil); code != 2 {
		t.Fatalf("exit code = %d", code)
	}
	if code := runGeodataAdoptCLI([]string{"--bogus"}); code != 2 {
		t.Fatalf("exit code = %d", code)
	}
}

func TestGeodataAdoptCLI_Report(t *testing.T) {
	clean := geodata.Adoption{
		Sources: []geodata.Source{{ID: "testland", State: geodata.SourceKnown}},
		Areas: []geodata.Area{{ID: "testland", Label: "Testland", DesiredRev: 1, AppliedRev: 1,
			BBox:     geodata.BBox{MinLon: 1, MinLat: 2, MaxLon: 3, MaxLat: 4},
			Features: []geodata.Feature{geodata.FeatureOSMData}}},
	}
	var buf bytes.Buffer
	if n := writeAdoptionReport(&buf, clean); n != 0 {
		t.Fatalf("clean adoption: %d problems\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "PENDING WORK: 0 areas; PROBLEMS: 0") {
		t.Fatalf("report:\n%s", buf.String())
	}

	bad := clean
	bad.Areas = []geodata.Area{{ID: "x", Label: "X", DesiredRev: 2, AppliedRev: 1,
		BBox:     geodata.BBox{MinLon: 3, MinLat: 2, MaxLon: 1, MaxLat: 4},
		Features: []geodata.Feature{geodata.FeatureCoverage}}}
	bad.Skipped = []geodata.AdoptionSkip{{RegionID: "y", Reason: geodata.SkipNoRows}}
	buf.Reset()
	if n := writeAdoptionReport(&buf, bad); n != 4 {
		t.Fatalf("problems = %d, want pending + bbox + requirement + skipped\n%s", n, buf.String())
	}
}
