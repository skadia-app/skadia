package tcximport

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// buildMovingTimeTestTCX returns a synthetic one-lap TCX file of the given
// sport with a trackpoint every 10 s for trackSecs. With withSpeed the points
// carry 3 m/s for the first half and 0.3 m/s after it; without, they carry
// only a heart rate. lapSecs is written as the lap's TotalTimeSeconds.
func buildMovingTimeTestTCX(sport string, lapSecs, trackSecs int, withSpeed bool) string {
	start := time.Date(2021, 4, 18, 9, 0, 0, 0, time.UTC)
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2">
<Activities>`)
	fmt.Fprintf(&sb, `<Activity Sport="%s"><Id>%s</Id><Creator><Name>synthetic</Name></Creator>`, sport, start.Format(time.RFC3339))
	fmt.Fprintf(&sb, `<Lap StartTime="%s"><TotalTimeSeconds>%d</TotalTimeSeconds><DistanceMeters>1980</DistanceMeters><Track>`,
		start.Format(time.RFC3339), lapSecs)
	for off := 0; off <= trackSecs; off += 10 {
		fmt.Fprintf(&sb, `<Trackpoint><Time>%s</Time><HeartRateBpm><Value>120</Value></HeartRateBpm>`,
			start.Add(time.Duration(off)*time.Second).Format(time.RFC3339))
		if withSpeed {
			v := 3.0
			if off > trackSecs/2 {
				v = 0.3
			}
			fmt.Fprintf(&sb, `<Extensions><TPX xmlns="http://www.garmin.com/xmlschemas/ActivityExtension/v2"><Speed>%.1f</Speed></TPX></Extensions>`, v)
		}
		sb.WriteString(`</Trackpoint>`)
	}
	sb.WriteString(`</Track></Lap></Activity></Activities></TrainingCenterDatabase>`)
	return sb.String()
}

// A TCX file of sport "Other" is parsed with the placeholder sport's
// threshold, which counts the 0.3 m/s stretch. When the final sport is
// applied (a platform sport, a kept or manual sport on reprocess), moving
// time follows that sport's threshold, bounded by the lap time.
func TestParseTCX_MovingTimeFollowsFinalSport(t *testing.T) {
	data, err := ParseTCX(strings.NewReader(buildMovingTimeTestTCX("Other", 1200, 1200, true)), "other.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	if data.SportType != "generic" {
		t.Fatalf("SportType = %q, want generic", data.SportType)
	}
	if data.ElapsedTimeS != 1200 || data.MovingTimeS != 1200 {
		t.Fatalf("parsed elapsed/moving = %d/%d, want 1200/1200", data.ElapsedTimeS, data.MovingTimeS)
	}

	activityutil.RecomputeMovingTimeForSport(data, "running", "")
	if data.MovingTimeS != 600 {
		t.Fatalf("running MovingTimeS = %d, want 600", data.MovingTimeS)
	}

	activityutil.RecomputeMovingTimeForSport(data, "generic", "")
	if data.MovingTimeS != 1200 {
		t.Fatalf("generic MovingTimeS = %d, want 1200", data.MovingTimeS)
	}
}

// A lap may keep running after the track ends. Moving time stays bounded
// by record coverage.
func TestParseTCX_MovingTimeCappedAtCoverage(t *testing.T) {
	data, err := ParseTCX(strings.NewReader(buildMovingTimeTestTCX("Running", 3600, 1800, false)), "capped.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	if data.ElapsedTimeS != 3600 || timerSeconds(data.TimerTimeS) != 3600 {
		t.Fatalf("elapsed=%d timer=%v, want 3600 each", data.ElapsedTimeS, data.TimerTimeS)
	}
	if data.MovingTimeS != 1800 {
		t.Fatalf("MovingTimeS = %d, want 1800 (capped at coverage)", data.MovingTimeS)
	}

	activityutil.RecomputeMovingTimeForSport(data, "walking", "")
	if data.MovingTimeS != 1800 {
		t.Fatalf("recomputed MovingTimeS = %d, want 1800", data.MovingTimeS)
	}
}

func TestParseTCX_MovingTimeOrigin(t *testing.T) {
	// Lap time without speed or positions in the track: the device timer stands.
	data, err := ParseTCX(strings.NewReader(buildMovingTimeTestTCX("Running", 600, 600, false)), "a.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	o := data.TotalsOrigins
	if o.MovingTime != model.OriginDeviceSession || o.Distance != model.OriginParserDerived || o.Elevation != model.OriginParserDerived {
		t.Fatalf("origins = %+v, want device_session moving time, parser_derived totals", o)
	}

	// The slow second half lowers the lap time through the stream.
	data, err = ParseTCX(strings.NewReader(buildMovingTimeTestTCX("Running", 1200, 1200, true)), "b.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	if data.TotalsOrigins.MovingTime != model.OriginStreamMin {
		t.Fatalf("moving origin = %q (moving %d), want stream_min", data.TotalsOrigins.MovingTime, data.MovingTimeS)
	}
}

func TestParseTCX_TimedTrackIncludesPause(t *testing.T) {
	raw := `<TrainingCenterDatabase><Activities><Activity Sport="Running">
<Id>2022-10-10T07:10:00Z</Id>
<Lap StartTime="2022-10-10T07:10:00Z"><TotalTimeSeconds>8640</TotalTimeSeconds>
<Track><Trackpoint><Time>2022-10-10T07:10:00Z</Time></Trackpoint>
<Trackpoint><Time>2022-10-10T07:12:00Z</Time></Trackpoint></Track>
<Track><Trackpoint><Time>2022-10-10T09:32:00Z</Time></Trackpoint>
<Trackpoint><Time>2022-10-10T09:34:00Z</Time></Trackpoint></Track>
</Lap></Activity></Activities></TrainingCenterDatabase>`
	data, err := ParseTCX(strings.NewReader(raw), "pause.tcx")
	if err != nil {
		t.Fatal(err)
	}
	if data.ElapsedTimeS != 8640 || timerSeconds(data.TimerTimeS) != 8640 || data.MovingTimeS != 240 || data.Laps[0].TotalElapsedTimeS != 8640 {
		t.Fatalf("elapsed=%d moving=%d lap=%f", data.ElapsedTimeS, data.MovingTimeS, data.Laps[0].TotalElapsedTimeS)
	}
	activityutil.RecomputeMovingTimeForSport(data, "cycling", "")
	if data.MovingTimeS != 240 {
		t.Fatalf("recomputed moving=%d, want 240", data.MovingTimeS)
	}
}

func TestParseTCX_LapOnlyAndShortLap(t *testing.T) {
	for _, tc := range []struct {
		name           string
		track, elapsed int
	}{
		{"summary only", -1, 450},
		{"lap ends before track", 680, 680},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := ParseTCX(strings.NewReader(buildMovingTimeTestTCX("Running", 450, tc.track, false)), "summary.tcx")
			if err != nil {
				t.Fatal(err)
			}
			if data.Laps[0].TotalElapsedTimeS != float64(tc.elapsed) || data.ElapsedTimeS != tc.elapsed || timerSeconds(data.TimerTimeS) != 450 || data.MovingTimeS != 450 || !data.EndedAt.Equal(data.StartedAt.Add(time.Duration(tc.elapsed)*time.Second)) {
				t.Fatalf("total=%d timer=%v moving=%d end=%v", data.ElapsedTimeS, data.TimerTimeS, data.MovingTimeS, data.EndedAt)
			}
		})
	}
}

func TestParseTCX_SummaryIncludesGapBetweenLaps(t *testing.T) {
	raw := `<TrainingCenterDatabase><Activities><Activity Sport="Running">
<Lap StartTime="2023-02-01T10:00:00Z"><TotalTimeSeconds>180</TotalTimeSeconds></Lap>
<Lap StartTime="2023-02-01T12:00:00Z"><TotalTimeSeconds>240</TotalTimeSeconds></Lap>
</Activity></Activities></TrainingCenterDatabase>`
	data, err := ParseTCX(strings.NewReader(raw), "laps.tcx")
	if err != nil {
		t.Fatal(err)
	}
	if data.ElapsedTimeS != 7440 || timerSeconds(data.TimerTimeS) != 420 || data.MovingTimeS != 420 {
		t.Fatalf("total=%d timer=%v moving=%d", data.ElapsedTimeS, data.TimerTimeS, data.MovingTimeS)
	}
}

func TestTCXSampledAndSummaryLaps(t *testing.T) {
	const sampled = `<Lap StartTime="2024-01-03T08:00:00Z"><TotalTimeSeconds>120</TotalTimeSeconds><Track>
	<Trackpoint><Time>2024-01-03T08:00:00Z</Time></Trackpoint>
	<Trackpoint><Time>2024-01-03T08:02:00Z</Time><Extensions><TPX><Speed>3</Speed></TPX></Extensions></Trackpoint>
	</Track></Lap>`
	for _, tc := range []struct{ name, laps string }{
		{"trailing summary", sampled + `<Lap StartTime="2024-01-03T11:00:00Z"><TotalTimeSeconds>600</TotalTimeSeconds></Lap>`},
		{"leading summary", `<Lap StartTime="2024-01-03T04:52:00Z"><TotalTimeSeconds>600</TotalTimeSeconds></Lap>` + sampled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `<TrainingCenterDatabase><Activities><Activity Sport="Running">` + tc.laps + `</Activity></Activities></TrainingCenterDatabase>`
			data, err := ParseTCX(strings.NewReader(raw), "mixed.tcx")
			if err != nil {
				t.Fatal(err)
			}
			if data.ElapsedTimeS != 11400 || data.TimerTimeS == nil || timerSeconds(data.TimerTimeS) != 720 || data.MovingTimeS != 720 || data.EndedAt.Sub(data.StartedAt) != 190*time.Minute {
				t.Fatalf("elapsed=%d timer=%v moving=%d window=%v..%v", data.ElapsedTimeS, data.TimerTimeS, data.MovingTimeS, data.StartedAt, data.EndedAt)
			}
			for _, l := range data.Laps {
				if l.TotalTimerTimeS != l.TotalElapsedTimeS || l.EndTime.Sub(l.StartTime).Seconds() != l.TotalTimerTimeS {
					t.Fatalf("lap duration %v, timer %v", l.EndTime.Sub(l.StartTime), l.TotalTimerTimeS)
				}
			}
		})
	}
}

func TestTCXMissingAndExplicitZeroTimers(t *testing.T) {
	for _, known := range []bool{false, true} {
		raw := buildMovingTimeTestTCX("Running", 0, 200, false)
		if !known {
			raw = strings.Replace(raw, "<TotalTimeSeconds>0</TotalTimeSeconds>", "", 1)
		}
		data, err := ParseTCX(strings.NewReader(raw), "timer.tcx")
		if err != nil {
			t.Fatal(err)
		}
		if data.ElapsedTimeS != 200 || (data.TimerTimeS != nil) != known || timerSeconds(data.TimerTimeS) != 0 {
			t.Fatalf("known=%v elapsed=%d timer=%v", known, data.ElapsedTimeS, data.TimerTimeS)
		}
	}
}

func TestTCXUntimedLapRetainsMeasuredMovement(t *testing.T) {
	const raw = `<TrainingCenterDatabase><Activities><Activity Sport="Running">
 <Lap StartTime="2031-02-01T10:00:00Z"><TotalTimeSeconds>60</TotalTimeSeconds></Lap>
 <Lap StartTime="2031-02-01T10:01:00Z"><Track>
 <Trackpoint><Time>2031-02-01T10:01:00Z</Time></Trackpoint>
 <Trackpoint><Time>2031-02-01T10:03:00Z</Time><Extensions><TPX><Speed>3</Speed></TPX></Extensions></Trackpoint>
 </Track></Lap></Activity></Activities></TrainingCenterDatabase>`
	data, err := ParseTCX(strings.NewReader(raw), "untimed.tcx")
	if err != nil {
		t.Fatal(err)
	}
	if data.MovingTimeS != 180 || data.TimerTimeS != nil {
		t.Fatalf("moving=%d timer=%v", data.MovingTimeS, data.TimerTimeS)
	}
}

// Lap starts often count whole seconds while lap times have fractions. The sum
// must not collect one rounding error per lap.
func TestTCXFractionalLapsKeepTimer(t *testing.T) {
	start := time.Date(2031, 2, 1, 10, 0, 0, 0, time.UTC)
	const laps = 40
	for _, tc := range []struct {
		lap   float64
		pause time.Duration
		want  int
	}{
		{lap: 50.5, want: 2020},
		{lap: 50.4, want: 2016},
		{lap: 60.5, want: 2420},
		{lap: 50.5, pause: 90 * time.Second, want: 2020},
	} {
		var sb strings.Builder
		sb.WriteString(`<TrainingCenterDatabase><Activities><Activity Sport="Running">`)
		length := time.Duration(tc.lap * float64(time.Second))
		var end time.Time
		for i := range laps {
			from := start.Add(time.Duration(i) * length)
			if i >= laps/2 {
				from = from.Add(tc.pause)
			}
			end = from.Add(length)
			fmt.Fprintf(&sb, `<Lap StartTime="%s"><TotalTimeSeconds>%.1f</TotalTimeSeconds></Lap>`, from.Truncate(time.Second).Format(time.RFC3339), tc.lap)
		}
		sb.WriteString(`</Activity></Activities></TrainingCenterDatabase>`)
		data, err := ParseTCX(strings.NewReader(sb.String()), "laps.tcx")
		if err != nil {
			t.Fatal(err)
		}
		if diff := float64(data.ElapsedTimeS) - end.Sub(start).Seconds(); diff < -1 || diff > 1 {
			t.Errorf("lap %.1f pause %v: elapsed %d, want about %v", tc.lap, tc.pause, data.ElapsedTimeS, end.Sub(start))
		}
		// The truncated start of the last lap can shorten the duration by one.
		if want := min(tc.want, data.ElapsedTimeS); data.TimerTimeS == nil || *data.TimerTimeS != want {
			t.Errorf("lap %.1f pause %v: timer %d (known %v), want %d", tc.lap, tc.pause, timerSeconds(data.TimerTimeS), data.TimerTimeS != nil, want)
		}
	}
}

func timerSeconds(timer *int) int {
	if timer == nil {
		return 0
	}
	return *timer
}

// A lap or point written before the clock was set must not stretch the
// activity, wherever it occurs.
func TestTCXIgnoresWrongClockForDuration(t *testing.T) {
	point := func(at string) string { return "<Trackpoint><Time>" + at + "</Time></Trackpoint>" }
	var track strings.Builder
	for i := range 60 {
		track.WriteString(point(fmt.Sprintf("2031-02-01T10:00:%02dZ", i)))
	}
	lap := func(start, track string) string {
		return `<Lap StartTime="` + start + `"><TotalTimeSeconds>59</TotalTimeSeconds><Track>` + track + `</Track></Lap>`
	}
	const good, wrong = "2031-02-01T10:00:00Z", "2006-01-01T00:00:00Z"
	for name, tc := range map[string]struct {
		laps    string
		elapsed int
	}{
		"start and first point": {lap(wrong, point(wrong)+track.String()), 59},
		"point after start":     {lap(good, point(wrong)+track.String()), 59},
		"single point lap":      {lap(good, track.String()) + lap("2031-02-01T10:00:59Z", point(wrong)), 118},
	} {
		raw := `<TrainingCenterDatabase><Activities><Activity Sport="Running">` + tc.laps + `</Activity></Activities></TrainingCenterDatabase>`
		data, err := ParseTCX(strings.NewReader(raw), "clock.tcx")
		if err != nil {
			t.Fatal(err)
		}
		if data.ElapsedTimeS != tc.elapsed || data.StartedAt.Year() != 2031 {
			t.Errorf("%s: start %v elapsed %d, want %d", name, data.StartedAt, data.ElapsedTimeS, tc.elapsed)
		}
	}
}
