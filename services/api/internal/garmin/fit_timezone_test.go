package garmin

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestFITTimezone_MonitoringInfo103(t *testing.T) {
	// 2026-06-15 22:30:00 UTC is 2026-06-16 00:30:00 in UTC+02:00.
	utcTS := time.Date(2026, 6, 15, 22, 30, 0, 0, time.UTC)
	localTS := utcTS.Add(2 * time.Hour)

	mi := mesgdef.NewMonitoringInfo(nil)
	mi.Timestamp = utcTS
	mi.LocalTimestamp = localTS

	mhr := mesgdef.NewMonitoringHrData(nil)
	mhr.Timestamp = utcTS
	mhr.CurrentDayRestingHeartRate = 52

	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.FileMonitoringB, utcTS),
		mi.ToMesg(nil),
		mhr.ToMesg(nil),
	})
	if err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}

	// Even with UTC fallback, msg 103 shifts the calendar date to local 2026-06-16.
	parsed, err := decodeMonitoringB(raw, "user-1", time.UTC)
	if err != nil {
		t.Fatalf("decodeMonitoringB: %v", err)
	}
	if got := parsed.RestingHR.Daily["2026-06-16"].Value; got != 52 {
		t.Fatalf("daily = %v, want 2026-06-16:52", parsed.RestingHR.Daily)
	}
}

func TestFITTimezone_MonitoringFallbackToUserZone(t *testing.T) {
	// No msg 103 or msg 162 in the FIT file: fallback location decides the local date.
	// 2026-06-15 01:30:00 UTC is 2026-06-14 21:30:00 in America/New_York (UTC-04:00).
	utcTS := time.Date(2026, 6, 15, 1, 30, 0, 0, time.UTC)
	mhr := mesgdef.NewMonitoringHrData(nil)
	mhr.Timestamp = utcTS
	mhr.CurrentDayRestingHeartRate = 58

	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.FileMonitoringB, utcTS),
		mhr.ToMesg(nil),
	})
	if err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}

	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	parsed, err := decodeMonitoringB(raw, "user-1", ny)
	if err != nil {
		t.Fatalf("decodeMonitoringB: %v", err)
	}
	if got := parsed.RestingHR.Daily["2026-06-14"].Value; got != 58 {
		t.Fatalf("daily = %v, want 2026-06-14:58", parsed.RestingHR.Daily)
	}
}

func TestFITTimezone_TimestampCorrelation162(t *testing.T) {
	// 2026-06-15 23:15:00 UTC is 2026-06-16 01:15:00 in UTC+02:00.
	utcTS := time.Date(2026, 6, 15, 23, 15, 0, 0, time.UTC)
	tc := mesgdef.NewTimestampCorrelation(nil)
	tc.Timestamp = utcTS
	tc.LocalTimestamp = utcTS.Add(2 * time.Hour)

	mhr := mesgdef.NewMonitoringHrData(nil)
	mhr.Timestamp = utcTS
	mhr.CurrentDayRestingHeartRate = 49

	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.File(68), utcTS),
		tc.ToMesg(nil),
		mhr.ToMesg(nil),
	})
	if err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}

	res := parseMonitorMainFIT(raw, "user-1", time.UTC)
	if got := res.RestingHR.Daily["2026-06-16"].Value; got != 49 {
		t.Fatalf("daily = %v, want 2026-06-16:49", res.RestingHR.Daily)
	}
}

func TestFITTimezone_OutOfRangeOffsetIgnored(t *testing.T) {
	utcTS := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	mi := mesgdef.NewMonitoringInfo(nil)
	mi.Timestamp = utcTS
	mi.LocalTimestamp = utcTS.Add(20 * time.Hour) // invalid (> 14h)

	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.FileMonitoringB, utcTS),
		mi.ToMesg(nil),
	})
	if err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}

	// Out-of-range offset must not override fallback location.
	parsed, err := decodeMonitoringB(raw, "user-1", time.UTC)
	if err != nil {
		t.Fatalf("decodeMonitoringB: %v", err)
	}
	_ = parsed
	if loc, ok := fitMessageLocalLocation(&[]proto.Message{mi.ToMesg(nil)}[0], utcTS); ok || loc != nil {
		t.Fatalf("expected out-of-range offset to be ignored, got loc=%v ok=%v", loc, ok)
	}
}

// A zone that cannot be read must not become UTC: the day stored with it stays.
func TestLoadUserLocationReportsReadError(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if loc, err := loadUserLocation(ctx, db, uuid.NewString()); err == nil {
		t.Errorf("got %v without an error", loc)
	}
	if loc, err := loadUserLocation(t.Context(), nil, ""); err != nil || loc != time.UTC {
		t.Errorf("without a database: %v %v, want UTC", loc, err)
	}
}
