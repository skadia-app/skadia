package garmin

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// monitoringAnchor is a message with a full timestamp.
func monitoringAnchor(at time.Time) proto.Message {
	info := mesgdef.NewMonitoringInfo(nil)
	info.Timestamp = at
	return info.ToMesg(nil)
}

// shortHeartRate is a monitoring message with only the lower 16 bits of its time.
func shortHeartRate(at time.Time, bpm uint8) proto.Message {
	mon := mesgdef.NewMonitoring(nil)
	mon.Timestamp16 = uint16(datetime.ToUint32(at))
	mon.HeartRate = bpm
	return mon.ToMesg(nil)
}

func timestampCorrelation(at time.Time) proto.Message {
	correlation := mesgdef.NewTimestampCorrelation(nil)
	correlation.Timestamp = at
	return correlation.ToMesg(nil)
}

func stressAt(at time.Time) proto.Message {
	stress := mesgdef.NewStressLevel(nil)
	stress.StressLevelTime, stress.StressLevelValue = at, 20
	return stress.ToMesg(nil)
}

func breathAt(at time.Time) proto.Message {
	breath := mesgdef.NewRespirationRate(nil)
	breath.Timestamp, breath.RespirationRate = at, 1500
	return breath.ToMesg(nil)
}

func fullHeartRate(at time.Time, bpm uint8) proto.Message {
	mon := mesgdef.NewMonitoring(nil)
	mon.Timestamp = at
	mon.HeartRate = bpm
	return mon.ToMesg(nil)
}

func TestMonitoringShortTimestamps(t *testing.T) {
	start := time.Date(2026, 6, 14, 20, 0, 0, 0, time.UTC)
	// The lower 16 bits of the FIT time start again here.
	overflow := datetime.ToTime((datetime.ToUint32(start)>>16 + 1) << 16)

	type reading struct {
		at  time.Time
		bpm int16
	}
	for name, tc := range map[string]struct {
		messages []proto.Message
		want     []reading
	}{
		"after a monitoring info": {
			[]proto.Message{monitoringAnchor(start), shortHeartRate(start.Add(time.Minute), 61), shortHeartRate(start.Add(2*time.Minute), 62)},
			[]reading{{start.Add(time.Minute), 61}, {start.Add(2 * time.Minute), 62}},
		},
		"after a monitoring message": {
			[]proto.Message{fullHeartRate(start, 60), shortHeartRate(start.Add(time.Minute), 61)},
			[]reading{{start, 60}, {start.Add(time.Minute), 61}},
		},
		"overflow": {
			[]proto.Message{monitoringAnchor(overflow.Add(-time.Minute)), shortHeartRate(overflow, 61), shortHeartRate(overflow.Add(time.Minute), 62)},
			[]reading{{overflow, 61}, {overflow.Add(time.Minute), 62}},
		},
		"shortly before the reference": {
			[]proto.Message{monitoringAnchor(start), shortHeartRate(start.Add(-10*time.Second), 61)},
			[]reading{{start.Add(-10 * time.Second), 61}},
		},
		"longer than one round of the short time": {
			[]proto.Message{monitoringAnchor(start), shortHeartRate(start.Add(8*time.Hour), 61), shortHeartRate(start.Add(16*time.Hour), 62), shortHeartRate(start.Add(24*time.Hour), 63)},
			[]reading{{start.Add(8 * time.Hour), 61}, {start.Add(16 * time.Hour), 62}, {start.Add(24 * time.Hour), 63}},
		},
		"nothing before the first full time": {
			[]proto.Message{shortHeartRate(start, 60), monitoringAnchor(start), shortHeartRate(start.Add(time.Minute), 61)},
			[]reading{{start.Add(time.Minute), 61}},
		},
		"after a timestamp correlation": {
			[]proto.Message{timestampCorrelation(start), shortHeartRate(start.Add(time.Minute), 61)},
			[]reading{{start.Add(time.Minute), 61}},
		},
		"an hour before the reference": {
			[]proto.Message{monitoringAnchor(start), shortHeartRate(start.Add(-time.Hour), 61), shortHeartRate(start.Add(time.Minute), 62)},
			[]reading{{start.Add(-time.Hour), 61}, {start.Add(time.Minute), 62}},
		},
		"more than an hour before the reference": {
			[]proto.Message{monitoringAnchor(start), shortHeartRate(start.Add(-time.Hour-time.Second), 61), shortHeartRate(start.Add(time.Minute), 62)},
			nil,
		},
		"another message in reach of the reference": {
			[]proto.Message{monitoringAnchor(start), stressAt(start.Add(9 * time.Hour)), shortHeartRate(start.Add(9*time.Hour), 61)},
			[]reading{{start.Add(9 * time.Hour), 61}},
		},
		"another message shows that the short time started again": {
			[]proto.Message{
				monitoringAnchor(start), stressAt(start.Add(17*time.Hour + 30*time.Minute)), shortHeartRate(start.Add(17*time.Hour+30*time.Minute), 60),
				monitoringAnchor(start.Add(18 * time.Hour)), breathAt(start.Add(42 * time.Hour)), shortHeartRate(start.Add(42*time.Hour), 60),
				monitoringAnchor(start.Add(43 * time.Hour)), shortHeartRate(start.Add(43*time.Hour), 61),
			},
			[]reading{{start.Add(43 * time.Hour), 61}},
		},
		"nothing after a long gap until the next full time": {
			[]proto.Message{
				monitoringAnchor(start), shortHeartRate(start.Add(10*time.Hour), 60), shortHeartRate(start.Add(18*time.Hour), 60),
				monitoringAnchor(start.Add(19 * time.Hour)), shortHeartRate(start.Add(19*time.Hour+time.Minute), 61),
			},
			[]reading{{start.Add(19*time.Hour + time.Minute), 61}},
		},
		"an implausible full time is no reference": {
			[]proto.Message{monitoringAnchor(start), monitoringAnchor(time.Date(1995, 1, 1, 0, 0, 0, 0, time.UTC)), shortHeartRate(start.Add(time.Minute), 60)},
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := encodeSyntheticFIT(append([]proto.Message{syntheticFileID(typedef.FileMonitoringB, start)}, tc.messages...))
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := decodeMonitoringB(raw, "user-1", nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []reading
			for _, s := range parsed.Samples {
				if s.HeartRate == nil {
					continue // of the other messages
				}
				got = append(got, reading{s.TS.UTC(), *s.HeartRate})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Importing a file again adds the values with a short timestamp to the stored
// ones. Its high-resolution heart rate counts before that of monitoring messages.
func TestMonitoringImportAddsShortTimestamps(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertGarminProgressTestUser(t, db)
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	if err := db.InsertMonitoringSamples(t.Context(), []model.MonitoringSample{
		{UserID: user, TS: at, HeartRate: new(int16(61)), Stress: new(int16(20))},
		{UserID: user, TS: at.Add(time.Minute), Stress: new(int16(30))},
	}); err != nil {
		t.Fatal(err)
	}
	hsa := mesgdef.NewHsaHeartRateData(nil)
	hsa.Timestamp, hsa.Status, hsa.HeartRate = at, 1, []uint8{80, 255}
	walk := mesgdef.NewMonitoring(nil)
	walk.Timestamp16, walk.HeartRate, walk.ActivityType = uint16(datetime.ToUint32(at.Add(time.Minute))), 62, typedef.ActivityTypeWalking
	raw, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileMonitoringB, at), monitoringAnchor(at), hsa.ToMesg(nil), shortHeartRate(at, 61), walk.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := RouteFITByType(t.Context(), db, &archiveOnly{}, raw, user, uint8(typedef.FileMonitoringB)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.GetMonitoringSamples(t.Context(), user, at, at.Add(time.Hour))
	if err != nil || len(got) != 2 {
		t.Fatalf("%d samples, %v", len(got), err)
	}
	for i, want := range []model.MonitoringSample{
		{UserID: user, TS: at, HeartRate: new(int16(80)), Stress: new(int16(20))},
		{UserID: user, TS: at.Add(time.Minute), HeartRate: new(int16(62)), Stress: new(int16(30)), ActivityType: new(int16(typedef.ActivityTypeWalking))},
	} {
		got[i].TS = got[i].TS.UTC()
		if !reflect.DeepEqual(got[i], want) {
			t.Errorf("sample %d: %+v, want %+v", i, got[i], want)
		}
	}
}
