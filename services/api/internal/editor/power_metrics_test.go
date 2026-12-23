package editor

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMetricsFromStreamsCountsFreewheeling(t *testing.T) {
	for name, coasting := range map[string]*int16{"recorded zero": new(int16(0)), "dropped by earlier imports": nil} {
		t.Run(name, func(t *testing.T) {
			pts := windowPoints(0, 10, 20, 30)
			pts[0].PowerW, pts[3].PowerW = new(int16(300)), new(int16(100))
			pts[1].PowerW, pts[2].PowerW = coasting, coasting
			activityutil.FillStreamPower(pts, model.RecordingKind{})
			m := MetricsFromStreams(pts)
			if m.AvgPW == nil || *m.AvgPW != 100 || m.MaxPW == nil || *m.MaxPW != 300 {
				t.Fatalf("avg/max power = %v/%v, want 100/300", m.AvgPW, m.MaxPW)
			}
		})
	}
}

func TestMetricsFromStreamsWithoutPower(t *testing.T) {
	zeros := windowPoints(0, 10)
	zeros[0].PowerW, zeros[1].PowerW = new(int16(0)), new(int16(0))
	for name, pts := range map[string][]model.StreamPoint{"no samples": windowPoints(0, 10), "only zeros": zeros} {
		activityutil.FillStreamPower(pts, model.RecordingKind{})
		if m := MetricsFromStreams(pts); m.AvgPW != nil || m.MaxPW != nil {
			t.Errorf("%s: avg/max power = %v/%v, want none", name, m.AvgPW, m.MaxPW)
		}
	}
}
