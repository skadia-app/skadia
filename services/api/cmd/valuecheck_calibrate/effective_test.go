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

func TestLapStatus(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	tiled := func(sum *float64) *lapLine { return &lapLine{Laps: 3, Ranged: 3, SumM: sum} }
	for _, c := range []struct {
		name    string
		planned *float64
		laps    *lapLine
		want    string
	}{
		{"tiles exactly", f(12000), tiled(f(12000.000001)), lapStatusOK},
		{"tiles but off", f(12000), tiled(f(12000.1)), lapStatusDiff},
		{"rows left out", f(12000), &lapLine{Laps: 3, Ranged: 3, SumM: f(11900), Uncovered: 40}, lapStatusUntiled},
		{"lap without range", f(12000), &lapLine{Laps: 3, WithoutStart: 1, Ranged: 2, SumM: f(8000)}, lapStatusUntiled},
		{"nothing adjusted", f(12000), &lapLine{Laps: 3, Ranged: 3}, lapStatusUnchanged},
		{"no planned value", nil, tiled(f(12000)), lapStatusUnchanged},
	} {
		l := effectiveLine{Distance: valuecheck.SourceGPS, PlannedM: c.planned, Laps: c.laps}
		if got := l.lapStatus(); got != c.want {
			t.Errorf("%s: lap status %s, want %s", c.name, got, c.want)
		}
	}
}

func TestWriteLapReport(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	lines := []*effectiveLine{
		{ID: "c-activity", Distance: valuecheck.SourceGPS, PlannedM: f(1000), DerivedM: f(1000)},
		{ID: "b-activity", Distance: valuecheck.SourceGroup, PlannedM: f(5000), DerivedM: f(5000),
			Laps: &lapLine{Laps: 4, WithoutStart: 1, Ranged: 3, SumM: f(3750), Uncovered: 0}},
		{ID: "a-activity", Distance: valuecheck.SourceGPS, PlannedM: f(2000), DerivedM: f(2000.5),
			Laps: &lapLine{Laps: 2, Ranged: 2, SumM: f(2000.5)}},
	}
	var buf bytes.Buffer
	writeEffectiveReport(&buf, lines)
	out := buf.String()
	_, laps, ok := strings.Cut(out, "== device lap consistency (2 activities with laps) ==")
	if !ok {
		t.Fatalf("report lacks the lap section:\n%s", out)
	}
	if strings.Contains(laps, "c-activity") {
		t.Errorf("line without laps listed:\n%s", laps)
	}
	if strings.Index(laps, "a-activity") > strings.Index(laps, "b-activity") {
		t.Errorf("lap rows not sorted by id:\n%s", laps)
	}
	if want := "lap status: ok=0 mismatch=1 untiled=1 unadjusted=0; laps without start_time: 1"; !strings.Contains(laps, want) {
		t.Errorf("lap section lacks %q:\n%s", want, laps)
	}
	rows := map[string]string{}
	for l := range strings.SplitSeq(laps, "\n") {
		if id, _, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			rows[id] = l
		}
	}
	for id, wants := range map[string][]string{
		// Delta to the planned value, relative delta, zero delta to the
		// derived total: a stale gps total, not a lap defect.
		"a-activity": {"2000.500", "+0.500", "2.5e-04", "+0.000", lapStatusDiff},
		"b-activity": {"group", "4", "1", "3", "-1250.000", lapStatusUntiled},
	} {
		for _, want := range wants {
			if !strings.Contains(rows[id], want) {
				t.Errorf("%s row lacks %q: %s", id, want, rows[id])
			}
		}
	}

	buf.Reset()
	writeLapReport(&buf, lines[:1])
	if got := buf.String(); !strings.Contains(got, "(0 activities with laps)") || strings.Contains(got, "lap status") {
		t.Errorf("empty lap section: %q", got)
	}
}
