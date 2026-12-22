package pmc

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The device sums up only its own power. Where the foot pod applies, the totals
// of the activity and its laps come from the points.
func TestApplyDeveloperPower(t *testing.T) {
	start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	parsed := func(footPod bool) *model.ActivityData {
		data := &model.ActivityData{AvgPowerW: 300, MaxPowerW: 320, NormalizedPowerW: 310,
			Laps: []model.LapRecord{
				{StartTime: start, EndTime: start.Add(60 * time.Second), AvgPowerW: 300, MaxPowerW: 320, NormalizedPowerW: 310},
				{StartTime: start.Add(60 * time.Second), EndTime: start.Add(120 * time.Second), AvgPowerW: 300, MaxPowerW: 320, NormalizedPowerW: 310},
			},
			SegmentLaps: []model.SegmentLapRecord{{StartTime: new(start), TotalElapsedTimeS: new(60.0), AvgPowerW: new(int16(300))}, {}},
		}
		for i := range 120 {
			p := model.StreamPoint{Time: start.Add(time.Duration(i) * time.Second), PowerW: new(int16(300))}
			if footPod {
				p.DeveloperFields = map[string]any{"Power": uint16(200 + i/60*50)}
			}
			data.Streams = append(data.Streams, p)
		}
		return data
	}

	data := parsed(true)
	ApplyDeveloperPower(data, model.RecordingKind{OnFoot: true})
	if data.AvgPowerW != 225 || data.MaxPowerW != 250 || data.NormalizedPowerW < 225 || data.NormalizedPowerW > 250 {
		t.Errorf("activity: %v, %v, %v", data.AvgPowerW, data.MaxPowerW, data.NormalizedPowerW)
	}
	for i, want := range []int{200, 250} {
		if l := data.Laps[i]; l.AvgPowerW != want || l.MaxPowerW != want || l.NormalizedPowerW != want {
			t.Errorf("lap %d: %d, %d, %d, want %d", i, l.AvgPowerW, l.MaxPowerW, l.NormalizedPowerW, want)
		}
	}
	if w := data.SegmentLaps[0].AvgPowerW; w == nil || *w != 200 {
		t.Errorf("segment lap: %v, want 200", w)
	}
	if *data.Streams[0].PowerW != 300 {
		t.Error("the parsed points changed")
	}

	// Trimmed to the first lap: the totals follow, the laps stay whole.
	data = parsed(true)
	data.StartedAt, data.EndedAt = start, start.Add(59*time.Second)
	ApplyDeveloperPower(data, model.RecordingKind{OnFoot: true})
	if data.AvgPowerW != 200 || data.Laps[1].AvgPowerW != 250 {
		t.Errorf("trimmed: activity %v, second lap %d", data.AvgPowerW, data.Laps[1].AvgPowerW)
	}

	data = parsed(false)
	ApplyDeveloperPower(data, model.RecordingKind{OnFoot: true})
	if data.AvgPowerW != 300 || data.Laps[1].AvgPowerW != 300 {
		t.Error("without a second channel the totals of the device stay")
	}
}
