package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestFormatDEMCoverage(t *testing.T) {
	got := formatDEMCoverage(&demCoverageLine{Status: database.DEMCoveragePartial, Pct: 42.5, Tested: 80, Points: 3000, MS: 3.25})
	want := "  dem coverage: partial 42.5% (tested 80 of 3000 gps rows, 3.2 ms)\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestMSStats(t *testing.T) {
	if m, p, x := msStats(nil); m != 0 || p != 0 || x != 0 {
		t.Fatalf("empty: %v %v %v", m, p, x)
	}
	if m, p, x := msStats([]float64{4, 1, 3, 2}); m != 2.5 || p != 4 || x != 4 {
		t.Fatalf("even: %v %v %v", m, p, x)
	}
	ms := make([]float64, 0, 20)
	for i := range 20 {
		ms = append(ms, float64(20-i))
	}
	// Nearest rank: the 19th of 20 sorted values.
	if m, p, x := msStats(ms); m != 10.5 || p != 19 || x != 20 {
		t.Fatalf("20 values: %v %v %v", m, p, x)
	}
}

func TestDEMCoverageTallyWrite(t *testing.T) {
	var ct demCoverageTally
	for _, l := range []*demCoverageLine{
		{Status: database.DEMCoverageComplete, Pct: 100, Tested: 90, Points: 3000, MS: 4},
		{Status: database.DEMCoverageComplete, Pct: 100, Tested: 1900, Points: 52000, MS: 40},
		{Status: database.DEMCoveragePartial, Pct: 12.5, Tested: 40, Points: 1200, MS: 2},
		{Status: database.DEMCoveragePartial, Pct: 95, Tested: 400, Points: 21000, MS: 12},
		{Status: database.DEMCoverageNone, Tested: 10, Points: 400, MS: 1},
		{Status: database.DEMCoverageNoGPS},
	} {
		ct.add(l)
	}
	var b bytes.Buffer
	ct.write(&b, "4:17")
	out := b.String()
	for _, want := range []string{
		"== elevation model coverage (6 activities, usable tiles 4:17) ==",
		"complete  2  33.3",
		"partial   2  33.3",
		"none      1  16.7",
		"no_gps    1  16.7",
		"partial by covered share: < 25% 1 | 25-50% 0 | 50-75% 0 | 75-90% 0 | >= 90% 1",
		"largest stream: 52000 gps rows, 1900 tested, complete, 40.0 ms",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// Bands: < 5k holds 3000, 1200, 400 and the no_gps line (0 rows);
	// 20k-50k holds 21000; >= 50k holds 52000; 5k-20k is empty.
	lines := strings.Split(out, "\n")
	band := func(label string) []string {
		for _, l := range lines {
			f := strings.Fields(l)
			if strings.Join(f[:min(len(f), len(strings.Fields(label)))], " ") == label {
				return f[len(strings.Fields(label)):]
			}
		}
		t.Fatalf("no band %q in\n%s", label, out)
		return nil
	}
	for label, want := range map[string]string{
		"< 5k":    "4 1.5 4.0 4.0",
		"5k-20k":  "0 0.0 0.0 0.0",
		"20k-50k": "1 12.0 12.0 12.0",
		">= 50k":  "1 40.0 40.0 40.0",
		"all":     "6 3.0 40.0 40.0",
	} {
		if got := strings.Join(band(label), " "); got != want {
			t.Errorf("band %s: got %q want %q", label, got, want)
		}
	}
}

func TestDEMCoverageTallyWriteEmpty(t *testing.T) {
	var ct demCoverageTally
	var b bytes.Buffer
	ct.write(&b, "0:0")
	out := b.String()
	if strings.Contains(out, "largest stream") || strings.Contains(out, "partial by covered share") {
		t.Fatalf("empty tally printed details:\n%s", out)
	}
	if !strings.Contains(out, "(0 activities, usable tiles 0:0)") {
		t.Fatalf("header missing:\n%s", out)
	}
}
