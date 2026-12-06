package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func TestClassifySource(t *testing.T) {
	cases := []struct {
		format   string
		platform bool
		want     string
	}{
		{"fit", false, classDeviceFIT},
		{"FIT", false, classDeviceFIT},
		{"gpx", false, classParserFile},
		{"tcx", false, classParserFile},
		{"fit", true, classPlatform},
		{"", false, classOther},
	}
	for _, c := range cases {
		if got := classifySource(c.format, c.platform); got != c.want {
			t.Errorf("classifySource(%q,%t)=%s want %s", c.format, c.platform, got, c.want)
		}
	}
}

func TestPauseRanges(t *testing.T) {
	base := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	ev := func(s int, typ int16) timerEvent { return timerEvent{At: at(s), EventType: typ} }

	t.Run("stop and start", func(t *testing.T) {
		got := pauseRanges([]timerEvent{ev(0, 0), ev(100, 4), ev(160, 0), ev(300, 1), ev(330, 0)}, at(400))
		want := []valuecheck.TimeRange{{Start: at(100), End: at(160)}, {Start: at(300), End: at(330)}}
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("got %v want %v", got, want)
		}
	})
	t.Run("repeated stop keeps earliest", func(t *testing.T) {
		got := pauseRanges([]timerEvent{ev(50, 1), ev(60, 4), ev(90, 0)}, at(400))
		if len(got) != 1 || got[0].Start != at(50) || got[0].End != at(90) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("trailing stop runs to window end", func(t *testing.T) {
		got := pauseRanges([]timerEvent{ev(0, 0), ev(200, 4)}, at(260))
		if len(got) != 1 || got[0].Start != at(200) || got[0].End != at(260) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("trailing stop without window end is dropped", func(t *testing.T) {
		if got := pauseRanges([]timerEvent{ev(200, 4)}, time.Time{}); len(got) != 0 {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("start without stop and zero-length ignored", func(t *testing.T) {
		if got := pauseRanges([]timerEvent{ev(0, 0), ev(10, 1), ev(10, 0)}, at(100)); len(got) != 0 {
			t.Fatalf("got %v", got)
		}
	})
}

func rec(class, product string, d, e, m valuecheck.Verdict) record {
	return record{
		Class: class, Product: product,
		Verdict: map[valuecheck.Metric]valuecheck.Verdict{
			valuecheck.MetricDistance: d, valuecheck.MetricElevation: e, valuecheck.MetricMovingTime: m,
		},
		Reason: map[valuecheck.Metric]valuecheck.RuleCode{},
	}
}

func TestTallyCountsAndPercent(t *testing.T) {
	tl := newTally()
	imp, nota, pla, unk := valuecheck.VerdictImpossible, valuecheck.VerdictNotable, valuecheck.VerdictPlausible, valuecheck.VerdictUnknown
	r1 := rec(classDeviceFIT, "vendor-a x1", imp, pla, nota)
	r1.Reason[valuecheck.MetricDistance] = valuecheck.RuleCode("dist_frozen")
	tl.add(r1)
	tl.add(rec(classDeviceFIT, "vendor-a x1", pla, pla, pla))
	tl.add(rec(classParserFile, "(no device)", unk, pla, unk))
	tl.add(rec(classParserFile, "(no device)", nota, pla, pla))

	g := tl.dims[dimClass][classParserFile]
	if g.n != 2 {
		t.Fatalf("n=%d", g.n)
	}
	c := g.metrics[valuecheck.MetricDistance]
	if c.eligible() != 1 {
		t.Fatalf("eligible=%d want 1 (unknown excluded)", c.eligible())
	}
	if p := pct(c[nota], c.eligible()); p != 100 {
		t.Fatalf("notable pct=%v", p)
	}
	if pct(1, 0) != 0 {
		t.Fatal("pct of empty whole must be 0")
	}
	if tl.reasons[valuecheck.MetricDistance]["dist_frozen"] != 1 {
		t.Fatalf("reasons=%v", tl.reasons)
	}

	var buf bytes.Buffer
	tl.write(&buf)
	out := buf.String()
	for _, want := range []string{"activities checked: 4", "== distance by source_class", "== moving_time by device_product", "vendor-a x1", "dist_frozen"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	// Larger group first.
	if strings.Index(out, "device_fit") > strings.Index(out, "parser_gpx_tcx") {
		t.Errorf("tie on size must order by name:\n%s", out)
	}
}

func TestSortedKeysOrder(t *testing.T) {
	gs := map[string]*group{"b": {n: 1}, "a": {n: 1}, "c": {n: 5}}
	got := sortedKeys(gs)
	if strings.Join(got, ",") != "c,a,b" {
		t.Fatalf("got %v", got)
	}
}

func TestFormatResult(t *testing.T) {
	file := 1000.0
	r := valuecheck.Result{
		AlgorithmVersion: 1,
		Distance: valuecheck.MetricResult{
			Metric: valuecheck.MetricDistance, Verdict: valuecheck.VerdictImpossible,
			Eligibility: valuecheck.MetricEligibility{Status: valuecheck.EligibilityChecked},
			FileValue:   &file, Replacement: valuecheck.SourceGPS,
			ReasonCode:   "dist_frozen",
			ReasonParams: map[string]float64{"b": 2, "a": 1},
			Candidates: []valuecheck.Candidate{
				{Source: valuecheck.SourceGPS, Value: 1500, Quality: valuecheck.Quality{Tier: valuecheck.TierGood}},
			},
			Rules: []valuecheck.RuleHit{{Rule: "dist_frozen", Hard: true}},
		},
	}
	out := formatResult("id-1", r)
	for _, want := range []string{
		"activity id-1", "distance: verdict=impossible eligibility=checked file=1000.0",
		"reason=dist_frozen {a=1.0 b=2.0}", "candidate gps value=1500.0 quality=good", "rule dist_frozen hard=true",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if out != formatResult("id-1", r) {
		t.Error("formatting must be deterministic")
	}
}

func TestDeviceLabel(t *testing.T) {
	pid := int32(42)
	cases := []struct {
		name, product, manufacturer string
		productID                   *int32
		want                        string
	}{
		// The stored product name is used as is: it usually already names
		// the manufacturer, and the manufacturer column can come from a
		// different recording of the same serial number.
		{"product name", "Vendor X1", "Vendor", &pid, "Vendor X1"},
		{"product name without manufacturer", "X1", "Other", nil, "X1"},
		{"no product name", "", "Vendor", &pid, "Vendor #42"},
		{"manufacturer only", "", "Vendor", nil, "Vendor"},
		{"no device", "", "", nil, noDeviceLabel},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := deviceLabel(c.product, c.manufacturer, c.productID); got != c.want {
				t.Fatalf("deviceLabel=%q want %q", got, c.want)
			}
		})
	}
}

func TestTallySourceDeviceDimension(t *testing.T) {
	tl := newTally()
	r := rec(classDeviceFIT, "Vendor X1", valuecheck.VerdictPlausible, valuecheck.VerdictPlausible, valuecheck.VerdictPlausible)
	r.SourceDevice = "X1 recorded"
	tl.add(r)
	if g := tl.dims[dimSourceDevice]["X1 recorded"]; g == nil || g.n != 1 {
		t.Fatalf("source_device group missing: %v", tl.dims[dimSourceDevice])
	}
	var buf bytes.Buffer
	tl.write(&buf)
	if !strings.Contains(buf.String(), "== distance by source_device") {
		t.Errorf("output missing source_device tables:\n%s", buf.String())
	}
}

func TestWindowStatus(t *testing.T) {
	base := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	times := func(secs ...int) []time.Time {
		out := make([]time.Time, len(secs))
		for i, s := range secs {
			out[i] = at(s)
		}
		return out
	}
	cases := []struct {
		name       string
		start, end time.Time
		points     []time.Time
		want       string
	}{
		{"inside", at(0), at(3600), times(0, 1800, 3600), windowOK},
		{"short trim margin", at(60), at(3600), times(0, 1800, 3600), windowOK},
		{"stream far beyond the end", at(0), at(7), times(0, 5, 7200), windowPointsOutside},
		{"stream far before the start", at(3600), at(7200), times(0, 3600, 7200), windowPointsOutside},
		{"zero-length window", at(0), at(0), times(0), windowZero},
		{"no end", at(0), time.Time{}, times(0, 7200), windowOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := windowStatus(c.start, c.end, c.points); got != c.want {
				t.Fatalf("windowStatus = %s, want %s", got, c.want)
			}
		})
	}
}
