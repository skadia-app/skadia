package database

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestSumYearRidge(t *testing.T) {
	// One outing of 100 m on every day of two years, one of them a leap year.
	var outings []ridgeOuting
	for day := time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC); day.Year() > 2023; day = day.AddDate(0, 0, -1) {
		outings = append(outings, ridgeOuting{id: day.Format(time.DateOnly), day: day, Activities: 1, ElevationGainM: 100})
	}
	for _, tt := range []struct {
		today    string
		sameDays []int64 // of 2025 and 2024
	}{
		{"2025-02-28", []int64{59, 59}},
		{"2028-02-29", []int64{59, 60}},
		{"2025-03-01", []int64{60, 61}},
		{"2025-12-31", []int64{365, 366}},
	} {
		today, err := time.Parse(time.DateOnly, tt.today)
		if err != nil {
			t.Fatal(err)
		}
		ridge, _ := sumYearRidge(outings, today)
		if len(ridge.Years) != 2 {
			t.Fatalf("%d years, want 2", len(ridge.Years))
		}
		for i, year := range ridge.Years {
			if year.Year != 2025-i || year.SameDay.Activities != tt.sameDays[i] {
				t.Errorf("%s: %d has %d outings until the same day, want %d", tt.today, year.Year, year.SameDay.Activities, tt.sameDays[i])
			}
			var sum TrainingSums
			for w, week := range year.Weeks {
				sum.add(week.TrainingSums)
				want := int64(7)
				if w == 51 {
					want = 8 + int64(i)
				}
				if week.Week != w+1 || week.Activities != want {
					t.Errorf("%d: week %d at %d has %d days, want %d", year.Year, week.Week, w, week.Activities, want)
				}
			}
			if len(year.Weeks) != 52 || sum != year.Total {
				t.Errorf("%d: %d weeks with %+v in total, want 52 with %+v", year.Year, len(year.Weeks), sum, year.Total)
			}
		}
	}
}

func TestYearRidgeBiggestOuting(t *testing.T) {
	day := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	outing := func(id string, ascent, descent, distance float64, seconds int64) ridgeOuting {
		return ridgeOuting{id: id, day: day, Activities: 1, ElevationGainM: ascent, ElevationLossM: descent, DistanceM: distance, MovingTimeS: seconds}
	}
	ridge, biggest := sumYearRidge([]ridgeOuting{
		outing("short", 900, 100, 5000, 9000),
		outing("quick", 900, 800, 8000, 3000),
		outing("slow", 900, 800, 8000, 4000),
		outing("down", 0, 1200, 8000, 4000),
		outing("flat", 0, 0, 90000, 9999),
	}, day)
	week := ridge.Years[0].Weeks[0]
	if week.MostAscent != "slow" || week.MostDescent != "down" || len(biggest) != 2 {
		t.Errorf("biggest = %s and %s of %d, want slow and down", week.MostAscent, week.MostDescent, len(biggest))
	}
}

func TestYearRidge(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	e.exec(`UPDATE users SET timezone = 'Europe/Berlin' WHERE id = $1`, e.user)
	stranger := vcUser(t, e.ctx, e.pool)
	insert := func(user, title, zone, startedAt string, ascent, lift float64, excluded bool) {
		t.Helper()
		e.exec(`INSERT INTO activities (user_id, title, title_is_manual, sport_type, timezone, started_at, ended_at, file_hash, moving_time_s,
				distance_m, elevation_gain_m, elevation_loss_m, lift_count, lift_ascent_m, exclude_from_stats)
			VALUES ($1, $2, true, 'hiking', $3, $4::timestamptz, $4::timestamptz + interval '1 hour', gen_random_uuid()::text, 3600,
				10000, $5, 300, 1, $6, $7)`, user, title, zone, startedAt, ascent, lift, excluded)
	}
	// The evening of 31 December where it took place, already January elsewhere.
	insert(e.user, "New Year's Eve", "America/New_York", "2025-01-01 03:00Z", 400, 0, false)
	// With its lift this would be the biggest of the week.
	insert(e.user, "With a lift", "Europe/Berlin", "2026-01-02 09:00Z", 1500, 1200, false)
	insert(e.user, "On foot", "Europe/Berlin", "2026-01-03 09:00Z", 700, 0, false)
	insert(e.user, "Excluded", "Europe/Berlin", "2026-01-03 15:00Z", 3000, 0, true)
	insert(e.user, "Tomorrow", "Europe/Berlin", "2026-01-05 09:00Z", 3000, 0, false)
	insert(stranger, "Foreign", "Europe/Berlin", "2026-01-03 09:00Z", 5000, 0, false)

	// Today is the 4th in the zone of the account, the 3rd in UTC.
	got, err := db.yearRidge(dbaccount.As(e.ctx, e.user), e.user, time.Date(2026, 1, 3, 23, 30, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got.Today != "2026-01-04" || len(got.Years) != 2 || got.Years[0].Year != 2026 || got.Years[1].Year != 2024 {
		t.Fatalf("today %s with years %+v, want 2026-01-04 with 2026 and 2024", got.Today, got.Years)
	}
	running, before := got.Years[0], got.Years[1]
	want := TrainingSums{Activities: 2, MovingTimeS: 7200, DistanceM: 20000, ElevationGainM: 1000, ElevationLossM: 600, LiftsDeducted: LiftsDeducted{Ascent: true}}
	if running.Total != want || running.SameDay != want || len(running.Weeks) != 1 || running.Weeks[0].Week != 1 || running.Weeks[0].TrainingSums != want {
		t.Errorf("2026 = %+v, want %+v in the first week", running, want)
	}
	if before.Total.Activities != 1 || before.SameDay != (TrainingSums{}) || len(before.Weeks) != 1 || before.Weeks[0].Week != 52 {
		t.Errorf("2024 = %+v, want one outing in the last week", before)
	}
	if !slices.IsSortedFunc(got.Tours, func(a, b RidgeTour) int { return strings.Compare(b.Date, a.Date) }) {
		t.Errorf("tours = %+v, want the newest first", got.Tours)
	}
	tours := map[string]RidgeTour{}
	for _, tour := range got.Tours {
		tours[tour.ID] = tour
	}
	if tour := tours[running.Weeks[0].MostAscent]; tour.Title == nil || *tour.Title != "On foot" || tour.ElevationGainM != 700 || tour.Date != "2026-01-03" || tour.SportType != "hiking" {
		t.Errorf("biggest outing of the week = %+v, want the one on foot", tour)
	}
	if tour := tours[before.Weeks[0].MostAscent]; tour.Date != "2024-12-31" {
		t.Errorf("outing of 2024 = %+v, want the local date", tour)
	}

	empty, err := db.yearRidge(dbaccount.As(e.ctx, e.user), e.user, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || empty.Years == nil || len(empty.Years) != 0 || empty.Tours == nil || len(empty.Tours) != 0 {
		t.Errorf("before the first outing = %+v (%v), want empty lists", empty, err)
	}
}
