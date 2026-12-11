package fitimport

import (
	"bytes"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// encodeOriginTestFIT builds a one-session FIT file with a speed record every
// 10 s: 600 s at 3 m/s, then 600 s at 0.3 m/s. withTotals writes the session
// distance and ascent; otherwise they stay invalid.
func encodeOriginTestFIT(t *testing.T, sport typedef.Sport, withTotals bool) []byte {
	t.Helper()
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = start
	messages := []proto.Message{fileID.ToMesg(nil)}
	for off := time.Duration(0); off <= 20*time.Minute; off += 10 * time.Second {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = start.Add(off)
		rec.Speed = 3000
		if off > 10*time.Minute {
			rec.Speed = 300
		}
		messages = append(messages, rec.ToMesg(nil))
	}
	sess := mesgdef.NewSession(nil)
	sess.StartTime = start
	sess.Timestamp = start.Add(20 * time.Minute)
	sess.Sport = sport
	sess.TotalElapsedTime = 1_200_000
	sess.TotalTimerTime = 1_200_000
	if withTotals {
		sess.TotalDistance = 200_000 // 2000 m
		sess.TotalAscent = 50
		sess.TotalDescent = 40
	}
	messages = append(messages, sess.ToMesg(nil))

	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

func TestParseFIT_TotalsOriginsFromSession(t *testing.T) {
	data, err := ParseFIT(bytes.NewReader(encodeOriginTestFIT(t, typedef.SportCycling, true)), "o.fit")
	if err != nil {
		t.Fatalf("ParseFIT: %v", err)
	}
	o := data.TotalsOrigins
	if o.Distance != model.OriginDeviceSession || o.Elevation != model.OriginDeviceSession {
		t.Fatalf("distance/elevation origin = %q/%q, want device_session", o.Distance, o.Elevation)
	}
	// The slow stretch is below the cycling threshold, so the stream lowers the timer.
	if o.MovingTime != model.OriginStreamMin || data.MovingTimeS >= data.DeviceMovingTimeS {
		t.Fatalf("moving origin = %q (moving %d, timer %d), want stream_min", o.MovingTime, data.MovingTimeS, data.DeviceMovingTimeS)
	}
}

func TestParseFIT_TotalsOriginsWithoutSessionTotals(t *testing.T) {
	data, err := ParseFIT(bytes.NewReader(encodeOriginTestFIT(t, typedef.SportCycling, false)), "o.fit")
	if err != nil {
		t.Fatalf("ParseFIT: %v", err)
	}
	if data.TotalsOrigins.Distance != model.OriginParserDerived || data.TotalsOrigins.Elevation != model.OriginParserDerived {
		t.Fatalf("origins = %+v, want parser_derived distance and elevation", data.TotalsOrigins)
	}
}

// The origin of moving time follows the helper's result for the final sport:
// a threshold that counts the slow stretch leaves the device timer.
func TestRecomputeMovingTimeUpdatesOrigin(t *testing.T) {
	data, err := ParseFIT(bytes.NewReader(encodeOriginTestFIT(t, typedef.SportGeneric, true)), "o.fit")
	if err != nil {
		t.Fatalf("ParseFIT: %v", err)
	}
	if data.TotalsOrigins.MovingTime != model.OriginDeviceSession || data.MovingTimeS != 1200 {
		t.Fatalf("generic: origin %q moving %d, want device_session 1200", data.TotalsOrigins.MovingTime, data.MovingTimeS)
	}
	activityutil.RecomputeMovingTimeForSport(data, "cycling", "")
	if data.TotalsOrigins.MovingTime != model.OriginStreamMin || data.MovingTimeS != 600 {
		t.Fatalf("cycling: origin %q moving %d, want stream_min 600", data.TotalsOrigins.MovingTime, data.MovingTimeS)
	}
}
