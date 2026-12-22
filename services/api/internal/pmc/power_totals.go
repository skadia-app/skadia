package pmc

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// PowerTotals summarizes the power of a recording or a part of it.
type PowerTotals struct {
	AvgW float64
	// MinW is the lowest power above 0 W.
	MaxW, MinW int
	// NormalizedW is 0 for less than 30 s of power.
	NormalizedW float64
}

// PowerTotalsOf summarizes points with filled power (activityutil.FillPower).
// ok is false without power.
func PowerTotalsOf(points []model.StreamPoint) (totals PowerTotals, ok bool) {
	totals.AvgW, ok = activityutil.MeanPower(points, activityutil.StreamPointPower)
	if !ok {
		return PowerTotals{}, false
	}
	for i := range points {
		if points[i].PowerW == nil {
			continue
		}
		w := int(*points[i].PowerW)
		totals.MaxW = max(totals.MaxW, w)
		if w > 0 && (totals.MinW == 0 || w < totals.MinW) {
			totals.MinW = w
		}
	}
	totals.NormalizedW = CalcNP(secondValues(activityutil.NewTimeline(points, activityutil.StreamPointPower)))
	return totals, true
}

// LapPower summarizes the points of a lap, which starts at start and ends
// before end. points are ordered by time.
func LapPower(points []model.StreamPoint, start, end time.Time) PowerTotals {
	at := func(t time.Time) int {
		return sort.Search(len(points), func(i int) bool { return !points[i].Time.Before(t) })
	}
	from, to := at(start), at(end)
	if from >= to {
		return PowerTotals{}
	}
	totals, _ := PowerTotalsOf(points[from:to])
	return totals
}

// ApplyDeveloperPower replaces the power totals of a parsed file and its laps by
// those of its points when the recording has a second power channel, such as a
// foot pod. The device sums up only its own channel. Of a trimmed or split
// recording the totals cover the part that data describes, the laps stay whole.
// The points stay as parsed.
func ApplyDeveloperPower(data *model.ActivityData, kind model.RecordingKind) {
	if !activityutil.HasDeveloperPower(data.Streams) {
		return
	}
	window := editor.Window{}.Within(editor.ParsedTiming(data).Window)
	points := slices.Clone(data.Streams)
	window.FillPower(points, kind)
	shown := window.Filter(points)
	if len(shown) == 0 {
		shown = points
	}
	if totals, ok := PowerTotalsOf(shown); ok {
		data.AvgPowerW, data.MaxPowerW, data.NormalizedPowerW = totals.AvgW, totals.MaxW, totals.NormalizedW
	}
	for i := range data.Laps {
		l := &data.Laps[i]
		lap := LapPower(points, l.StartTime, l.EndTime)
		l.AvgPowerW, l.MaxPowerW, l.NormalizedPowerW = int(math.Round(lap.AvgW)), lap.MaxW, int(math.Round(lap.NormalizedW))
	}
	for i := range data.SegmentLaps {
		l := &data.SegmentLaps[i]
		if l.StartTime == nil || l.TotalElapsedTimeS == nil {
			continue
		}
		lap := LapPower(points, *l.StartTime, SegmentLapEnd(l))
		l.AvgPowerW, l.MaxPowerW, l.NormalizedPowerW = positive(lap.AvgW), positive(float64(lap.MaxW)), positive(lap.NormalizedW)
	}
}

// SegmentLapEnd returns the end of a segment lap, which stores only its start
// and its elapsed time.
func SegmentLapEnd(l *model.SegmentLapRecord) time.Time {
	return l.StartTime.Add(time.Duration(*l.TotalElapsedTimeS * float64(time.Second)))
}

func positive(watts float64) *int16 {
	if watts <= 0 {
		return nil
	}
	return new(int16(math.Round(watts)))
}
