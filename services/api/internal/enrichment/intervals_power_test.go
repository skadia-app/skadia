package enrichment

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func fillIntervalPower(pts []intervalStream, merged bool) {
	activityutil.FillPower(pts, model.RecordingKind{Merged: merged},
		func(p *intervalStream) (time.Time, **float64) { return p.T, &p.PowerW }, nil)
}

// A coasting phase inside an interval session is recovery. Earlier FIT imports
// left it empty; it must not take over the power of the effort before it.
func TestExtractSignalTreatsDroppedZerosAsCoasting(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	pts := make([]intervalStream, 300)
	for i := range pts {
		pts[i] = intervalStream{T: start.Add(time.Duration(i) * time.Second)}
		if i < 60 || i >= 240 { // 60 % without a sample
			pts[i].PowerW = new(250.0)
		}
	}
	fillIntervalPower(pts, false)
	signal := extractSignal(pts, false)
	if signal == nil {
		t.Fatal("no power signal")
	}
	if signal[30] < 249 || signal[150] != 0 {
		t.Fatalf("effort/coasting = %.0f/%.0f W, want 250/0", signal[30], signal[150])
	}

	segs := []intervalSegment{{startIdx: 100, endIdx: 199, startT: pts[100].T, endT: pts[199].T}}
	got := classifySegments(segs, signal, pts)[0]
	if got.avgPower == nil || *got.avgPower != 0 {
		t.Errorf("coasting segment average = %v, want 0 W", got.avgPower)
	}
}

// In a merged activity the empty points belong to another device.
func TestExtractSignalBridgesMergedActivity(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	pts := make([]intervalStream, 300)
	for i := range pts {
		pts[i] = intervalStream{T: start.Add(time.Duration(i) * time.Second)}
		if i%3 != 0 {
			pts[i].PowerW = new(250.0)
		}
	}
	fillIntervalPower(pts, true)
	signal := extractSignal(pts, false)
	if signal == nil || signal[150] < 249 {
		t.Fatalf("signal = %v, want a constant 250 W", signal)
	}
}

// Some devices write a second row per second without power.
func TestExtractSignalTakesRowsOfOneTimeTogether(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	pts := make([]intervalStream, 300)
	for i := range pts {
		pts[i] = intervalStream{T: start.Add(time.Duration(i/2) * time.Second)}
		if i%2 == 0 {
			pts[i].PowerW = new(250.0)
		}
	}
	fillIntervalPower(pts, false)
	signal := extractSignal(pts, false)
	if signal == nil || signal[150] < 249 {
		t.Fatalf("signal = %v, want a constant 250 W", signal)
	}
}

// Whether an import kept the zeros does not decide if power is a usable signal:
// it needs pedalling in more than a quarter of the points.
func TestExtractSignalNeedsPedalling(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for name, coasting := range map[string]*float64{"recorded zeros": new(0.0), "dropped zeros": nil} {
		for pedalling, want := range map[int]bool{74: false, 77: true} {
			pts := make([]intervalStream, 300)
			for i := range pts {
				pts[i] = intervalStream{T: start.Add(time.Duration(i) * time.Second), PowerW: coasting}
				if i < pedalling {
					pts[i].PowerW = new(250.0)
				}
			}
			fillIntervalPower(pts, false)
			if got := extractSignal(pts, false) != nil; got != want {
				t.Errorf("%s, %d of 300 points above 0 W: signal = %v, want %v", name, pedalling, got, want)
			}
		}
	}
}
