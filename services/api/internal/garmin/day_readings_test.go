package garmin

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// readings of samples, like "12:00:00 pulse 61".
func readings(samples []model.MonitoringSample) []string {
	list := []string{}
	for _, s := range samples {
		for _, field := range []struct {
			name  string
			value *int16
		}{{"pulse", s.HeartRate}, {"battery", s.BodyBattery}, {"oxygen", s.SpO2Pct}} {
			if field.value != nil {
				list = append(list, fmt.Sprintf("%s %s %d", s.TS.UTC().Format(time.TimeOnly), field.name, *field.value))
			}
		}
	}
	return list
}

func TestDayReadings(t *testing.T) {
	day := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	ten := day.Add(10 * time.Hour).UnixMilli()
	pulse := func(raw string) ([]model.MonitoringSample, error) {
		return PulseOfDay("account", day, new(fromJSON[garminapi.DailyHeartRate](t, raw)))
	}
	battery := func(raw string) ([]model.MonitoringSample, error) {
		return BodyBatteryOfDay("account", fromJSON[garminapi.BodyBatteryDailyReport](t, raw))
	}
	oxygen := func(raw string) ([]model.MonitoringSample, error) {
		return OxygenOfDay("account", day, new(fromJSON[garminapi.DailySpO2](t, raw)))
	}
	const (
		pulseColumns   = `"heartRateValueDescriptors":[{"key":"timestamp","index":0},{"key":"heartrate","index":1}]`
		batteryColumns = `"date":"2026-05-10","bodyBatteryValueDescriptorDTOList":[{"bodyBatteryValueDescriptorIndex":0,"bodyBatteryValueDescriptorKey":"bodyBatteryTimestamp"},
			{"bodyBatteryValueDescriptorIndex":1,"bodyBatteryValueDescriptorKey":"bodyBatteryStatus"},{"bodyBatteryValueDescriptorIndex":2,"bodyBatteryValueDescriptorKey":"bodyBatteryLevel"}]`
		oxygenColumns = `"spO2SingleValuesDescriptorList":[{"spo2ValueDescriptorIndex":1,"spo2ValueDescriptorKey":"timestamp"},{"spo2ValueDescriptorIndex":0,"spo2ValueDescriptorKey":"reading"}]`
	)
	for name, tc := range map[string]struct {
		convert func(string) ([]model.MonitoringSample, error)
		raw     string
		want    []string
		fails   bool
	}{
		"pulse": {pulse, fmt.Sprintf(`{%s,"heartRateValues":[[%d,62],[%d,61],[%d,null],[%d,-1],[%d,0],[%d,255],[%d,900]]}`,
			pulseColumns, ten+120000, ten, ten+240000, ten+360000, ten+480000, ten+600000, ten+720000), []string{"10:00:00 pulse 61", "10:02:00 pulse 62"}, false},
		"pulse without values":   {pulse, fmt.Sprintf(`{%s,"heartRateValues":[[%d,null],[%d,-1]]}`, pulseColumns, ten, ten+120000), nil, false},
		"pulse without a list":   {pulse, `{"restingHeartRate":50,"heartRateValues":null}`, nil, false},
		"undescribed pulse":      {pulse, fmt.Sprintf(`{"heartRateValues":[[%d,62]]}`, ten), nil, true},
		"one column for both":    {pulse, fmt.Sprintf(`{"heartRateValueDescriptors":[{"key":"timestamp","index":0},{"key":"heartrate","index":0}],"heartRateValues":[[%d,62]]}`, ten), nil, true},
		"index between columns":  {pulse, fmt.Sprintf(`{"heartRateValueDescriptors":[{"key":"timestamp","index":0},{"key":"heartrate","index":1.5}],"heartRateValues":[[%d,62]]}`, ten), nil, true},
		"times in seconds":       {pulse, fmt.Sprintf(`{%s,"heartRateValues":[[%d,62]]}`, pulseColumns, ten/1000), nil, true},
		"values as text":         {pulse, fmt.Sprintf(`{%s,"heartRateValues":[[%d,"secret"]]}`, pulseColumns, ten), nil, true},
		"one reading without at": {pulse, fmt.Sprintf(`{%s,"heartRateValues":[[null,62],[%d,61]]}`, pulseColumns, ten), []string{"10:00:00 pulse 61"}, false},
		"body battery named twice": {battery, fmt.Sprintf(`{%s,"bodyBatteryValuesArray":[[%d,"MEASURED",80],[%d,"MEASURED",80],[%d,"MEASURED",0],[%d,"MEASURED",101],[%d,"MEASURED",-2],[%d]]}`,
			batteryColumns, ten, ten, ten+180000, ten+360000, ten+540000, ten+720000), []string{"10:00:00 battery 80", "10:03:00 battery 0"}, false},
		"a day without the watch":    {battery, fmt.Sprintf(`{"date":"2026-05-10","bodyBatteryValueDescriptorDTOList":[],"bodyBatteryValuesArray":[[%d,null],[%d,null]]}`, ten, ten+900000), nil, false},
		"undescribed body battery":   {battery, fmt.Sprintf(`{"date":"2026-05-10","bodyBatteryValuesArray":[[%d,null],[%d,80]]}`, ten, ten+900000), nil, true},
		"values alone":               {battery, `{"date":"2026-05-10","bodyBatteryValuesArray":[[null,80],[81]]}`, nil, true},
		"body battery without a day": {battery, `{"bodyBatteryValuesArray":[]}`, nil, true},
		"oxygen in another order": {oxygen, fmt.Sprintf(`{%s,"spO2SingleValues":[[95,%d],[97,%d],[240,%d],[0,%d]]}`,
			oxygenColumns, ten, ten, ten+60000, ten+120000), []string{"10:00:00 oxygen 97"}, false},
		"only hourly means": {oxygen, fmt.Sprintf(`{%s,"spO2SingleValues":null,"averageSpO2":96,"spO2HourlyAverages":[[%d,96]]}`, oxygenColumns, ten), nil, false},
	} {
		got, err := tc.convert(tc.raw)
		if (err != nil) != tc.fails || !slices.Equal(readings(got), tc.want) {
			t.Errorf("%s: %v, %v, want %v", name, readings(got), err, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "62")) {
			t.Errorf("%s: the error names a reading: %v", name, err)
		}
		for _, s := range got {
			if s.UserID != "account" || s.SpO2Confidence != nil {
				t.Errorf("%s: %+v", name, s)
			}
		}
	}
	for name, convert := range map[string]func() ([]model.MonitoringSample, error){
		"pulse":  func() ([]model.MonitoringSample, error) { return PulseOfDay("account", day, nil) },
		"oxygen": func() ([]model.MonitoringSample, error) { return OxygenOfDay("account", day, nil) },
	} {
		if got, err := convert(); got != nil || err != nil {
			t.Errorf("no answer about %s: %v, %v", name, got, err)
		}
	}
}

// platformAccount is an account in a zone with a session of the stand-in.
func platformAccount(t *testing.T, zone string, health garmintest.Health) (*database.DB, string, *garminapi.Session) {
	t.Helper()
	seed := testdb.Open(t)
	user := insertGarminProgressTestUser(t, &database.DB{Pool: seed})
	if _, err := seed.Exec(t.Context(), `UPDATE users SET timezone = $2 WHERE id = $1`, user, zone); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	server := &garmintest.Server{}
	server.SetHealth(key, health)
	session, err := server.Client(t).Open(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	pool, accounts := strict.Open(t)
	return &database.DB{Pool: pool, Accounts: accounts}, user, session
}

// The readings of the platform belong to the day of the account, also west and
// east of UTC and when the clocks change.
func TestPlatformReadingsBelongToTheirDay(t *testing.T) {
	for _, tc := range []struct{ zone, day string }{
		{"America/Los_Angeles", "2026-05-10"}, {"Pacific/Auckland", "2026-05-10"},
		{"Europe/Berlin", "2026-03-29"}, {"Europe/Berlin", "2025-10-26"},
	} {
		t.Run(tc.zone+" "+tc.day, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			day, err := time.Parse(time.DateOnly, tc.day)
			if err != nil {
				t.Fatal(err)
			}
			// Two days, each from midnight to midnight of the account.
			var health garmintest.Health
			counts := map[string]int{}
			for d := range 2 {
				date := day.AddDate(0, 0, d)
				name := date.Format(time.DateOnly)
				end := time.Date(date.Year(), date.Month(), date.Day()+1, 0, 0, 0, 0, loc)
				var pulse, battery, oxygen []garmintest.Reading
				for at := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, loc); at.Before(end); at = at.Add(15 * time.Minute) {
					counts[name]++
					pulse = append(pulse, garmintest.Reading{At: at, Value: new(float64(60 + d))})
					battery = append(battery, garmintest.Reading{At: at.Add(3 * time.Minute), Value: new(float64(40 + d))})
					oxygen = append(oxygen, garmintest.Reading{At: at, Value: new(float64(95 + d))}, garmintest.Reading{At: at.Add(time.Minute)})
				}
				health.Pulse = append(health.Pulse, garmintest.PulseOf(name, pulse...))
				health.BodyBattery = append(health.BodyBattery, garmintest.BodyBatteryOf(name, battery...))
				health.Oxygen = append(health.Oxygen, garmintest.OxygenOf(name, oxygen...))
			}
			db, user, session := platformAccount(t, tc.zone, health)
			ctx := dbaccount.As(t.Context(), user)
			for read := range 2 {
				reports, err := session.BodyBattery(ctx, day, day.AddDate(0, 0, 1), 96)
				if err != nil || len(reports) != 2 {
					t.Fatalf("%d days, %v", len(reports), err)
				}
				for d := range 2 {
					date := day.AddDate(0, 0, d)
					name := date.Format(time.DateOnly)
					pulse, err := session.HeartRate(ctx, date)
					if err != nil {
						t.Fatal(err)
					}
					oxygen, err := session.SpO2(ctx, date)
					if err != nil {
						t.Fatal(err)
					}
					pulses, err := PulseOfDay(user, date, pulse)
					if err != nil {
						t.Fatal(err)
					}
					batteries, err := BodyBatteryOfDay(user, reports[d])
					if err != nil || reports[d].Date != name {
						t.Fatal(reports[d].Date, err)
					}
					oxygens, err := OxygenOfDay(user, date, oxygen)
					if err != nil {
						t.Fatal(err)
					}
					for kind, samples := range map[string][]model.MonitoringSample{"pulse": pulses, "battery": batteries, "oxygen": oxygens} {
						want := counts[name]
						if read > 0 {
							want = 0
						}
						if added, err := db.SupplementMonitoringSamples(ctx, user, samples); err != nil || added != want || len(samples) != counts[name] {
							t.Errorf("read %d, %s of %s: added %d of %d, %v, want %d", read, kind, name, added, len(samples), err, want)
						}
					}
				}
			}
			daily, err := db.GetMonitoringDaily(ctx, user, day, day.AddDate(0, 0, 1))
			if err != nil || len(daily) != 2 {
				t.Fatalf("%d days, %v", len(daily), err)
			}
			for d, got := range daily {
				if !got.TS.Equal(day.AddDate(0, 0, d)) || !slices.Equal(readings([]model.MonitoringSample{got}),
					[]string{fmt.Sprintf("00:00:00 pulse %d", 60+d), fmt.Sprintf("00:00:00 battery %d", 40+d), fmt.Sprintf("00:00:00 oxygen %d", 95+d)}) {
					t.Errorf("day %d: %+v", d, got)
				}
			}
		})
	}
	// A day the platform knows nothing about.
	db, user, session := platformAccount(t, "Europe/Berlin", garmintest.Health{})
	day := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	pulse, err := session.HeartRate(t.Context(), day)
	if err != nil {
		t.Fatal(err)
	}
	samples, err := PulseOfDay(user, day, pulse)
	if err != nil || len(samples) != 0 {
		t.Fatalf("%v, %v", samples, err)
	}
	if added, err := db.SupplementMonitoringSamples(dbaccount.As(t.Context(), user), user, samples); err != nil || added != 0 {
		t.Errorf("added %d, %v", added, err)
	}
}

// A device file and the platform name the same time and others, in both orders.
// The day chart and the combined values read both.
func TestDeviceFileAndPlatformOfADay(t *testing.T) {
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	day := at.Truncate(24 * time.Hour)
	stress := mesgdef.NewStressLevel(nil)
	stress.StressLevelTime, stress.StressLevelValue = at, 20
	stress.UnknownFields = []proto.Field{syntheticField(3, basetype.Sint8, proto.Int8(50))}
	oxygen := mesgdef.NewSpo2Data(nil)
	oxygen.Timestamp, oxygen.ReadingSpo2, oxygen.ReadingConfidence = at, 97, 90
	file, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileMonitoringB, at), monitoringAnchor(at.Add(-time.Minute)),
		shortHeartRate(at, 61), stress.ToMesg(nil), oxygen.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	reading := func(after time.Duration, v float64) garmintest.Reading {
		return garmintest.Reading{At: at.Add(after), Value: &v}
	}
	health := garmintest.Health{
		Pulse:       []garminapi.DailyHeartRate{garmintest.PulseOf("2026-03-10", reading(0, 90), reading(2*time.Minute, 65))},
		BodyBattery: []garminapi.BodyBatteryDailyReport{garmintest.BodyBatteryOf("2026-03-10", reading(0, 30), reading(3*time.Minute, 40))},
		Oxygen:      []garminapi.DailySpO2{garmintest.OxygenOf("2026-03-10", reading(0, 99), reading(time.Minute, 95))},
	}
	for _, tc := range []struct {
		name          string
		platformFirst bool
		oxygen        int // at the time both name
	}{{"device first", false, 97}, {"platform first", true, 99}} {
		t.Run(tc.name, func(t *testing.T) {
			db, user, session := platformAccount(t, "Europe/Berlin", health)
			ctx := dbaccount.As(t.Context(), user)
			device := func() {
				if skipped, err := processMonitoringBFIT(ctx, db, &archiveOnly{}, file, user); err != nil || skipped != "" {
					t.Fatalf("device file: %q, %v", skipped, err)
				}
			}
			platform := func() {
				pulse, err := session.HeartRate(ctx, day)
				if err != nil {
					t.Fatal(err)
				}
				reports, err := session.BodyBattery(ctx, day, day, 96)
				if err != nil {
					t.Fatal(err)
				}
				saturation, err := session.SpO2(ctx, day)
				if err != nil {
					t.Fatal(err)
				}
				pulses, err := PulseOfDay(user, day, pulse)
				if err != nil {
					t.Fatal(err)
				}
				if len(reports) != 1 {
					t.Fatalf("%d days", len(reports))
				}
				batteries, err := BodyBatteryOfDay(user, reports[0])
				if err != nil {
					t.Fatal(err)
				}
				oxygens, err := OxygenOfDay(user, day, saturation)
				if err != nil {
					t.Fatal(err)
				}
				for _, samples := range [][]model.MonitoringSample{pulses, batteries, oxygens} {
					if _, err := db.SupplementMonitoringSamples(ctx, user, samples); err != nil {
						t.Fatal(err)
					}
				}
			}
			steps := []func(){device, platform}
			if tc.platformFirst {
				slices.Reverse(steps)
			}
			for _, step := range append(steps, platform) {
				step()
			}

			single, err := db.GetMonitoringSamples(ctx, user, day, day.AddDate(0, 0, 1))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"12:00:00 pulse 61", "12:00:00 battery 50", fmt.Sprintf("12:00:00 oxygen %d", tc.oxygen),
				"12:01:00 oxygen 95", "12:02:00 pulse 65", "12:03:00 battery 40"}
			if got := readings(single); !slices.Equal(got, want) {
				t.Errorf("single: %v, want %v", got, want)
			}
			if first := single[0]; first.Stress == nil || *first.Stress != 20 || (first.SpO2Confidence != nil) != (tc.oxygen == 97) {
				t.Errorf("sample of both: %+v", first)
			}
			daily, err := db.GetMonitoringDaily(ctx, user, day, day)
			if err != nil {
				t.Fatal(err)
			}
			hourly, err := db.GetMonitoringSamplesBucketed(ctx, user, day, day.AddDate(0, 0, 1), "1h")
			if err != nil {
				t.Fatal(err)
			}
			for name, rows := range map[string][]model.MonitoringSample{"00:00:00": daily, "12:00:00": hourly} {
				want := []string{name + " pulse 63", name + " battery 40", fmt.Sprintf("%s oxygen %d", name, (tc.oxygen+95)/2)}
				if got := readings(rows); !slices.Equal(got, want) {
					t.Errorf("combined: %v, want %v", got, want)
				}
			}
		})
	}
}
