package garmin

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
)

const (
	archiveDay = `{"calendarDate":"2026-06-15","includesWellnessData":true,"totalSteps":8000,"dailyStepGoal":7500,"totalDistanceMeters":6100.5,
		"currentDayRestingHeartRate":%d,"minHeartRate":44,"maxHeartRate":151,"totalKilocalories":2500,"activeKilocalories":600,"bmrKilocalories":1900,
		"allDayStress":{"aggregatorList":[{"type":"TOTAL","averageStressLevel":27}]},
		"bodyBattery":{"bodyBatteryStatList":[{"bodyBatteryStatType":"HIGHEST","statsValue":88},{"bodyBatteryStatType":"LOWEST","statsValue":21}]},
		"hydration":{"valueInML":1500,"goalInML":2400}}`
	platformDay = `{"calendarDate":"2026-06-15","includesWellnessData":true,"includesActivityData":true,
		"movement":{"steps":{"goal":7500,"value":8000,"distanceInMeters":6100.5}},"calories":{"burnedResting":1900,"burnedActive":600,"burnedTotal":2500},
		"heartRate":{"minValue":44,"maxValue":151,"restingValue":%d},"stress":{"avgLevel":27,"maxLevel":90},"bodyBattery":{"minValue":21,"maxValue":88},
		"hydration":{"goalInMl":2400,"goalInFractionalMl":2400.4,"consumedInFractionalMl":1500}}`
	archiveNight = `{"calendarDate":"2026-06-15","sleepStartTimestampGMT":"2026-06-14T21:00:00.0","sleepEndTimestampGMT":"2026-06-15T05:00:00.0",
		"deepSleepSeconds":4000,"lightSleepSeconds":17000,"remSleepSeconds":6800,"awakeSleepSeconds":1000,"averageRespiration":14.5,"awakeCount":2,"avgSleepStress":18,
		"sleepScores":{"overallScore":81}}`
	platformNight = `{"calendarDate":"2026-06-15","sleepStartTimestampGMT":1781470800000,"sleepEndTimestampGMT":1781499600000,
		"deepSleepSeconds":4000,"lightSleepSeconds":17000,"remSleepSeconds":6800,"awakeSleepSeconds":1000,"averageRespirationValue":14.5,"awakeCount":2,"avgSleepStress":18,
		"sleepScores":{"overall":{"value":81,"qualifierKey":"GOOD"},"remPercentage":{"value":24}}}`
)

func fromJSON[T any](t *testing.T, raw string) (value T) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

// A day has the same values in an archive and in the answer of the platform.
func TestPlatformDayIsTheDayOfTheArchive(t *testing.T) {
	for _, state := range []string{"2026-06-15T08:00:00", "2026-06-16T00:10:00"} {
		record := fromJSON[garminUDSRecord](t, fmt.Sprintf(archiveDay, 51))
		got, err := DailySummary("account", fromJSON[garminapi.DailySummary](t, fmt.Sprintf(platformDay, 51)), state)
		if want := record.summary("account", state); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("state %s: %+v %v, want %+v", state, got, err, want)
		}
	}
	night, err := SleepNight("account", fromJSON[garminapi.DailySleep](t, platformNight), "2026-06-16T08:00:00")
	record := fromJSON[garminSleepRecord](t, archiveNight)
	if err != nil || night.SleepStartUTC.Format(time.RFC3339) != "2026-06-14T21:00:00Z" || night.SleepEndUTC.Format(time.RFC3339) != "2026-06-15T05:00:00Z" ||
		*night.ScoreOverall != *record.SleepScores.OverallScore || night.ScoreRem != nil || *night.DeepSeconds != 4000 || *night.LightSeconds != 17000 ||
		*night.RemSeconds != 6800 || *night.AwakeSeconds != 1000 || *night.RespirationAvg != 14.5 || *night.AwakeCount != 2 || *night.AvgSleepStress != 18 {
		t.Errorf("night: %+v %v", night, err)
	}
}

func TestPlatformDaysWithoutValues(t *testing.T) {
	for name, tc := range map[string]struct {
		raw          string
		stored, worn bool
	}{
		"goals and basal rate": {`{"calendarDate":"2026-06-15","includesWellnessData":true,"movement":{"steps":{"goal":7500}},"calories":{"burnedResting":1900,"burnedTotal":1900},"hydration":{"goalInMl":2400}}`, false, false},
		"only zeros":           {`{"calendarDate":"2026-06-15","movement":{"steps":{"value":0,"distanceInMeters":0}},"heartRate":{"restingValue":0},"stress":{"avgLevel":-1}}`, false, false},
		"only an activity":     {`{"calendarDate":"2026-06-15","includesWellnessData":false,"includesActivityData":true,"calories":{"burnedActive":700}}`, true, false},
		"steps without pulse":  {`{"calendarDate":"2026-06-15","includesWellnessData":true,"movement":{"steps":{"value":4000}}}`, true, true},
		"an impossible pulse":  {`{"calendarDate":"2026-06-15","heartRate":{"restingValue":900},"movement":{"steps":{"value":99999999999}},"bodyBattery":{"maxValue":70}}`, true, true},
	} {
		day := fromJSON[garminapi.DailySummary](t, tc.raw)
		got, err := DailySummary("account", day, "2026-06-16T08:00:00")
		if err != nil || (got != nil) != tc.stored || WatchDayOf(day).Worn != tc.worn {
			t.Errorf("%s: %+v %v, worn %t", name, got, err, WatchDayOf(day).Worn)
		}
		if got != nil && (got.RestingHeartRate != nil || got.StressAvg != nil || got.TotalSteps != nil && *got.TotalSteps != 4000) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if _, err := DailySummary("account", garminapi.DailySummary{CalendarDate: "June"}, ""); err == nil {
		t.Error("a summary without a day is accepted")
	}

	start := int64(1781470800000)
	if got, err := SleepNight("account", garminapi.DailySleep{CalendarDate: "2026-06-15"}, ""); got != nil || err != nil {
		t.Errorf("no sleep: %+v %v", got, err)
	}
	if _, err := SleepNight("account", garminapi.DailySleep{CalendarDate: "2026-06-15", SleepStartTimestampGMT: &start}, ""); err == nil {
		t.Error("a night without an end is accepted")
	}
	for _, a := range []*garminapi.FitnessAge{nil, {}, {FitnessAge: new(0.0)}, {ChronologicalAge: new(40.0)}} {
		if got := FitnessAge("account", "2026-06-15", a, ""); got != nil {
			t.Errorf("no fitness age: %+v", got)
		}
	}
	if got := FitnessAge("account", "2026-06-15", &garminapi.FitnessAge{FitnessAge: new(31.5), LastUpdated: "2026-06-20"}, "s"); got.CalendarDate != "2026-06-15" || *got.FitnessAge != 31.5 || got.Origin.ExportState != "s" {
		t.Errorf("fitness age: %+v", got)
	}
}

// Archive and platform name the same day in both orders: one row, and the newer
// state counts, also downwards and shortly after midnight.
func TestArchiveAndPlatformOfADay(t *testing.T) {
	seed := testdb.Open(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	type reading struct {
		archive bool
		pulse   int
		state   string
	}
	for name, tc := range map[string]struct {
		in   []reading
		want int
	}{
		"corrected downwards": {[]reading{{true, 55, "2026-06-16"}, {false, 51, "2026-06-16T00:05:00"}}, 51},
		"older archive":       {[]reading{{false, 51, "2026-06-17T08:00:00"}, {true, 55, "2026-06-16"}}, 51},
		"newer archive":       {[]reading{{false, 55, "2026-06-17T08:00:00"}, {true, 51, "2026-06-18"}}, 51},
		"the running day":     {[]reading{{false, 55, "2026-06-15T23:59:59"}, {false, 51, "2026-06-16T00:00:01"}}, 51},
	} {
		for _, zone := range []string{"Pacific/Honolulu", "Pacific/Kiritimati"} {
			for _, reverse := range []bool{false, true} {
				uid := uuid.NewString()
				if _, err := seed.Exec(t.Context(), `INSERT INTO users(id, username, timezone, registration_source) VALUES($1, $2, $3, 'test')`, uid, "day_"+uid, zone); err != nil {
					t.Fatal(err)
				}
				ctx := dbaccount.As(t.Context(), uid)
				for i := range tc.in {
					if reverse {
						i = len(tc.in) - 1 - i
					}
					r := tc.in[i]
					record := fromJSON[garminUDSRecord](t, fmt.Sprintf(archiveDay, r.pulse))
					summary := record.summary(uid, r.state)
					if !r.archive {
						var err error
						if summary, err = DailySummary(uid, fromJSON[garminapi.DailySummary](t, fmt.Sprintf(platformDay, r.pulse)), r.state); err != nil {
							t.Fatal(err)
						}
					}
					if err := db.UpsertHealthDailySummary(ctx, summary); err != nil {
						t.Fatal(err)
					}
				}
				var rows, pulse int
				if err := seed.QueryRow(t.Context(), `SELECT count(*), max(resting_heart_rate) FROM health_daily_summary WHERE user_id = $1`, uid).Scan(&rows, &pulse); err != nil || rows != 1 || pulse != tc.want {
					t.Errorf("%s, %s, reversed %t: %d rows, pulse %d, %v, want %d", name, zone, reverse, rows, pulse, err, tc.want)
				}
			}
		}
	}
}
