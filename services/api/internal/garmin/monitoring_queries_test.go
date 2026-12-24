package garmin

import (
	"testing"
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The values of an imported file come back in the same fields from the single,
// the bucketed and the daily query.
func TestImportedMonitoringSamplesAreRead(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	if err := EnsureMonitoringDailyCA(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	user := insertGarminProgressTestUser(t, db)
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	stress := mesgdef.NewStressLevel(nil)
	stress.StressLevelTime, stress.StressLevelValue = at, 20
	stress.UnknownFields = []proto.Field{syntheticField(3, basetype.Sint8, proto.Int8(50))}
	breath := mesgdef.NewRespirationRate(nil)
	breath.Timestamp, breath.RespirationRate = at, 1500
	oxygen := mesgdef.NewSpo2Data(nil)
	oxygen.Timestamp, oxygen.ReadingSpo2, oxygen.ReadingConfidence = at, 97, 90
	data, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileMonitoringB, at), monitoringAnchor(at.Add(-time.Minute)),
		shortHeartRate(at, 61), stress.ToMesg(nil), breath.ToMesg(nil), oxygen.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"monitoring.fit": data})
	result, err := (&MonitoringFITImporter{}).Import(ctx, ImportParams{Source: NewDirSource(dir), UserID: user, DB: db, ShadowFS: &archiveOnly{}})
	if err != nil || result.Imported != 1 {
		t.Fatalf("import: %+v, %v", result, err)
	}

	day := at.Truncate(24 * time.Hour)
	single, err := db.GetMonitoringSamples(ctx, user, at, at)
	if err != nil {
		t.Fatal(err)
	}
	bucketed, err := db.GetMonitoringSamplesBucketed(ctx, user, at, at, "1h")
	if err != nil {
		t.Fatal(err)
	}
	daily, err := db.GetMonitoringDaily(ctx, user, day, day)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		got        []model.MonitoringSample
		ts         time.Time
		confidence *int16 // belongs to one reading
	}{"single": {single, at, new(int16(90))}, "bucketed": {bucketed, at, nil}, "daily": {daily, day, nil}} {
		want := model.MonitoringSample{UserID: user, TS: tc.ts, HeartRate: new(int16(61)), Stress: new(int16(20)), BodyBattery: new(int16(50)),
			RespirationRate: new(15.0), SpO2Pct: new(int16(97)), SpO2Confidence: tc.confidence}
		if len(tc.got) == 1 {
			tc.got[0].TS = tc.got[0].TS.UTC()
		}
		if got := asJSON(t, tc.got); got != asJSON(t, []model.MonitoringSample{want}) {
			t.Errorf("%s: %s, want %s", name, got, asJSON(t, want))
		}
	}
}
