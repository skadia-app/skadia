package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func TestEffectiveLineStatus(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		name string
		l    effectiveLine
		want string
	}{
		{"equal", effectiveLine{Distance: valuecheck.SourceGPS, PlannedM: f(16300), DerivedM: f(16300.4), PlannedMaxMS: f(2.5), DerivedMaxMS: f(2.5)}, effStatusOK},
		{"relative distance tolerance", effectiveLine{Distance: valuecheck.SourceGroup, PlannedM: f(20000), DerivedM: f(20015), PlannedMaxMS: f(2.5), DerivedMaxMS: f(2.5)}, effStatusOK},
		{"distance off", effectiveLine{Distance: valuecheck.SourceGPS, PlannedM: f(16300), DerivedM: f(16200), PlannedMaxMS: f(2.5), DerivedMaxMS: f(2.5)}, effStatusDiff},
		{"speed off", effectiveLine{Distance: valuecheck.SourceGPS, PlannedM: f(16300), DerivedM: f(16300), PlannedMaxMS: f(2.5), DerivedMaxMS: f(2.6)}, effStatusDiff},
		{"nothing derived", effectiveLine{Distance: valuecheck.SourceGPS, PlannedM: f(16300)}, effStatusDiff},
		{"no planned value", effectiveLine{Distance: valuecheck.SourceGPS}, effStatusNoValue},
		{"dem only", effectiveLine{Distance: valuecheck.SourceFile, DEM: true}, effStatusOK},
	} {
		if got := c.l.status(); got != c.want {
			t.Errorf("%s: status %s, want %s", c.name, got, c.want)
		}
	}
}

func TestWriteEffectiveReport(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	lines := []*effectiveLine{
		{ID: "b-activity", Distance: valuecheck.SourceGPS, PlannedM: f(1000), DerivedM: f(990),
			PlannedMaxMS: f(3), DerivedMaxMS: f(3), Rows: 2000, OutsideWindow: 12, Stale: true, LoadMS: 4, DeriveMS: 2},
		{ID: "a-activity", Distance: valuecheck.SourceGroup, PlannedM: f(5000), DerivedM: f(5000),
			PlannedMaxMS: f(2), DerivedMaxMS: f(2.0001), Rows: 1000, LoadMS: 2, DeriveMS: 1},
	}
	var buf bytes.Buffer
	writeEffectiveReport(&buf, lines)
	out := buf.String()
	for _, want := range []string{
		"== effective stream consistency (2 activities) ==",
		"status: ok=1 mismatch=1 no_value=0",
		"derivation: 3000 rows, 3.0 ms total, 1.00 us/row mean, 1.00 us/row max",
		"-10.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "a-activity") > strings.Index(out, "b-activity") {
		t.Errorf("rows not sorted by id:\n%s", out)
	}
	var mismatch string
	for l := range strings.SplitSeq(out, "\n") {
		if strings.Contains(l, "b-activity") {
			mismatch = l
		}
	}
	for _, want := range []string{"gps", "990.0", "12", "true", effStatusDiff} {
		if !strings.Contains(mismatch, want) {
			t.Errorf("mismatch row lacks %q: %s", want, mismatch)
		}
	}
	// The original order is left alone.
	if lines[0].ID != "b-activity" {
		t.Errorf("input reordered")
	}
}
