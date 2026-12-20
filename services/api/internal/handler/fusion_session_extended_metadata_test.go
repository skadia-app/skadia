package handler

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionFITSessionExtendedMetrics(t *testing.T) {
	for _, tc := range []struct {
		name         string
		altitude     *float64
		laps, work   *int32
		wantAltitude uint32
		wantError    string
	}{
		{name: "missing"},
		{name: "recorded zero", altitude: new(0.0), laps: new(int32(0)), work: new(int32(0)), wantAltitude: 2500},
		{name: "selected values", altitude: new(501.0), laps: new(int32(1)), work: new(int32(42000)), wantAltitude: 5005},
		{name: "database precision", altitude: new(float64(float32(501.2))), wantAltitude: 5006},
		{name: "minimum altitude", altitude: new(-500.0), wantAltitude: 0},
		{name: "largest integer values", laps: new(int32(65534)), work: new(int32(math.MaxInt32))},
		{name: "altitude below minimum", altitude: new(-500.2), wantError: "average altitude"},
		{name: "altitude sentinel", altitude: new(float64(basetype.Uint32Invalid)/5 - 500), wantError: "average altitude"},
		{name: "fractional altitude", altitude: new(501.1), wantError: "average altitude"},
		{name: "nan altitude", altitude: new(math.NaN()), wantError: "average altitude"},
		{name: "infinite altitude", altitude: new(math.Inf(1)), wantError: "average altitude"},
		{name: "negative laps", laps: new(int32(-1)), wantError: "lap count"},
		{name: "laps sentinel", laps: new(int32(65535)), wantError: "lap count"},
		{name: "laps overflow", laps: new(int32(65536)), wantError: "lap count"},
		{name: "negative work", work: new(int32(-1)), wantError: "total work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message, err := buildFusionFITSession(&model.Activity{
				StartedAt: reprocessFITStart, EndedAt: new(reprocessFITStart.Add(time.Minute)), SportType: "cycling",
				AvgAltitudeM: tc.altitude, NumLaps: tc.laps, TotalWorkJ: tc.work,
			})
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("accepted unrepresentable %s: %v", tc.wantError, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			identity := mesgdef.NewFileId(nil)
			identity.Type = typedef.FileActivity
			identity.TimeCreated = reprocessFITStart
			var buf bytes.Buffer
			if err := encoder.New(&buf).Encode(&proto.FIT{Messages: []proto.Message{identity.ToMesg(nil), message}}); err != nil {
				t.Fatal(err)
			}
			file, err := decoder.New(bytes.NewReader(buf.Bytes())).Decode()
			if err != nil {
				t.Fatal(err)
			}
			var session *mesgdef.Session
			for _, msg := range file.Messages {
				if msg.Num == typedef.MesgNumSession {
					session = mesgdef.NewSession(&msg)
				}
			}
			if session == nil {
				t.Fatal("generated FIT has no session")
			}
			wantAltitude := tc.wantAltitude
			if tc.altitude == nil {
				wantAltitude = basetype.Uint32Invalid
			}
			wantLaps := uint16(basetype.Uint16Invalid)
			if tc.laps != nil {
				wantLaps = uint16(*tc.laps)
			}
			wantWork := uint32(basetype.Uint32Invalid)
			if tc.work != nil {
				wantWork = uint32(*tc.work)
			}
			if session.EnhancedAvgAltitude != wantAltitude || session.NumLaps != wantLaps || session.TotalWork != wantWork {
				t.Fatalf("decoded altitude/laps/work = %d/%d/%d, want %d/%d/%d", session.EnhancedAvgAltitude, session.NumLaps, session.TotalWork, wantAltitude, wantLaps, wantWork)
			}
		})
	}
}
