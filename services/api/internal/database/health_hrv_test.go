package database

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func hrvTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// hrvReading writes a single reading. Fields after the value are optional.
type hrvReading struct {
	at, source string
	rmssd      float64
	timeOfDay  string
	weekly     float64
	offset     *int
	dateOnly   bool
}

func (r hrvReading) write(t *testing.T, db *DB, uid string) {
	t.Helper()
	s := &model.HealthHRVSnapshot{UserID: uid, MeasuredAtUTC: hrvTime(t, r.at), SourceType: r.source, Origin: model.HealthOrigin{FITOffsetSeconds: r.offset, DateOnly: r.dateOnly}}
	if r.rmssd != 0 {
		s.RmssdMS = &r.rmssd
	} else {
		s.SdrrMS = new(70.0)
	}
	if r.timeOfDay != "" {
		s.TimeOfDay = &r.timeOfDay
	}
	if r.weekly != 0 {
		s.ExtraData = new(fmt.Sprintf(`{"weekly_avg_ms":%g}`, r.weekly))
	}
	if err := db.UpsertHealthHRVSnapshot(t.Context(), s); err != nil {
		t.Fatal(err)
	}
}

func writeHRVNight(t *testing.T, db *DB, uid, first string, n int, step time.Duration, rmssd float64, day string) {
	t.Helper()
	var values []model.HealthHRVNightValue
	for i := range n {
		values = append(values, model.HealthHRVNightValue{UserID: uid, TS: hrvTime(t, first).Add(time.Duration(i) * step), RmssdMS: rmssd + float64(i), SourceType: "garmin_fit", CalendarDate: day})
	}
	if err := db.UpsertHealthHRVNightValuesBatch(t.Context(), uid, values); err != nil {
		t.Fatal(err)
	}
}

func hrvDaysText(t *testing.T, db *DB, uid, from, to string, before *time.Time) string {
	t.Helper()
	zone, err := db.AccountTimeZone(t.Context(), uid)
	if err != nil {
		t.Fatal(err)
	}
	days, err := HRVDays(t.Context(), db.Pool, uid, from, to, zone, before)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range days {
		line := d.Day.Format(time.DateOnly)
		if d.RmssdMS != nil {
			line += fmt.Sprintf(" %s %g %s", *d.SeriesKind, *d.RmssdMS, d.MeasuredAtUTC.UTC().Format("02T15:04"))
		}
		if d.WeeklyAvgMS != nil {
			line += fmt.Sprintf(" weekly %g", *d.WeeklyAvgMS)
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func TestHRVDayValue(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	morning := hrvReading{at: "2026-06-15T06:00:00Z", source: "garmin", rmssd: 40, timeOfDay: "Morning"}
	evening := hrvReading{at: "2026-06-15T18:00:00Z", source: "garmin", rmssd: 61, timeOfDay: "evening"}
	device := hrvReading{at: "2026-06-15T05:00:00Z", source: "garmin_fit", rmssd: 48, weekly: 47}
	manual := hrvReading{at: "2026-06-15T04:00:00Z", source: "manual", rmssd: 90}
	confirmed := hrvReading{at: "2026-06-15T03:00:00Z", source: "manual_override", rmssd: 33}
	for name, tc := range map[string]struct {
		zone     string
		readings []hrvReading
		night    func(uid string)
		want     string
	}{
		"morning before later readings":  {"UTC", []hrvReading{evening, morning}, nil, "2026-06-15 snapshot 40 15T06:00"},
		"better source, then earlier":    {"UTC", []hrvReading{manual, evening, {at: "2026-06-15T17:00:00Z", source: "garmin", rmssd: 62}}, nil, "2026-06-15 snapshot 62 15T17:00"},
		"device night mean":              {"UTC", []hrvReading{morning, manual, device}, nil, "2026-06-15 snapshot 48 15T05:00 weekly 47"},
		"last device message":            {"UTC", []hrvReading{{at: "2026-06-15T07:00:00Z", source: "garmin_fit", rmssd: 49}, device}, nil, "2026-06-15 snapshot 49 15T07:00 weekly 47"},
		"confirmed entry":                {"UTC", []hrvReading{device, confirmed}, nil, "2026-06-15 snapshot 33 15T03:00 weekly 47"},
		"reading without rmssd":          {"UTC", []hrvReading{{at: "2026-06-15T05:00:00Z", source: "garmin"}}, nil, ""},
		"device offset before account":   {"UTC", []hrvReading{{at: "2026-06-14T23:30:00Z", source: "garmin_fit", rmssd: 48, offset: new(7200)}}, nil, "2026-06-15 snapshot 48 14T23:30"},
		"account zone without an offset": {"Europe/Berlin", []hrvReading{{at: "2026-06-14T22:30:00Z", source: "garmin", rmssd: 48}}, nil, "2026-06-15 snapshot 48 14T22:30"},
		"mean of the night": {"Europe/Berlin", []hrvReading{morning}, func(uid string) {
			writeHRVNight(t, db, uid, "2026-06-14T21:00:00Z", 3, time.Hour, 50, "")
		}, "2026-06-15 night_avg 51 14T23:00"},
		"recorded day of the night": {"UTC", nil, func(uid string) {
			writeHRVNight(t, db, uid, "2026-06-15T08:00:00Z", 9, time.Hour, 50, "2026-06-15")
		}, "2026-06-15 night_avg 54 15T16:00"},
		"device mean covers a night past noon": {"UTC", []hrvReading{{at: "2026-06-15T16:00:00Z", source: "garmin_fit", rmssd: 48}}, func(uid string) {
			writeHRVNight(t, db, uid, "2026-06-15T08:00:00Z", 9, time.Hour, 50, "")
		}, "2026-06-15 snapshot 48 15T16:00"},
	} {
		t.Run(name, func(t *testing.T) {
			uid := insertHealthTestUser(t, db, tc.zone)
			for _, r := range tc.readings {
				r.write(t, db, uid)
			}
			if tc.night != nil {
				tc.night(uid)
			}
			if got := hrvDaysText(t, db, uid, "2026-06-13", "2026-06-17", nil); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			// The result for a day does not depend on the range around it.
			for _, day := range []string{"2026-06-14", "2026-06-15", "2026-06-16"} {
				want := ""
				if strings.HasPrefix(tc.want, day) {
					want = tc.want
				}
				if got := hrvDaysText(t, db, uid, day, day, nil); got != want {
					t.Errorf("%s alone: got %q, want %q", day, got, want)
				}
			}
		})
	}
}

func TestHRVDaysBeforeAnInstant(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	hrvReading{at: "2026-06-15T06:00:00Z", source: "garmin", rmssd: 40}.write(t, db, uid)
	hrvReading{at: "2026-06-15T08:00:00Z", source: "garmin_fit", rmssd: 48}.write(t, db, uid)
	before := hrvTime(t, "2026-06-15T07:00:00Z")
	if got, want := hrvDaysText(t, db, uid, "2026-06-14", "2026-06-15", &before), "2026-06-15 snapshot 40 15T06:00"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// An entry without a time is stored at midnight UTC, which can be later than
// the start of an activity on the same local day.
func TestHRVDateOnlyBeforeAnInstant(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for zone, before := range map[string]string{
		"Australia/Sydney":    "2026-06-14T23:00:00Z", // 09:00 on the 15th
		"America/Los_Angeles": "2026-06-15T14:00:00Z", // 07:00 on the 15th
	} {
		uid := insertHealthTestUser(t, db, zone)
		for _, day := range []string{"2026-06-14", "2026-06-15", "2026-06-16"} {
			hrvReading{at: day + "T00:00:00Z", source: "mobile", rmssd: 40, dateOnly: true}.write(t, db, uid)
		}
		at := hrvTime(t, before)
		if got, want := hrvDaysText(t, db, uid, "2026-06-15", "2026-06-17", &at), "2026-06-15 snapshot 40 15T00:00"; got != want {
			t.Errorf("%s: got %q, want %q", zone, got, want)
		}
	}
}

func seriesText(t *testing.T, db *DB, uid, from, to string) string {
	t.Helper()
	entries, err := db.GetHealthHRV(t.Context(), uid, from, to)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		line := fmt.Sprintf("%s %s %s", e.CalendarDate, e.MeasuredAtUTC.UTC().Format("02T15:04"), e.SeriesKind)
		if e.RmssdMS != nil {
			line += fmt.Sprintf(" %g", *e.RmssdMS)
		}
		if e.WeeklyAvgMS != nil {
			line += fmt.Sprintf(" weekly %g", *e.WeeklyAvgMS)
		}
		if e.IsDayValue {
			line += " day"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// The weekly mean is a series of its own next to all single readings.
func TestHRVSeries(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "Etc/GMT+5")
	for day, mean := range map[string]float64{"2026-06-14": 55, "2026-06-15": 56, "2026-06-16": 57} {
		if err := db.UpsertHealthReadinessScore(t.Context(), &model.HealthReadinessScore{UserID: uid, CalendarDate: day, SourceType: "garmin", HRVWeeklyAvgMS: &mean}); err != nil {
			t.Fatal(err)
		}
	}
	// 23:30 on June 15 in the account zone.
	hrvReading{at: "2026-06-16T04:30:00Z", source: "garmin", rmssd: 51}.write(t, db, uid)
	hrvReading{at: "2026-06-16T04:00:00Z", source: "garmin"}.write(t, db, uid)
	writeHRVNight(t, db, uid, "2026-06-16T06:00:00Z", 1, time.Hour, 50, "2026-06-16")

	all := "2026-06-14 14T00:00 weekly_avg weekly 55\n" +
		"2026-06-15 15T00:00 weekly_avg weekly 56\n" +
		"2026-06-16 16T00:00 weekly_avg weekly 57\n" +
		"2026-06-15 16T04:00 snapshot\n" +
		"2026-06-15 16T04:30 snapshot 51 day\n" +
		"2026-06-16 16T06:00 night_avg 50 day"
	if got := seriesText(t, db, uid, "2026-06-14", "2026-06-16"); got != all {
		t.Errorf("days:\n%s\nwant\n%s", got, all)
	}
	if got, want := seriesText(t, db, uid, "2026-06-15", "2026-06-15"), "2026-06-15 15T00:00 weekly_avg weekly 56\n2026-06-15 16T04:00 snapshot\n2026-06-15 16T04:30 snapshot 51 day"; got != want {
		t.Errorf("one day:\n%s\nwant\n%s", got, want)
	}
	// Instants are exact.
	if got, want := seriesText(t, db, uid, "2026-06-16T00:00:01Z", "2026-06-16T04:30:00Z"), "2026-06-15 16T04:00 snapshot\n2026-06-15 16T04:30 snapshot 51 day"; got != want {
		t.Errorf("instants:\n%s\nwant\n%s", got, want)
	}

	latest, err := latestHRVEntry(t.Context(), db, uid)
	if err != nil || latest == nil || latest.CalendarDate != "2026-06-16" || latest.SeriesKind != model.HRVNightAvg || *latest.RmssdMS != 50 {
		t.Errorf("latest value of the same day: %+v %v", latest, err)
	}
	if err := db.UpsertHealthReadinessScore(t.Context(), &model.HealthReadinessScore{UserID: uid, CalendarDate: "2026-07-01", SourceType: "garmin", HRVWeeklyAvgMS: new(60.0)}); err != nil {
		t.Fatal(err)
	}
	latest, err = latestHRVEntry(t.Context(), db, uid)
	if err != nil || latest == nil || latest.CalendarDate != "2026-07-01" || *latest.WeeklyAvgMS != 60 || latest.RmssdMS != nil {
		t.Errorf("latest weekly mean: %+v %v", latest, err)
	}
	empty := insertHealthTestUser(t, db, "UTC")
	if latest, err := latestHRVEntry(t.Context(), db, empty); err != nil || latest != nil {
		t.Errorf("without data: %+v %v", latest, err)
	}
}

// The read-only role sees the days of the account set for the transaction only.
func TestHRVDaysReadonlyRole(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	owner, other := insertHealthTestUser(t, db, "UTC"), insertHealthTestUser(t, db, "UTC")
	hrvReading{at: "2026-06-15T06:00:00Z", source: "garmin", rmssd: 40}.write(t, db, owner)
	writeHRVNight(t, db, owner, "2026-06-16T02:00:00Z", 1, time.Hour, 50, "")
	if err := db.UpsertHealthReadinessScore(t.Context(), &model.HealthReadinessScore{UserID: owner, CalendarDate: "2026-06-17", SourceType: "garmin", HRVWeeklyAvgMS: new(55.0)}); err != nil {
		t.Fatal(err)
	}
	for user, want := range map[string]int{owner: 3, other: 0} {
		err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `SELECT set_config('role', public.skadia_db_role('skadia_readonly'), true), set_config('app.current_user_id', $1, true)`, user); err != nil {
				return err
			}
			days, err := HRVDays(t.Context(), tx, owner, "2026-06-14", "2026-06-18", "UTC", nil)
			if err == nil && len(days) != want {
				t.Errorf("account %s: %d days, want %d", user, len(days), want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var allowed bool
	if err := db.Pool.QueryRow(t.Context(), `WITH agent AS (SELECT public.skadia_db_role('skadia_sql_agent') AS role)
		SELECT has_function_privilege(role, 'health_hrv_days(uuid,date,date,text,timestamptz)', 'EXECUTE')
			OR has_table_privilege(role, 'health_hrv_night_values', 'SELECT')
			OR has_table_privilege(role, 'health_readiness_scores', 'SELECT') FROM agent`).Scan(&allowed); err != nil {
		t.Fatal(err)
	}
	if allowed {
		t.Error("free SQL of the assistant may read the HRV days")
	}
}

func TestRecentHRVByDay(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "Pacific/Kiritimati")
	loc, err := time.LoadLocation("Pacific/Kiritimati")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	at := func(days int) string { return today.AddDate(0, 0, days).Format(time.RFC3339) }
	for _, r := range []hrvReading{
		{at: at(0), source: "garmin", rmssd: 41},
		{at: at(-2), source: "garmin", rmssd: 42},
		{at: at(-3), source: "garmin", rmssd: 43},
	} {
		r.write(t, db, uid)
	}
	got, err := db.RecentHRVByDay(t.Context(), uid, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{today.Format(time.DateOnly): 41, today.AddDate(0, 0, -2).Format(time.DateOnly): 42}
	if !maps.Equal(got, want) {
		t.Errorf("RecentHRVByDay = %v, want %v", got, want)
	}
}

func TestHealthContextHRVBeforeStart(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	previous := hrvReading{at: "2026-06-14T06:00:00Z", source: "garmin", rmssd: 44}
	morning := hrvReading{at: "2026-06-15T06:00:00Z", source: "garmin", rmssd: 50}
	later := hrvReading{at: "2026-06-15T12:00:00Z", source: "garmin_fit", rmssd: 70}
	for name, tc := range map[string]struct {
		readings []hrvReading
		want     string
	}{
		"day of the activity":     {[]hrvReading{previous, morning, later}, "50 2026-06-15T06:00:00Z"},
		"previous day":            {[]hrvReading{previous, later}, "44 2026-06-14T06:00:00Z"},
		"nothing older than that": {[]hrvReading{{at: "2026-06-13T06:00:00Z", source: "garmin", rmssd: 40}, later}, ""},
		"only the day is known":   {[]hrvReading{previous, {at: "2026-06-15T01:00:00Z", source: "garmin", rmssd: 52, dateOnly: true}}, "52"},
		"by hand without a time":  {[]hrvReading{previous, {at: "2026-06-15T12:00:00Z", source: "manual", rmssd: 53, dateOnly: true}}, "53"},
		"by hand with a time":     {[]hrvReading{previous, {at: "2026-06-15T07:00:00Z", source: "manual", rmssd: 54}}, "54 2026-06-15T07:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			uid := insertHealthTestUser(t, db, "UTC")
			for _, r := range tc.readings {
				r.write(t, db, uid)
			}
			activity := insertHealthTestActivity(t, db, uid, hrvTime(t, "2026-06-15T10:00:00Z"))
			hc, err := db.GetHealthContextForActivity(t.Context(), uid, activity)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if hc != nil && hc.HrvRmssd != nil {
				got = fmt.Sprint(*hc.HrvRmssd)
				if hc.HrvMeasuredAt != nil {
					got += " " + *hc.HrvMeasuredAt
				}
			}
			if got != tc.want {
				t.Errorf("HRV = %q, want %q", got, tc.want)
			}
		})
	}
}

// Every reader shows the same value for a night of single values only.
func TestHRVNightValuesInEveryReader(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	today := time.Now().UTC().Truncate(24 * time.Hour)
	writeHRVNight(t, db, uid, today.Format(time.RFC3339), 3, time.Minute, 50, today.Format(time.DateOnly))
	day := today.Format(time.DateOnly)

	got := map[string]*float64{}
	entries, err := db.GetHealthHRV(t.Context(), uid, day, day)
	if err != nil || len(entries) != 1 {
		t.Fatalf("series: %+v %v", entries, err)
	}
	got["series"] = entries[0].RmssdMS
	overview, err := db.GetHealthOverview(t.Context(), uid)
	if err != nil || overview.LatestHRV == nil {
		t.Fatalf("overview: %+v %v", overview, err)
	}
	got["overview"] = overview.LatestHRV.RmssdMS
	activity, err := db.GetHealthContextForActivity(t.Context(), uid, insertHealthTestActivity(t, db, uid, today.Add(23*time.Hour)))
	if err != nil || activity == nil {
		t.Fatalf("activity: %+v %v", activity, err)
	}
	got["activity"] = activity.HrvRmssd
	recent, err := db.RecentHRVByDay(t.Context(), uid, 7)
	if err != nil {
		t.Fatal(err)
	}
	got["evaluations"] = new(recent[day])
	chart, err := db.GetHRVAnalysis(t.Context(), uid, today, &today)
	if err != nil || len(chart) != 1 || chart[0].RMSSD != nil {
		t.Fatalf("chart: %+v %v; want one day without a weekly mean", chart, err)
	}
	got["chart"] = chart[0].DayRMSSD
	if metrics, err := db.GetHealthMetrics(t.Context(), uid, today, &today); err != nil || len(metrics) != 1 || metrics[0].Name != "hrv_day" {
		t.Errorf("metrics: %+v %v; want only the value of the day", metrics, err)
	} else {
		got["metrics"] = &metrics[0].Current
	}
	for reader, value := range got {
		if value == nil || *value != 51 {
			t.Errorf("%s: %v, want 51", reader, value)
		}
	}
}
