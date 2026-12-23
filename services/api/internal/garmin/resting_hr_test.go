package garmin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestDecodeMonitoringB_RestingHRSeparationAndLastOfLocalDay(t *testing.T) {
	// UTC+02:00 offset via msg 103.
	anchor := time.Date(2026, 6, 15, 6, 0, 0, 0, time.UTC)
	mi := mesgdef.NewMonitoringInfo(nil)
	mi.Timestamp = anchor
	mi.LocalTimestamp = anchor.Add(2 * time.Hour)

	// Evening reading (18:00 UTC = 20:00 local on 2026-06-15) written BEFORE morning reading.
	late := mesgdef.NewMonitoringHrData(nil)
	late.Timestamp = time.Date(2026, 6, 15, 18, 0, 0, 0, time.UTC)
	late.CurrentDayRestingHeartRate = 51
	late.RestingHeartRate = 54

	// Earlier reading on the same local day (07:00 UTC = 09:00 local on 2026-06-15).
	early := mesgdef.NewMonitoringHrData(nil)
	early.Timestamp = time.Date(2026, 6, 15, 7, 0, 0, 0, time.UTC)
	early.CurrentDayRestingHeartRate = 56
	early.RestingHeartRate = 55

	// Next local day (22:30 UTC on Jun 15 = 00:30 local on Jun 16) with ONLY 7-day average (f1 invalid).
	only7d := mesgdef.NewMonitoringHrData(nil)
	only7d.Timestamp = time.Date(2026, 6, 15, 22, 30, 0, 0, time.UTC)
	only7d.CurrentDayRestingHeartRate = basetype.Uint8Invalid
	only7d.RestingHeartRate = 53

	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.FileMonitoringB, anchor),
		mi.ToMesg(nil),
		late.ToMesg(nil),
		early.ToMesg(nil),
		only7d.ToMesg(nil),
	})
	if err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}

	parsed, err := decodeMonitoringB(raw, "user-1", time.UTC)
	if err != nil {
		t.Fatalf("decodeMonitoringB: %v", err)
	}

	// 2026-06-15: last timestamp of the local day (18:00 UTC) must win over 07:00 UTC.
	if got := parsed.RestingHR.Daily["2026-06-15"].Value; got != 51 {
		t.Errorf("daily RHR on 2026-06-15 = %d, want 51 (latest of local day)", got)
	}
	if got := parsed.RestingHR.Mean7d["2026-06-15"].Value; got != 54 {
		t.Errorf("7d avg RHR on 2026-06-15 = %d, want 54", got)
	}

	// 2026-06-16: 7-day average must NEVER populate daily RestingHR.Daily.
	if r, ok := parsed.RestingHR.Daily["2026-06-16"]; ok {
		t.Errorf("daily RHR on 2026-06-16 unexpectedly populated from 7d mean: %+v", r)
	}
	if got := parsed.RestingHR.Mean7d["2026-06-16"].Value; got != 53 {
		t.Errorf("7d avg RHR on 2026-06-16 = %d, want 53", got)
	}
}

func TestRestingHR_LastOfLocalDayAcrossFiles(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.New().String()
	username := "rhr_" + userID[:8]
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'RHR Test', 'Europe/Berlin')`,
		userID, username, username+"@example.test"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_daily_summary WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_daily_summary: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Errorf("clean up users: %v", err)
		}
	})

	makeFile := func(ts time.Time, daily, avg7d uint8) []byte {
		mi := mesgdef.NewMonitoringInfo(nil)
		mi.Timestamp = ts
		mi.LocalTimestamp = ts.Add(2 * time.Hour)
		mhr := mesgdef.NewMonitoringHrData(nil)
		mhr.Timestamp = ts
		mhr.CurrentDayRestingHeartRate = daily
		mhr.RestingHeartRate = avg7d
		raw, err := encodeSyntheticFIT([]proto.Message{
			syntheticFileID(typedef.FileMonitoringB, ts),
			mi.ToMesg(nil),
			mhr.ToMesg(nil),
		})
		if err != nil {
			t.Fatalf("encode FIT: %v", err)
		}
		return raw
	}

	// Process the later file BEFORE the earlier file on the same local day.
	fileLater := makeFile(time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC), 50, 52)
	fileEarlier := makeFile(time.Date(2026, 6, 15, 8, 0, 0, 0, time.UTC), 57, 55)

	if _, err := processMonitoringBFIT(ctx, db, &archiveOnly{}, fileLater, userID, nil); err != nil {
		t.Fatalf("process later file: %v", err)
	}
	if _, err := processMonitoringBFIT(ctx, db, &archiveOnly{}, fileEarlier, userID, nil); err != nil {
		t.Fatalf("process earlier file: %v", err)
	}

	rows, err := db.GetHealthDailySummaries(ctx, userID, "2026-06-15", "2026-06-15")
	if err != nil {
		t.Fatalf("GetHealthDailySummaries: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	if rows[0].RestingHeartRate == nil || *rows[0].RestingHeartRate != 50 {
		t.Errorf("RestingHeartRate = %v, want 50 (latest timestamp of day)", rows[0].RestingHeartRate)
	}
	if rows[0].RestingHeartRate7dAvg == nil || *rows[0].RestingHeartRate7dAvg != 52 {
		t.Errorf("RestingHeartRate7dAvg = %v, want 52", rows[0].RestingHeartRate7dAvg)
	}
}

func TestStepsImporter_UDSRestingHRSeparation(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.New().String()
	username := "uds_rhr_" + userID[:8]
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'UDS RHR', 'UTC')`,
		userID, username, username+"@example.test"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_daily_summary WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_daily_summary: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Errorf("clean up users: %v", err)
		}
	})

	dir := t.TempDir()
	udsDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Aggregator")
	if err := os.MkdirAll(udsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	payload := `[
		{"calendarDate":"2026-06-15","totalSteps":8000,"currentDayRestingHeartRate":49,"restingHeartRate":53},
		{"calendarDate":"2026-06-16","totalSteps":7500,"restingHeartRate":54}
	]`
	if err := os.WriteFile(filepath.Join(udsDir, "UDSFile_2026-06-01_2026-06-30.json"), []byte(payload), 0o644); err != nil {
		t.Fatalf("write UDS: %v", err)
	}

	src := NewDirSource(dir)
	imp := &StepsImporter{}
	res := &ImportResult{}
	imported := imp.importUDS(ctx, ImportParams{DB: db, Source: src, UserID: userID}, "2026-06-30", res)
	if imported != 2 {
		t.Fatalf("imported = %d, want 2 (errors=%v)", imported, res.Errors)
	}

	rows, err := db.GetHealthDailySummaries(ctx, userID, "2026-06-15", "2026-06-16")
	if err != nil {
		t.Fatalf("GetHealthDailySummaries: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}

	// Day 1: daily = 49, 7d reference = 53.
	if rows[0].RestingHeartRate == nil || *rows[0].RestingHeartRate != 49 {
		t.Errorf("2026-06-15 RestingHeartRate = %v, want 49", rows[0].RestingHeartRate)
	}
	if rows[0].RestingHeartRate7dAvg == nil || *rows[0].RestingHeartRate7dAvg != 53 {
		t.Errorf("2026-06-15 RestingHeartRate7dAvg = %v, want 53", rows[0].RestingHeartRate7dAvg)
	}

	// Day 2: daily must stay nil when only restingHeartRate (7d mean) is present.
	if rows[1].RestingHeartRate != nil {
		t.Errorf("2026-06-16 RestingHeartRate = %d, want nil (7d mean must not be stored as daily RHR)", *rows[1].RestingHeartRate)
	}
	if rows[1].RestingHeartRate7dAvg == nil || *rows[1].RestingHeartRate7dAvg != 54 {
		t.Errorf("2026-06-16 RestingHeartRate7dAvg = %v, want 54", rows[1].RestingHeartRate7dAvg)
	}
}

// A file without an offset uses the account zone: each day of a clock change
// keeps its own reading, and a later change of the zone does not move readings
// whose file names the offset.
func TestRestingHR_ClockAndZoneChange(t *testing.T) {
	p := healthJSONUser(t) // America/New_York, clocks forward on 2026-03-08
	write := func(at time.Time, bpm uint8, offset time.Duration) {
		t.Helper()
		reading := mesgdef.NewMonitoringHrData(nil)
		reading.Timestamp, reading.CurrentDayRestingHeartRate = at, bpm
		messages := []proto.Message{syntheticFileID(typedef.FileMonitoringB, at), reading.ToMesg(nil)}
		if offset != 0 {
			info := mesgdef.NewMonitoringInfo(nil)
			info.Timestamp, info.LocalTimestamp = at, at.Add(offset)
			messages = append(messages, info.ToMesg(nil))
		}
		raw, err := encodeSyntheticFIT(messages)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := processMonitoringBFIT(t.Context(), p.DB, &archiveOnly{}, raw, p.UserID, nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want map[string]int) {
		t.Helper()
		days, err := p.DB.GetHealthDailySummaries(t.Context(), p.UserID, "2026-03-01", "2026-03-31")
		if err != nil || len(days) != len(want) {
			t.Fatalf("%d days, want %v (%v)", len(days), want, err)
		}
		for _, d := range days {
			if d.RestingHeartRate == nil || *d.RestingHeartRate != want[d.CalendarDate] {
				t.Errorf("%s: %v, want %d", d.CalendarDate, d.RestingHeartRate, want[d.CalendarDate])
			}
		}
	}
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 3, day, hour, minute, 0, 0, time.UTC) }
	withOffset := func() { write(at(10, 3, 30), 53, -4*time.Hour) } // 23:30 on the 9th
	write(at(8, 4, 30), 51, 0)                                      // 23:30 on the 7th, UTC-5
	write(at(9, 3, 30), 52, 0)                                      // 23:30 on the 8th, UTC-4
	withOffset()
	want := map[string]int{"2026-03-07": 51, "2026-03-08": 52, "2026-03-09": 53}
	check(want)

	if _, err := p.DB.Pool.Exec(t.Context(), `UPDATE users SET timezone='Asia/Tokyo' WHERE id=$1`, p.UserID); err != nil {
		t.Fatal(err)
	}
	withOffset()
	check(want)
}
