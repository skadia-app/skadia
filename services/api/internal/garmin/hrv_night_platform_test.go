package garmin

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestHRVNightHasTheFormOfTheDevice(t *testing.T) {
	summary := garminapi.HRVSummary{
		CalendarDate: "2026-06-15", WeeklyAvg: new(47.0), LastNightAvg: new(48.0), LastNight5MinHigh: new(66.0),
		Baseline: &garminapi.BaselineScore{LowUpper: new(38.0), BalancedLow: new(41.0), BalancedUpper: new(55.0)}, Status: "BALANCED",
	}
	got, err := HRVNight("account", summary, "2026-06-15T08:00:00")
	if err != nil {
		t.Fatal(err)
	}
	if at := got.MeasuredAtUTC; at.Format(time.DateOnly) != "2026-06-15" || at.Hour() > 6 || at.Equal(at.Truncate(time.Second)) {
		t.Errorf("stored at %s; want an early time of the day that no other reading has", at)
	}
	if !got.Origin.DateOnly || got.Origin.ExportState != "2026-06-15T08:00:00" || got.SourceType != "garmin" || *got.RmssdMS != 48 {
		t.Errorf("got %+v", got)
	}
	var extra hrvStatusExtra
	if err := json.Unmarshal([]byte(*got.ExtraData), &extra); err != nil {
		t.Fatal(err)
	}
	want := hrvStatusExtra{new(47.0), new(48.0), new(66.0), new(38.0), new(41.0), new(55.0), "balanced"}
	if !reflect.DeepEqual(extra, want) {
		t.Errorf("extra = %s", *got.ExtraData)
	}

	weekly, err := HRVNight("account", garminapi.HRVSummary{CalendarDate: "2026-06-15", WeeklyAvg: new(47.0), LastNightAvg: new(0.0), Status: "ONBOARDING"}, "")
	if err != nil || weekly.RmssdMS != nil || *weekly.ExtraData != `{"weekly_avg_ms":47,"hrv_status":"none"}` {
		t.Errorf("only a weekly mean: %+v %v", weekly, err)
	}
	if got, err := HRVNight("account", garminapi.HRVSummary{CalendarDate: "2026-06-15", Status: "NONE"}, ""); got != nil || err != nil {
		t.Errorf("without values: %+v %v", got, err)
	}
	if _, err := HRVNight("account", garminapi.HRVSummary{CalendarDate: "15.06.2026", LastNightAvg: new(48.0)}, ""); err == nil {
		t.Error("an invalid day is accepted")
	}
}

// The night of the platform counts for its day after the one of the device and
// before all other readings, in every zone, for every reader.
func TestHRVNightOfThePlatform(t *testing.T) {
	seed := testdb.Open(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	const day = "2026-06-15"
	reading := func(at, source string, value float64) *model.HealthHRVSnapshot {
		measured, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		return &model.HealthHRVSnapshot{MeasuredAtUTC: measured, SourceType: source, RmssdMS: &value}
	}
	dayOnly := func(s *model.HealthHRVSnapshot) *model.HealthHRVSnapshot { s.Origin.DateOnly = true; return s }
	device := reading("2026-06-15T07:00:00Z", "garmin_fit", 52)
	device.ExtraData = new(`{"weekly_avg_ms":46,"last_night_avg_ms":52}`)
	night := func(mean *float64) *model.HealthHRVSnapshot {
		s, err := HRVNight("", garminapi.HRVSummary{CalendarDate: day, WeeklyAvg: new(47.0), LastNightAvg: mean,
			Baseline: &garminapi.BaselineScore{LowUpper: new(38.0)}, Status: "LOW"}, "2026-06-16T08:00:00")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	platform, weekly := night(new(48.0)), night(nil)
	noon := reading("2026-06-15T12:00:00Z", "garmin", 70)
	noon.TimeOfDay = new("morning")
	byHand := []*model.HealthHRVSnapshot{dayOnly(reading(day+"T12:00:00Z", "manual", 90)), dayOnly(reading(day+"T00:00:00Z", "mobile", 91))}

	for name, tc := range map[string]struct {
		in       []*model.HealthHRVSnapshot
		values   bool // single values of the night
		want     string
		readings int
	}{
		"alone":                   {[]*model.HealthHRVSnapshot{platform}, false, "48 weekly 47", 1},
		"device night":            {[]*model.HealthHRVSnapshot{platform, device}, true, "52 weekly 46", 2},
		"values of the night":     {[]*model.HealthHRVSnapshot{platform}, true, "48 weekly 47", 1},
		"reading at noon":         {[]*model.HealthHRVSnapshot{platform, noon}, true, "48 weekly 47", 2},
		"entries by hand":         {append([]*model.HealthHRVSnapshot{platform}, byHand...), false, "48 weekly 47", 3},
		"confirmed entry":         {[]*model.HealthHRVSnapshot{platform, device, dayOnly(reading(day+"T12:00:00Z", "manual_override", 33))}, false, "33 weekly 46", 3},
		"only a weekly mean":      {[]*model.HealthHRVSnapshot{weekly}, false, "- weekly 47", 0},
		"weekly mean and a night": {[]*model.HealthHRVSnapshot{weekly}, true, "60 weekly 47", 1},
	} {
		for _, zone := range []string{"UTC", "Pacific/Honolulu", "Pacific/Kiritimati"} {
			t.Run(name+" "+strings.ReplaceAll(zone, "/", " "), func(t *testing.T) {
				loc, err := time.LoadLocation(zone)
				if err != nil {
					t.Fatal(err)
				}
				for _, reverse := range []bool{false, true} {
					uid := uuid.NewString()
					if _, err := seed.Exec(t.Context(), `INSERT INTO users(id, username, timezone, registration_source) VALUES($1, $2, $3, 'test')`,
						uid, "hrv_"+uid, zone); err != nil {
						t.Fatal(err)
					}
					ctx := dbaccount.As(t.Context(), uid)
					for i := range tc.in {
						if reverse {
							i = len(tc.in) - 1 - i
						}
						s := *tc.in[i]
						s.UserID = uid
						if at := s.MeasuredAtUTC; !s.Origin.DateOnly { // a time on the clock of the account
							s.MeasuredAtUTC = time.Date(at.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), 0, 0, loc)
						}
						if err := db.UpsertHealthHRVSnapshot(ctx, &s); err != nil {
							t.Fatal(err)
						}
					}
					if tc.values {
						if err := db.UpsertHealthHRVNightValuesBatch(ctx, uid, []model.HealthHRVNightValue{
							{UserID: uid, TS: platform.MeasuredAtUTC.Add(3 * time.Hour), RmssdMS: 60, SourceType: "garmin_fit", CalendarDate: day},
						}); err != nil {
							t.Fatal(err)
						}
					}
					days, err := database.HRVDays(ctx, db.Pool, uid, "2026-06-13", "2026-06-17", zone, nil)
					if err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, d := range days {
						value := "-"
						if d.RmssdMS != nil {
							value = fmt.Sprint(*d.RmssdMS)
						}
						got = append(got, fmt.Sprintf("%s %s weekly %g", d.Day.Format(time.DateOnly), value, *d.WeeklyAvgMS))
					}
					if want := []string{day + " " + tc.want}; !reflect.DeepEqual(got, want) {
						t.Errorf("reverse %v: days %q, want %q", reverse, got, want)
					}

					// The series has the same value once, next to the other readings.
					entries, err := db.GetHealthHRV(ctx, uid, day, day)
					if err != nil {
						t.Fatal(err)
					}
					var readings int
					counted := "-"
					for _, e := range entries {
						if e.CalendarDate != day {
							t.Errorf("entry of %s in the series of %s", e.CalendarDate, day)
						}
						if e.RmssdMS != nil {
							readings++
						} else if e.SeriesKind != model.HRVWeeklyAvg {
							t.Errorf("entry without a value: %+v", e)
						}
						if e.IsDayValue {
							counted = fmt.Sprint(*e.RmssdMS)
						}
					}
					if counted != strings.Fields(tc.want)[0] {
						t.Errorf("reverse %v: value of the day in the series = %s, want %s", reverse, counted, tc.want)
					}
					if readings != tc.readings {
						t.Errorf("reverse %v: %d readings", reverse, readings)
					}
					overview, err := db.GetHealthOverview(ctx, uid)
					if err != nil || overview.LatestHRV == nil || overview.LatestHRV.CalendarDate != day {
						t.Fatalf("latest: %+v %v", overview, err)
					}
					if l := overview.LatestHRV; counted != "-" && fmt.Sprint(*l.RmssdMS) != counted || counted == "-" && *l.WeeklyAvgMS != 47 {
						t.Errorf("latest: %+v", l)
					}
				}
			})
		}
	}
}
