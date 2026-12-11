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

// The lap time can exceed the recorded time (the recording-time cap lowers
// elapsed time, e.g. a lap that keeps running after the track ends). Moving
// time must not exceed elapsed time.
func TestParseTCX_MovingTimeCappedAtElapsed(t *testing.T) {
	data, err := ParseTCX(strings.NewReader(buildMovingTimeTestTCX("Running", 3600, 1800, false)), "capped.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	if data.ElapsedTimeS != 1800 {
		t.Fatalf("ElapsedTimeS = %d, want 1800", data.ElapsedTimeS)
	}
	if data.MovingTimeS != 1800 {
		t.Fatalf("MovingTimeS = %d, want 1800 (capped at elapsed)", data.MovingTimeS)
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
