package garminconnect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// healthTables are the tables that hold the fetched values.
var healthTables = []string{"health_daily_summary", "health_sleep", "health_snapshots", "health_weight_entries", "health_fitness_age", "health_monitoring_samples"}

// healthAccount is one whose Garmin account has health values.
type healthAccount struct {
	*account
	health garmintest.Health
	// curves are the values over a day in Garmin, by kind and day. send has the
	// server answer with them.
	curves    map[database.GarminHealthKind]map[string][]int
	today     time.Time
	published int // how often the readiness was to be computed again
	// kept are the values stored before days passed, as stored lists them.
	kept []string
}

// newHealthAccount has every kind switched on, and n activities in Garmin. Its day
// neither ended a few hours ago nor ends soon.
func newHealthAccount(t *testing.T, n int) *healthAccount {
	t.Helper()
	a := &healthAccount{account: newAccount(t, n), health: garmintest.Health{FitnessAge: map[string]float64{}}}
	a.curves = map[database.GarminHealthKind]map[string][]int{}
	for _, kind := range database.GarminCurves {
		a.curves[kind] = map[string][]int{}
	}
	t.Cleanup(func() {
		// These rows keep the account from being deleted.
		for _, table := range append([]string{"background_jobs"}, healthTables...) {
			if _, err := a.owner.Exec(context.Background(), `DELETE FROM `+table+` WHERE user_id = $1`, a.user); err != nil {
				t.Errorf("clean up %s: %v", table, err)
			}
		}
	})
	switch hour := time.Now().UTC().Hour(); {
	case hour < 6:
		a.exec(`UPDATE users SET timezone = 'Etc/GMT-6' WHERE id = $1`, a.user) // six hours ahead
	case hour >= 20:
		a.exec(`UPDATE users SET timezone = 'Etc/GMT+6' WHERE id = $1`, a.user)
	}
	now, err := a.fetcher.DB.AccountNow(a.ctx, a.user)
	if err != nil {
		t.Fatal(err)
	}
	a.today = database.CalendarDay(now)
	a.fetcher.DB.PublishHealthAnalytics = func(string) error { a.published++; return nil }
	a.change(func(c *database.GarminConnection) { switchAll(c, true) })
	return a
}

func switchAll(c *database.GarminConnection, on bool) {
	for _, kind := range database.GarminHealthKinds {
		c.SwitchHealth(kind, on)
	}
}

func (a *healthAccount) day(ago int) string { return a.today.AddDate(0, 0, -ago).Format(time.DateOnly) }

// send gives Garmin the values of the account.
func (a *healthAccount) send() {
	a.health.Pulse, a.health.BodyBattery, a.health.Oxygen = nil, nil, nil
	for kind, days := range a.curves {
		for day, values := range days {
			var readings []garmintest.Reading
			for i, v := range values {
				readings = append(readings, garmintest.Reading{At: parseDay(day).Add(10*time.Hour + time.Duration(i)*3*time.Minute), Value: new(float64(v))})
			}
			switch kind {
			case database.GarminPulse:
				a.health.Pulse = append(a.health.Pulse, garmintest.PulseOf(day, readings...))
			case database.GarminBodyBattery:
				a.health.BodyBattery = append(a.health.BodyBattery, garmintest.BodyBatteryOf(day, readings...))
			case database.GarminOxygen:
				a.health.Oxygen = append(a.health.Oxygen, garmintest.OxygenOf(day, readings...))
			}
		}
	}
	a.garmin.SetHealth("key", a.health)
}

// curve gives Garmin values over these days, and names them in the list of days.
func (a *healthAccount) curve(kind database.GarminHealthKind, ago ...int) {
	for _, n := range ago {
		a.curves[kind][a.day(n)] = []int{60 + n%30, 61 + n%30}
	}
	a.name(kind, ago...)
}

// name has the list of days name a value of a kind for these days.
func (a *healthAccount) name(kind database.GarminHealthKind, ago ...int) {
	for _, n := range ago {
		i := slices.IndexFunc(a.health.Days, func(d garminapi.DailySummary) bool { return d.CalendarDate == a.day(n) })
		if i < 0 {
			i, a.health.Days = len(a.health.Days), append(a.health.Days, garminapi.DailySummary{CalendarDate: a.day(n)})
		}
		switch d := &a.health.Days[i]; kind {
		case database.GarminPulse:
			d.HeartRate = &garminapi.HeartRateV2{RestingValue: new(float64(45 + n%10))}
		case database.GarminBodyBattery:
			d.BodyBattery = &garminapi.BodyBatteryV2{MaxValue: new(90.0)}
		case database.GarminOxygen:
			d.PulseOx = &garminapi.PulseOxV2{AvgValue: new(96.0)}
		}
	}
	a.send()
}

// wear gives Garmin values of a watch for these days, counted back from today.
// A day without a pulse has no resting one, and no curves either.
func (a *healthAccount) wear(pulse bool, ago ...int) {
	for _, n := range ago {
		day := a.day(n)
		d := garminapi.DailySummary{CalendarDate: day, Movement: &garminapi.MovementV2{Steps: &garminapi.MovementValueV2{Value: new(float64(4000 + n))}}}
		if pulse {
			d.HeartRate = &garminapi.HeartRateV2{RestingValue: new(float64(45 + n%10))}
		}
		a.health.Days = append(a.health.Days, d)
		wake := a.today.AddDate(0, 0, -n).Add(5 * time.Hour)
		a.health.Nights = append(a.health.Nights, garminapi.DailySleep{CalendarDate: day,
			SleepStartTimestampGMT: new(wake.Add(-7 * time.Hour).UnixMilli()), SleepEndTimestampGMT: new(wake.UnixMilli())})
		a.health.HRV = append(a.health.HRV, garminapi.HRVSummary{CalendarDate: day, LastNightAvg: new(float64(50 + n%20))})
		a.health.FitnessAge[day] = 30 + float64(n%90)/10
	}
	if pulse && a.curves != nil {
		a.curve(database.GarminPulse, ago...)
		a.curve(database.GarminBodyBattery, ago...)
	}
	a.send()
}

func (a *healthAccount) weigh(ago int, grams float64) {
	at := float64(a.today.AddDate(0, 0, -ago).Add(6 * time.Hour).UnixMilli())
	a.health.Weights = append(a.health.Weights, garminapi.DailyWeightSummary{SummaryDate: a.day(ago),
		AllWeightMetrics: []garminapi.DateWeight{{CalendarDate: a.day(ago), Weight: &grams, TimestampGMT: &at}}})
	a.send()
}

// stored lists all values, each with its kind and day first.
func (a *healthAccount) stored() []string {
	a.t.Helper()
	rows, err := a.owner.Query(a.t.Context(), `
		SELECT 'daily ' || calendar_date || ' ' || total_steps || ' ' || COALESCE(resting_heart_rate::text, '-') FROM health_daily_summary WHERE user_id = $1
		UNION ALL SELECT 'sleep ' || calendar_date || ' ' || extract(epoch FROM sleep_end_utc - sleep_start_utc)::int FROM health_sleep WHERE user_id = $1
		UNION ALL SELECT 'hrv ' || (measured_at_utc AT TIME ZONE 'UTC')::date || ' ' || rmssd_ms::int FROM health_snapshots WHERE user_id = $1
		UNION ALL SELECT 'weight ' || (measured_at_utc AT TIME ZONE 'UTC')::date || ' ' || weight_g FROM health_weight_entries WHERE user_id = $1
		UNION ALL SELECT 'fitness_age ' || calendar_date || ' ' || round(fitness_age::numeric, 1) FROM health_fitness_age WHERE user_id = $1
		UNION ALL SELECT kind || ' ' || (ts AT TIME ZONE 'UTC')::date || ' ' || string_agg(value::text, ',' ORDER BY ts) FROM health_monitoring_samples,
			LATERAL (VALUES ('heart_rate', heart_rate), ('body_battery', body_battery), ('oxygen', spo2_pct)) v(kind, value) WHERE user_id = $1 AND value IS NOT NULL GROUP BY kind, (ts AT TIME ZONE 'UTC')::date
		ORDER BY 1`, a.user)
	if err != nil {
		a.t.Fatal(err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		a.t.Fatal(err)
	}
	for _, v := range a.kept {
		kind, rest, _ := strings.Cut(v, " ")
		if of := kind + " " + rest[:len(time.DateOnly)]; !slices.ContainsFunc(list, func(v string) bool { return strings.HasPrefix(v, of) }) {
			list = append(list, v)
		}
	}
	slices.Sort(list)
	return list
}

// expected lists what Garmin has in the same form.
func (a *healthAccount) expected() (list []string) {
	for _, d := range a.health.Days {
		if d.Movement == nil {
			continue
		}
		pulse := "-"
		if d.HeartRate != nil {
			pulse = fmt.Sprint(*d.HeartRate.RestingValue)
		}
		list = append(list, fmt.Sprintf("daily %s %v %s", d.CalendarDate, *d.Movement.Steps.Value, pulse))
	}
	for _, d := range a.health.Nights {
		if d.SleepEndTimestampGMT != nil {
			list = append(list, fmt.Sprintf("sleep %s %d", d.CalendarDate, (*d.SleepEndTimestampGMT-*d.SleepStartTimestampGMT)/1000))
		}
	}
	for _, d := range a.health.HRV {
		list = append(list, fmt.Sprintf("hrv %s %v", d.CalendarDate, *d.LastNightAvg))
	}
	for _, d := range a.health.Weights {
		if w := d.AllWeightMetrics[0]; w.TimestampGMT != nil {
			list = append(list, fmt.Sprintf("weight %s %v", d.SummaryDate, *w.Weight))
		}
	}
	for day, age := range a.health.FitnessAge {
		list = append(list, fmt.Sprintf("fitness_age %s %.1f", day, age))
	}
	for kind, days := range a.curves {
		for day, values := range days {
			list = append(list, fmt.Sprintf("%s %s %s", kind, day, strings.ReplaceAll(strings.Trim(fmt.Sprint(values), "[]"), " ", ",")))
		}
	}
	slices.Sort(list)
	return list
}

func (a *healthAccount) wantValues(step string, want []string) {
	a.t.Helper()
	got := a.stored()
	missing := slices.DeleteFunc(slices.Clone(want), func(v string) bool { return slices.Contains(got, v) })
	more := slices.DeleteFunc(slices.Clone(got), func(v string) bool { return slices.Contains(want, v) })
	if len(missing)+len(more) > 0 || len(got) != len(want) {
		a.t.Errorf("%s: %d values, want %d; missing %q, unexpected %q", step, len(got), len(want), missing, more)
	}
}

// wantDone checks that every kind that is switched on has its whole history.
func (a *healthAccount) wantDone(step string) {
	a.t.Helper()
	for _, h := range a.connection().Health {
		if h.Enabled && (!h.Complete || h.Problem != "" || len(h.SkippedDays) > 0) {
			a.t.Errorf("%s: %+v", step, h)
		}
	}
}

// later lets so much time pass. The clock cannot move, so everything else gets
// older, for whole days also the days of all values.
func (a *healthAccount) later(d time.Duration) {
	a.t.Helper()
	a.exec(`UPDATE garmin_connections SET next_fetch_at = next_fetch_at - $2::interval, throttled_until = throttled_until - $2::interval,
		day_requests = ARRAY(SELECT at - $2::interval FROM unnest(day_requests) at) WHERE user_id = $1`, a.user, d)
	a.exec(`UPDATE garmin_health SET due_at = due_at - $2::interval, retry_at = retry_at - $2::interval, read_at = read_at - $2::interval WHERE user_id = $1`, a.user, d)
	if days := int(d / (24 * time.Hour)); days > 0 {
		a.age(days)
	}
}

func (a *healthAccount) age(days int) {
	a.t.Helper()
	back := func(day string) string { return parseDay(day).AddDate(0, 0, -days).Format(time.DateOnly) }
	a.kept = a.stored()
	for i, v := range a.kept {
		f := strings.SplitN(v, " ", 3)
		a.kept[i] = f[0] + " " + back(f[1]) + " " + f[2]
	}
	for _, table := range healthTables {
		a.exec(`DELETE FROM `+table+` WHERE user_id = $1`, a.user)
	}
	a.exec(`UPDATE garmin_health SET read_back_to = read_back_to - $2::int, first_day = first_day - $2::int, worn_since = worn_since - $2::int, year_read = year_read - $2::int,
		read_days = ARRAY(SELECT d - $2::int FROM unnest(read_days) d), skipped_days = ARRAY(SELECT d - $2::int FROM unnest(skipped_days) d) WHERE user_id = $1`, a.user, days)
	before, ms := a.health, int64(days)*24*time.Hour.Milliseconds()
	a.health = garmintest.Health{FitnessAge: map[string]float64{}}
	for _, d := range before.Days {
		d.CalendarDate = back(d.CalendarDate)
		a.health.Days = append(a.health.Days, d)
	}
	for _, d := range before.Nights {
		d.CalendarDate, d.SleepStartTimestampGMT, d.SleepEndTimestampGMT = back(d.CalendarDate), new(*d.SleepStartTimestampGMT-ms), new(*d.SleepEndTimestampGMT-ms)
		a.health.Nights = append(a.health.Nights, d)
	}
	for _, d := range before.HRV {
		d.CalendarDate = back(d.CalendarDate)
		a.health.HRV = append(a.health.HRV, d)
	}
	for _, d := range before.Weights {
		w := d.AllWeightMetrics[0]
		w.CalendarDate, w.TimestampGMT = back(w.CalendarDate), new(*w.TimestampGMT-float64(ms))
		d.SummaryDate, d.AllWeightMetrics = back(d.SummaryDate), []garminapi.DateWeight{w}
		a.health.Weights = append(a.health.Weights, d)
	}
	for day, age := range before.FitnessAge {
		a.health.FitnessAge[back(day)] = age
	}
	for kind, days := range a.curves {
		a.curves[kind] = map[string][]int{}
		for day, values := range days {
			a.curves[kind][back(day)] = values
		}
	}
	a.send()
}

// wantDue checks when the next fetch of any kind is due, -1 for never.
func (a *healthAccount) wantDue(step string, want time.Duration) {
	a.t.Helper()
	next := a.connection().NextFetch()
	if want < 0 != (next == nil) || next != nil && (time.Until(*next)-want).Abs() > 30*time.Second {
		a.t.Errorf("%s: due %v, want in %v", step, next, want)
	}
}

// count counts the requests by kind and forgets them.
func (a *healthAccount) count() map[string]int {
	n := map[string]int{}
	for _, asked := range a.garmin.Asked() {
		n[asked.Kind]++
	}
	return n
}

// refuseKind has Garmin answer requests for a kind with a status.
func (a *healthAccount) refuseKind(kind string, status int, wait string) {
	a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		if garmintest.AskedFor(r).Kind != kind {
			return false
		}
		if status == http.StatusOK {
			_, _ = w.Write([]byte("no JSON"))
			return true
		}
		w.Header().Set("Retry-After", wait)
		w.WriteHeader(status)
		return true
	})
}

// fill has a watch worn now and then for about five years, with more than a year
// without, no pulse in the first years, and days that only look like values.
func (a *healthAccount) fill() {
	a.wear(true, 0, 1, 20, 31, 90, 364, 366, 400)
	a.wear(false, 800, 1200, 1201, 1900)
	a.weigh(1, 71000)
	a.weigh(3000, 70000)
	goal, rest := 9000.0, 1800.0
	a.health.Days = append(a.health.Days,
		garminapi.DailySummary{CalendarDate: a.day(50), Movement: nil, Calories: &garminapi.CaloriesV2{BurnedResting: &rest}},
		garminapi.DailySummary{CalendarDate: a.day(2500), IncludesWellnessData: new(false), IncludesActivityData: new(true), Hydration: &garminapi.HydrationV2{GoalInMl: &goal}})
	a.garmin.SetHealth("key", a.health)
}

// Health values do not wait for the selection of the activities, and are read
// back to the first day.
func TestFetchHealth(t *testing.T) {
	a := newHealthAccount(t, 3)
	a.exec(`UPDATE garmin_connections SET selection_confirmed = false WHERE user_id = $1`, a.user)
	a.fill()
	a.fetch("whole history", tasks.ErrNothingToDo)
	a.wantValues("whole history", a.expected())
	a.wantDone("whole history")
	a.wantDue("whole history", time.Hour)
	c := a.connection()
	for kind, first := range map[database.GarminHealthKind]int{database.GarminDaily: 1900, database.GarminSleep: 1900, database.GarminHRV: 1900, database.GarminWeight: 3000, database.GarminFitnessAge: 1900} {
		if h := c.HealthOf(kind); h.FirstDay == nil || h.FirstDay.Format(time.DateOnly) != a.day(first) {
			t.Errorf("%s: first day %v, want %s", kind, h.FirstDay, a.day(first))
		}
	}
	if c.FetchedAt != nil || c.NewActivities != 0 || c.Counts != nil || a.published != 1 {
		t.Errorf("%+v, readiness %d times", c, a.published)
	}
	// Every day was asked for once, and the fitness age for days with a watch only.
	days := map[garmintest.Asked]bool{}
	for _, asked := range a.garmin.Asked() {
		first, _ := time.Parse(time.DateOnly, asked.First)
		for day := first; day.Format(time.DateOnly) <= asked.Last; day = day.AddDate(0, 0, 1) {
			one := garmintest.Asked{Kind: asked.Kind, First: day.Format(time.DateOnly)}
			if days[one] && asked.Kind != garmintest.Days { // the list is also read to know the days
				t.Errorf("asked twice for %v", one)
			}
			days[one] = true
			if _, worn := a.health.FitnessAge[one.First]; asked.Kind == garmintest.FitnessAge && !worn {
				t.Errorf("asked for the fitness age of %s", one.First)
			}
		}
	}

	// Nothing changed, so nothing follows.
	a.later(time.Hour)
	a.change(func(c *database.GarminConnection) { c.IntervalMinutes = 15 })
	a.fetch("once more", tasks.ErrNothingToDo)
	if a.wantDue("once more", time.Hour); a.published != 1 {
		t.Errorf("readiness %d times", a.published)
	}
	if n := a.count(); n[garmintest.Days] != 1 || n[garmintest.FitnessAge] != 1 || n[garmintest.Nights] != 12 {
		t.Errorf("asked %v for a year", n)
	}
	a.later(time.Hour)
	a.fetch("same day", tasks.ErrNothingToDo)
	if n := a.count(); n[garmintest.Days] != 1 || n[garmintest.FitnessAge] != 1 || n[garmintest.Nights] != 1 {
		t.Errorf("asked %v for the last days", n)
	}
	a.later(50 * time.Minute)
	a.fetch("not due", tasks.ErrNothingToDo)
	if n := a.count(); len(n) > 0 {
		t.Errorf("asked %v", n)
	}
	a.change(func(c *database.GarminConnection) { c.IntervalMinutes = 0 })
	a.fetch("only on request", tasks.ErrNothingToDo)
	a.wantDue("only on request", -1)
}

// Wherever a fetch ends, the next one goes on there.
func TestFetchHealth_Interrupted(t *testing.T) {
	for _, tc := range []struct {
		name string
		// stop ends a fetch at a request, which is not answered if it returns true.
		stop func(a *healthAccount, cancel context.CancelCauseFunc, w http.ResponseWriter) bool
	}{
		{"server ends", func(_ *healthAccount, cancel context.CancelCauseFunc, _ http.ResponseWriter) bool {
			cancel(tasks.ErrCauseShutdown)
			return true
		}},
		{"process dies", func(_ *healthAccount, cancel context.CancelCauseFunc, _ http.ResponseWriter) bool {
			cancel(tasks.ErrCauseOwnershipLost) // the end of this fetch is not stored
			return true
		}},
		{"throttled", func(_ *healthAccount, _ context.CancelCauseFunc, w http.ResponseWriter) bool {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}},
		{"another import", func(a *healthAccount, _ context.CancelCauseFunc, _ http.ResponseWriter) bool {
			_, _ = a.owner.Exec(context.Background(), `INSERT INTO garmin_import_jobs (user_id, status, source_path, started_at) VALUES ($1, 'running', 'archive', now())`, a.user)
			return false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newHealthAccount(t, 2)
			a.fill()
			outer, runs := a.ctx, 0
			for ; runs < 100; runs++ {
				ctx, cancel := context.WithCancelCause(outer)
				requests := 0
				a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
					if garmintest.AskedFor(r).Kind != "" {
						requests++
					}
					return requests == 8+runs%4 && tc.stop(a, cancel, w) // never the same place
				})
				a.ctx = ctx
				if err := a.fetcher.Fetch(ctx, a.user, a); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, tasks.ErrNothingToDo) {
					t.Fatal(err)
				}
				cancel(nil)
				a.ctx = outer
				if !slices.ContainsFunc(a.connection().Health, func(h database.GarminHealth) bool { return !h.Complete }) {
					break
				}
				a.exec(`DELETE FROM garmin_import_jobs WHERE user_id = $1`, a.user)
				a.later(11 * time.Minute)
			}
			if runs < 8 || runs == 100 {
				t.Errorf("%d fetches", runs)
			}
			a.wantValues(tc.name, a.expected())
			a.wantDone(tc.name)
			if c := a.connection(); c.Counts == nil || *c.Counts != (counts{Present: 2}) || c.FetchedAt == nil || c.Problem != "" {
				t.Errorf("%+v, %+v", c, c.Counts)
			}
		})
	}
}

// withoutCurves leaves the fitness age as the only kind with a request for each day.
func (a *healthAccount) withoutCurves() {
	a.t.Helper()
	a.change(func(c *database.GarminConnection) {
		for _, kind := range database.GarminCurves {
			c.SwitchHealth(kind, false)
		}
	})
	a.curves = nil
	a.send()
}

// A long history neither holds up new activities nor asks too often.
func TestFetchHealth_LongHistory(t *testing.T) {
	a := newHealthAccount(t, 2)
	worn := make([]int, 330)
	for i := range worn {
		worn[i] = i + 40
	}
	a.wear(true, worn...)
	a.health.Nights, a.health.HRV = nil, nil
	a.garmin.SetHealth("key", a.health)
	a.change(func(c *database.GarminConnection) { c.IntervalMinutes = 0 })
	a.withoutCurves()
	a.fetch("first part", nil, 2, 1)
	a.wantState("first part", counts{Present: 2}, "", -1)
	if n := a.count()[garmintest.FitnessAge]; n < 290 || n > database.GarminDayRequests {
		t.Errorf("asked %d times", n)
	}
	c := a.connection()
	if h := c.HealthOf(database.GarminFitnessAge); h.Complete || c.FetchedAt == nil {
		t.Errorf("%+v", h)
	}
	a.wantDue("first part", time.Hour)
	for range 2 { // neither a restart nor the account gets around it
		a.change(func(c *database.GarminConnection) {
			c.SwitchHealth(database.GarminFitnessAge, false)
			c.SwitchHealth(database.GarminFitnessAge, true)
		})
		a.list(3)
		a.fetch("meanwhile", nil, 3)
		a.list(2)
		a.remove(3)
		if n := a.count()[garmintest.FitnessAge]; n > 0 {
			t.Errorf("asked %d times within the hour", n)
		}
		a.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, a.user)
	}
	for range 2 {
		a.later(time.Hour)
		a.fetch("next part", tasks.ErrNothingToDo)
	}
	a.wantValues("all parts", a.expected())
	a.wantDone("all parts")
	a.wantDue("all parts", -1)
}

// One kind that does not work holds up nothing else.
func TestFetchHealth_KindFails(t *testing.T) {
	waiting := append([]database.GarminHealthKind{database.GarminSleep, database.GarminHRV, database.GarminFitnessAge}, database.GarminCurves...)
	for _, tc := range []struct {
		kind    string
		of      database.GarminHealthKind
		status  int
		problem string
		// also have to wait for the list of days
		waits []database.GarminHealthKind
	}{
		{kind: garmintest.Nights, of: database.GarminSleep, status: http.StatusForbidden, problem: database.GarminProblemRefused},
		{kind: garmintest.Weights, of: database.GarminWeight, status: http.StatusBadRequest, problem: database.GarminProblemRefused},
		{kind: garmintest.HRV, of: database.GarminHRV, status: http.StatusUnauthorized, problem: database.GarminProblemRefused},
		{kind: garmintest.HRV, of: database.GarminHRV, status: http.StatusOK, problem: database.GarminProblemUnreadable},
		{kind: garmintest.FitnessAge, of: database.GarminFitnessAge, status: http.StatusInternalServerError, problem: database.GarminProblemUnavailable},
		{kind: garmintest.Days, of: database.GarminDaily, status: http.StatusInternalServerError, problem: database.GarminProblemUnavailable,
			waits: waiting},
		{kind: garmintest.Pulse, of: database.GarminPulse, status: http.StatusInternalServerError, problem: database.GarminProblemUnavailable},
		{kind: garmintest.BodyBattery, of: database.GarminBodyBattery, status: http.StatusForbidden, problem: database.GarminProblemRefused},
		{kind: garmintest.Oxygen, of: database.GarminOxygen, status: http.StatusOK, problem: database.GarminProblemUnreadable},
		// The first request of a fetch.
		{kind: garmintest.Days, of: database.GarminDaily, status: http.StatusUnauthorized, problem: database.GarminProblemRefused,
			waits: waiting},
	} {
		t.Run(fmt.Sprintf("%s %d", tc.of, tc.status), func(t *testing.T) {
			a := newHealthAccount(t, 2)
			a.fill()
			a.curve(database.GarminOxygen, 1, 90)
			a.change(func(c *database.GarminConnection) { c.IntervalMinutes = 0 })
			a.refuseKind(tc.kind, tc.status, "")
			a.fetch("first", nil, 2, 1)
			a.count()
			for range 3 {
				a.wantDue("failed", time.Hour)
				a.later(time.Hour)
				a.fetch("again", tasks.ErrNothingToDo)
				if n := a.count(); n[tc.kind] == 0 || n[tc.kind] > 2+otherDays || tc.of == database.GarminDaily && n[garmintest.FitnessAge] > 0 {
					t.Errorf("asked %v", n)
				}
			}
			c := a.connection()
			if c.FetchedAt == nil || c.Problem != "" || c.NeedsKey() {
				t.Errorf("the whole fetch failed: %+v", c)
			}
			for _, h := range c.Health {
				affected := h.Kind == tc.of || slices.Contains(tc.waits, h.Kind)
				problem, retry := c.HealthProblem(h.Kind)
				if h.Complete == affected || (problem == tc.problem) != affected || (retry != nil) != affected {
					t.Errorf("%s: complete %t, problem %q, again at %v", h.Kind, h.Complete, problem, retry)
				}
			}
			recent := slices.DeleteFunc(a.expected(), func(v string) bool {
				kind, rest, _ := strings.Cut(v, " ")
				return kind == string(tc.of) || len(tc.waits) > 0 && database.GarminHealthKind(kind).ByDay() || slices.Contains(tc.waits, database.GarminHealthKind(kind)) && rest[:len(time.DateOnly)] < a.day(recentDays)
			})
			a.wantValues("failed", recent)

			a.garmin.Refuse(nil)
			a.later(time.Hour)
			a.fetch("works again", tasks.ErrNothingToDo)
			a.wantValues("works again", a.expected())
			a.wantDone("works again")
			a.wantDue("works again", -1)
		})
	}
}

// A kind at which Garmin always asks for fewer requests comes last from then on.
func TestFetchHealth_KindThrottled(t *testing.T) {
	a := newHealthAccount(t, 2)
	a.fill()
	a.refuseKind(garmintest.Days, http.StatusTooManyRequests, "600")
	a.fetch("first", tasks.ErrNothingToDo)
	if c := a.connection(); c.Problem != database.GarminProblemThrottled || c.ThrottledUntil == nil {
		t.Errorf("%+v", c)
	}
	a.later(10 * time.Minute)
	a.fetch("second", nil, 2, 1)
	c := a.connection()
	if problem, _ := c.HealthProblem(database.GarminDaily); c.FetchedAt == nil || problem != database.GarminProblemThrottled || !c.HealthOf(database.GarminWeight).Complete {
		t.Errorf("%+v", c)
	}
	a.wantDue("no sooner than any other problem", time.Hour)
	a.garmin.Refuse(nil)
	a.later(time.Hour)
	a.fetch("works again", tasks.ErrNothingToDo)
	a.later(time.Hour) // what waited for the list
	a.fetch("goes on", tasks.ErrNothingToDo)
	a.wantValues("works again", a.expected())
	a.wantDone("works again")
}

// What is wrong with one day or one record is counted and passed over.
func TestFetchHealth_BadDays(t *testing.T) {
	a := newHealthAccount(t, 1)
	a.fill()
	a.wear(true, 2, 3, 4, 5, 6, 200, 201, 202, 203, 204)
	// Garmin never has the fitness age of these days.
	bad := []int{2, 3, 4, 5, 6, 200, 201, 202, 203, 204}
	a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		asked := garmintest.AskedFor(r)
		refuse := asked.Kind == garmintest.FitnessAge && slices.ContainsFunc(bad, func(ago int) bool { return asked.First == a.day(ago) })
		if refuse {
			w.WriteHeader(http.StatusInternalServerError)
		}
		return refuse
	})
	for _, ago := range bad {
		delete(a.health.FitnessAge, a.day(ago))
	}
	a.health.Nights = append(a.health.Nights, garminapi.DailySleep{CalendarDate: a.day(8), SleepStartTimestampGMT: new(a.today.UnixMilli())},
		garminapi.DailySleep{CalendarDate: a.day(500), SleepStartTimestampGMT: new(a.today.UnixMilli())})
	a.health.Weights = append(a.health.Weights, garminapi.DailyWeightSummary{SummaryDate: a.day(9), AllWeightMetrics: []garminapi.DateWeight{{Weight: new(71500.0)}}})
	// The database does not take the last one.
	sent := a.health
	sent.Weights = append(slices.Clone(sent.Weights), garminapi.DailyWeightSummary{SummaryDate: a.day(10), AllWeightMetrics: []garminapi.DateWeight{{Weight: new(71500.0), TimestampGMT: new(1e16)}}})
	a.garmin.SetHealth("key", sent)
	check := func(step string) {
		t.Helper()
		a.wantValues(step, a.expected())
		for kind, want := range map[database.GarminHealthKind]int{database.GarminDaily: 0, database.GarminSleep: 2, database.GarminHRV: 0, database.GarminWeight: 2, database.GarminFitnessAge: len(bad)} {
			if h := a.connection().HealthOf(kind); !h.Complete || h.Problem != "" || len(h.SkippedDays) != want {
				t.Errorf("%s: %s left out %v, want %d: %+v", step, kind, h.SkippedDays, want, h)
			}
		}
	}
	a.fetch("first", nil, 1)
	check("first")
	a.later(2 * time.Hour)
	a.fetch("counted once", tasks.ErrNothingToDo)
	check("counted once")
}

// A day counts as the cause of a failure if another one works, also if the next
// one that is asked for fails as well.
func TestFetchHealth_BadDaysApart(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.wear(true, 0, 35, 65, 95, 125, 300, 330, 360, 390)
	bad := []int{0, 35, 65, 330, 360, 390} // the last one has none before it
	a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		asked := garmintest.AskedFor(r)
		refuse := asked.Kind == garmintest.FitnessAge && slices.ContainsFunc(bad, func(ago int) bool { return asked.First == a.day(ago) })
		if refuse {
			w.WriteHeader(http.StatusInternalServerError)
		}
		return refuse
	})
	for _, ago := range bad {
		delete(a.health.FitnessAge, a.day(ago))
	}
	a.fetch("history", tasks.ErrNothingToDo)
	a.wantValues("history", a.expected())
	if h := a.connection().HealthOf(database.GarminFitnessAge); !h.Complete || h.Problem != "" || len(h.SkippedDays) != len(bad) {
		t.Errorf("%+v", h)
	}
	// Garmin answers for today later. The older days stay left out.
	a.health.FitnessAge[a.day(0)] = a.health.FitnessAge[a.day(95)]
	a.garmin.SetHealth("key", a.health)
	bad = bad[1:]
	a.later(2 * time.Hour)
	a.fetch("today works", tasks.ErrNothingToDo)
	a.wantValues("today works", a.expected())
	if h := a.connection().HealthOf(database.GarminFitnessAge); h.Problem != "" || len(h.SkippedDays) != len(bad) {
		t.Errorf("today works: %+v", h)
	}
}

// fitnessAges returns the days whose fitness age was asked for, and forgets all
// requests.
func (a *healthAccount) fitnessAges() (days []string) {
	for _, asked := range a.garmin.Asked() {
		if asked.Kind == garmintest.FitnessAge {
			days = append(days, asked.First)
		}
	}
	return days
}

// Many days that arrive at once are read with the limits of the history, the newest
// first. Wherever that ends, the next fetch goes on, and nothing is left out.
func TestFetchHealth_ManyDays(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.withoutCurves()
	a.wear(true, 334)
	a.fetch("before", tasks.ErrNothingToDo)
	a.later(24 * time.Hour)
	all := make([]int, 335)
	for i := range all {
		all[i] = i
	}
	a.wear(true, all...)
	a.fitnessAges()
	a.fetch("first part", tasks.ErrNothingToDo)
	asked := a.fitnessAges()
	if len(asked) < 290 || len(asked) > database.GarminDayRequests || asked[0] != a.day(0) {
		t.Errorf("asked %d times, first for %s", len(asked), asked[0])
	}
	a.wantDue("first part", time.Hour)
	a.change(func(*database.GarminConnection) {})
	a.fetch("no sooner on request", tasks.ErrNothingToDo)
	if n := len(a.fitnessAges()); n > 0 {
		t.Errorf("asked %d times within the hour", n)
	}
	// Garmin asks for fewer requests again and again, and does not say for how long.
	throttleAt := func(request int) {
		requests := 0
		a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
			if garmintest.AskedFor(r).Kind != garmintest.FitnessAge {
				return false
			}
			if requests++; requests == request {
				w.WriteHeader(http.StatusTooManyRequests)
			}
			return requests == request
		})
	}
	wantWait := func(step string, want time.Duration) {
		t.Helper()
		if until := a.connection().ThrottledUntil; until == nil || (time.Until(*until)-want).Abs() > 30*time.Second {
			t.Errorf("%s: throttled until %v, want %v", step, until, want)
		}
	}
	runs := 0
	for ; runs < 20 && a.connection().HealthOf(database.GarminFitnessAge).ReadAt == nil; runs++ {
		throttleAt(8)
		a.later(time.Hour)
		a.fetch("throttled", tasks.ErrNothingToDo)
		if a.connection().HealthOf(database.GarminFitnessAge).ReadAt == nil {
			wantWait("went on", 15*time.Minute)
		}
		asked = append(asked, a.fitnessAges()...)
	}
	if runs < 4 || runs == 20 {
		t.Errorf("%d fetches", runs)
	}
	a.wantValues("all", a.expected())
	a.wantDone("all")
	times := map[string]int{}
	for _, day := range asked {
		times[day]++
	}
	again := 0
	for day, n := range times {
		if n > 1 && day != a.day(0) {
			again++
		}
	}
	if again > runs { // only the request that was refused
		t.Errorf("%d days were read again", again)
	}
	// Requests that bring nothing new do not end the longer and longer waits.
	throttleAt(1)
	for _, wait := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour} {
		a.later(6 * time.Hour)
		a.fetch("refused", tasks.ErrNothingToDo)
		throttleAt(1)
		wantWait("refused", wait)
	}
}

// A watch that sends its values late leaves no gap, whenever it was worn last
// before. Only the first fetch of a day and one on request look for older days.
func TestFetchHealth_LateValues(t *testing.T) {
	for _, last := range []int{41, 100, 400} {
		for name, days := range map[string]int{"next day": 1, "on request": 0} {
			t.Run(fmt.Sprintf("worn %d days ago, %s", last, name), func(t *testing.T) {
				a := newHealthAccount(t, 0)
				a.wear(true, last)
				a.weigh(last, 71000)
				a.fetch("before", tasks.ErrNothingToDo)
				a.wantValues("before", a.expected())
				a.wear(true, 40, 35, 31, 30, 12, 0)
				a.weigh(35, 72000)
				a.weigh(12, 73000)
				a.later(2 * time.Hour)
				a.fetch("same day", tasks.ErrNothingToDo)
				a.wantValues("same day", slices.DeleteFunc(a.expected(), func(v string) bool {
					day := strings.Fields(v)[1]
					return day < a.day(recentDays) && day != a.day(last)
				}))
				a.later(time.Duration(days) * 24 * time.Hour)
				if days == 0 {
					a.change(func(*database.GarminConnection) {})
				}
				a.fitnessAges()
				a.fetch(name, tasks.ErrNothingToDo)
				a.wantValues(name, a.expected())
				a.wantDone(name)
				if asked := a.fitnessAges(); !slices.Contains(asked, a.day(35+days)) || slices.Contains(asked, a.day(12+days)) {
					t.Errorf("asked for %v", asked)
				}
			})
		}
	}
}

// A second watch delivers days before one that was read already.
func TestFetchHealth_SecondWatch(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.wear(true, 0)
	a.fetch("first watch", tasks.ErrNothingToDo)
	a.wear(true, 1, 2, 3, 4)
	a.fitnessAges()
	for _, want := range []int{5, 1, 1} { // the last day can still get values
		a.later(2 * time.Hour)
		a.fetch("second watch", tasks.ErrNothingToDo)
		if asked := a.fitnessAges(); len(asked) != want || asked[0] != a.day(0) {
			t.Errorf("asked for %v, want %d", asked, want)
		}
		a.wantValues("second watch", a.expected())
	}
}

// However long nothing was fetched, no day is left out, also not of those that the
// watch had not sent before.
func TestFetchHealth_LongPause(t *testing.T) {
	for days, step := range map[int]int{60: 1, 730: 6} {
		t.Run(fmt.Sprint(days), func(t *testing.T) {
			a := newHealthAccount(t, 0)
			a.wear(true, 20)
			a.fetch("before", tasks.ErrNothingToDo)
			a.change(func(c *database.GarminConnection) { c.Paused = true })
			a.later(time.Duration(days) * 24 * time.Hour)
			a.fetch("paused", tasks.ErrNothingToDo)
			var worn []int
			for ago := 0; ago < days+20; ago += step {
				worn = append(worn, ago)
			}
			a.wear(true, worn...)
			a.change(func(c *database.GarminConnection) { c.Paused = false })
			a.fetch("continued", tasks.ErrNothingToDo)
			a.wantValues("continued", a.expected())
			a.wantDone("continued")
		})
	}
}

// The account has the last word in the middle of the history.
func TestFetchHealth_AccountActs(t *testing.T) {
	during := func(t *testing.T, act func(a *healthAccount)) *healthAccount {
		a := newHealthAccount(t, 1)
		a.fill()
		n := 0
		a.garmin.Refuse(func(_ http.ResponseWriter, r *http.Request) bool {
			if garmintest.AskedFor(r).Kind == garmintest.Nights {
				if n++; n == 10 {
					act(a)
				}
			}
			return false
		})
		return a
	}
	t.Run("switches a kind off and on", func(t *testing.T) {
		a := during(t, func(a *healthAccount) {
			for _, on := range []bool{false, true} {
				a.change(func(c *database.GarminConnection) { c.SwitchHealth(database.GarminSleep, on) })
			}
			if h := a.connection().HealthOf(database.GarminSleep); h.ReadBackTo != nil {
				t.Errorf("not from the start: %+v", h)
			}
			a.count()
		})
		a.fetch("read anew", nil, 1)
		asked := slices.DeleteFunc(a.garmin.Asked(), func(r garmintest.Asked) bool { return r.Kind != garmintest.Nights })
		if len(asked) == 0 || asked[0].Last != a.day(0) {
			t.Errorf("asked %v", asked)
		}
		a.wantValues("read anew", a.expected())
		a.wantDone("read anew")
	})
	t.Run("switches a kind off", func(t *testing.T) {
		a := during(t, func(a *healthAccount) {
			a.change(func(c *database.GarminConnection) { c.SwitchHealth(database.GarminSleep, false) })
			a.count()
		})
		a.fetch("off", nil, 1)
		if n := a.count(); n[garmintest.Nights] != 0 {
			t.Errorf("asked %v", n)
		}
		before := slices.DeleteFunc(a.stored(), func(v string) bool { return !strings.HasPrefix(v, "sleep") })
		if len(before) == 0 || len(before) == len(a.health.Nights) {
			t.Errorf("stored nights: %q", before)
		}
	})
	t.Run("keeps only the sleep", func(t *testing.T) {
		a := newHealthAccount(t, 1)
		a.fill()
		a.change(func(c *database.GarminConnection) { switchAll(c, false); c.SwitchHealth(database.GarminSleep, true) })
		a.fetch("only sleep", nil, 1)
		a.wantValues("only sleep", slices.DeleteFunc(a.expected(), func(v string) bool { return !strings.HasPrefix(v, "sleep") }))
		a.change(func(c *database.GarminConnection) { switchAll(c, true) })
		a.fetch("all", tasks.ErrNothingToDo)
		a.wantValues("all", a.expected())
		a.wantDone("all")
	})
	t.Run("pauses", func(t *testing.T) {
		a := during(t, func(a *healthAccount) {
			a.change(func(c *database.GarminConnection) { c.Paused = true })
			a.count()
		})
		a.fetch("paused", tasks.ErrNothingToDo)
		if n := a.count(); len(n) > 0 {
			t.Errorf("asked %v", n)
		}
		a.later(60 * 24 * time.Hour)
		a.wear(true, 59, 45, 31, 3)
		a.change(func(c *database.GarminConnection) { c.Paused = false })
		a.fetch("continued", nil, 1)
		a.wantValues("continued", a.expected())
		a.wantDone("continued")
	})
	t.Run("switches a kind off between its single days", func(t *testing.T) {
		a := newHealthAccount(t, 1)
		a.fill()
		n := 0
		a.garmin.Refuse(func(_ http.ResponseWriter, r *http.Request) bool {
			if garmintest.AskedFor(r).Kind == garmintest.FitnessAge {
				if n++; n == 2 {
					a.change(func(c *database.GarminConnection) { c.SwitchHealth(database.GarminFitnessAge, false) })
				}
			}
			return false
		})
		a.fetch("off", nil, 1)
		if n != 2 {
			t.Errorf("asked %d times", n)
		}
	})
	t.Run("connects again", func(t *testing.T) {
		a := during(t, func(a *healthAccount) {
			c := a.connection()
			if err := errors.Join(a.fetcher.DB.DeleteGarminConnection(a.ctx, a.user), a.fetcher.DB.CreateGarminConnection(a.ctx, a.user, *c, true)); err != nil {
				t.Error(err)
			}
			a.count()
		})
		a.fetch("read anew", tasks.ErrNothingToDo)
		if n := a.count(); n[garmintest.Nights] < 50 {
			t.Errorf("asked %v", n)
		}
		a.wantValues("read anew", a.expected())
		a.wantDone("read anew")
	})
	t.Run("is deactivated", func(t *testing.T) {
		a := during(t, func(a *healthAccount) {
			a.exec(`UPDATE users SET is_active = false WHERE id = $1`, a.user)
			a.count()
		})
		a.fetch("deactivated", tasks.ErrNothingToDo)
		if n := a.count(); len(n) > 0 {
			t.Errorf("asked %v", n)
		}
	})
}

// The training load is computed again once the resting pulse of all days is
// there, and not before.
func TestFetchHealth_Load(t *testing.T) {
	requested := func(a *healthAccount) (n int) {
		if err := a.owner.QueryRow(a.t.Context(), `SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`, a.user, database.JobTypeLoadRecompute).Scan(&n); err != nil {
			a.t.Fatal(err)
		}
		return n
	}
	pending := func(a *healthAccount) bool {
		pending, err := a.fetcher.DB.LoadInputsPending(a.ctx, a.user)
		if err != nil {
			a.t.Fatal(err)
		}
		return pending
	}
	a := newHealthAccount(t, 0)
	a.fill()
	outer, requests := a.ctx, 0
	ctx, cancel := context.WithCancelCause(outer)
	a.garmin.Refuse(func(_ http.ResponseWriter, r *http.Request) bool {
		if garmintest.AskedFor(r).Kind == garmintest.Days {
			if requests++; requests == 3 { // the third part of the days
				if requested(a) != 1 || !pending(a) {
					t.Errorf("in the history: %d requests, pending %t", requested(a), pending(a))
				}
				cancel(tasks.ErrCauseOwnershipLost)
			}
		}
		return false
	})
	a.ctx = ctx
	a.fetch("dies", context.Canceled)
	a.ctx = outer
	if requested(a) != 1 || !pending(a) {
		t.Errorf("after the crash: %d requests, pending %t", requested(a), pending(a))
	}
	a.garmin.Refuse(nil)
	a.later(5 * time.Minute)
	a.fetch("goes on", tasks.ErrNothingToDo)
	if requested(a) != 1 || pending(a) {
		t.Errorf("complete: %d requests, pending %t", requested(a), pending(a))
	}

	// From now on only the activities of a day that changes.
	a.exec(`DELETE FROM background_jobs WHERE user_id = $1`, a.user)
	var yesterday, before string
	for ago, id := range map[int]*string{1: &yesterday, 2: &before} {
		start := a.today.AddDate(0, 0, -ago).Add(12 * time.Hour)
		if err := a.owner.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, file_hash, started_at, ended_at) VALUES ($1, 'cycling', $2, $3, $4) RETURNING id`,
			a.user, a.day(ago), start, start.Add(time.Hour)).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	a.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, a.user)
	a.health.Days[slices.IndexFunc(a.health.Days, func(d garminapi.DailySummary) bool { return d.CalendarDate == a.day(1) })].HeartRate.RestingValue = new(40.0)
	a.garmin.SetHealth("key", a.health)
	a.later(2 * time.Hour)
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second))) // the state of the values has seconds
	a.fetch("yesterday changed", tasks.ErrNothingToDo)
	rows, err := a.owner.Query(t.Context(), `SELECT activity_id::text FROM activity_derived_recompute_queue WHERE user_id = $1`, a.user)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(queued, []string{yesterday}) || requested(a) != 0 || a.published != 3 {
		t.Errorf("queued %q, want %s and not %s; %d requests, readiness %d times, %v", queued, yesterday, before, requested(a), a.published, err)
	}

	// What does not come holds up the computation for a while only.
	a.change(func(c *database.GarminConnection) {
		c.SwitchHealth(database.GarminDaily, false)
		c.SwitchHealth(database.GarminDaily, true)
	})
	if !pending(a) {
		t.Error("read anew: not pending")
	}
	a.answer(http.StatusServiceUnavailable, "")
	for range 2 {
		a.fetch("disrupted", tasks.ErrNothingToDo)
		a.later(time.Hour)
	}
	if pending(a) {
		t.Error("pending although Garmin does not answer")
	}
}

// Requests with health values prove that the key works.
func TestFetchHealth_Key(t *testing.T) {
	a := newHealthAccount(t, 1)
	a.exec(`UPDATE garmin_connections SET selection_confirmed = false WHERE user_id = $1`, a.user)
	a.wear(true, 0, 1)
	for range 2 {
		// The key still opens a session, but neither values nor activities.
		a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
			refuse := r.Method == http.MethodGet
			if refuse {
				w.WriteHeader(http.StatusUnauthorized)
			}
			return refuse
		})
		a.fetch("rejected", tasks.ErrNothingToDo)
		if c := a.connection(); c.Problem != database.GarminProblemKeyRejected || c.NeedsKey() {
			t.Errorf("%+v", c)
		}
		a.garmin.Refuse(nil)
		a.later(2 * time.Hour)
		a.fetch("accepted", tasks.ErrNothingToDo)
		a.later(2 * time.Hour)
	}
	a.wantValues("accepted", a.expected())
	a.answer(http.StatusUnauthorized, "")
	for range 2 {
		a.fetch("rejected", tasks.ErrNothingToDo)
		a.later(time.Hour)
	}
	if c := a.connection(); !c.NeedsKey() || c.NextFetch() != nil {
		t.Errorf("%+v", c)
	}
}

// Nothing of the values or of an answer of Garmin gets into a log, and two
// accounts do not meet.
func TestFetchHealth_Private(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })
	a, b := newHealthAccount(t, 0), newHealthAccount(t, 0)
	a.wear(true, 0, 40)
	b.change(func(c *database.GarminConnection) { switchAll(c, false) })
	a.health.HRV = append(a.health.HRV, garminapi.HRVSummary{LastNightAvg: new(7654321.0)})
	a.garmin.SetHealth("key", a.health)
	a.weigh(3, 7654321e6)
	a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		switch garmintest.AskedFor(r).Kind {
		case garmintest.Pulse:
			_, _ = w.Write([]byte(`{"heartRateValueDescriptors":[{"key":"timestamp","index":0},{"key":"heartrate","index":1}],"heartRateValues":[[7654321,"7654321"]]}`))
			return true
		case garmintest.Nights:
		default:
			return false
		}
		_, _ = w.Write([]byte(`[{"calendarDate":7654321,"sleepStartTimestampGMT":"7654321"}, 7654321`))
		return true
	})
	a.fetch("odd answers", tasks.ErrNothingToDo)
	b.fetch("off", tasks.ErrNothingToDo)
	if c := a.connection(); c.HealthOf(database.GarminSleep).Problem != database.GarminProblemUnreadable || len(c.HealthOf(database.GarminHRV).SkippedDays) != 1 || len(c.HealthOf(database.GarminWeight).SkippedDays) != 1 || c.HealthOf(database.GarminPulse).Problem != database.GarminProblemUnreadable {
		t.Errorf("%+v", c.Health)
	}
	if got := b.stored(); len(got) > 0 || len(b.garmin.Asked()) > 0 {
		t.Errorf("the other account has %q", got)
	}
	// As one account nobody sees the state of another one.
	var visible int
	if err := a.fetcher.DB.Pool.QueryRow(b.ctx, `SELECT (SELECT count(*) FROM garmin_health WHERE user_id = $1) + (SELECT count(*) FROM health_monitoring_samples WHERE user_id = $1)`, a.user).Scan(&visible); err != nil || visible > 0 {
		t.Errorf("sees %d rows, %v", visible, err)
	}
	a.exec(`ALTER TABLE health_weight_entries RENAME TO health_weight_entries_gone`)
	t.Cleanup(func() {
		_, _ = a.owner.Exec(context.Background(), `ALTER TABLE IF EXISTS health_weight_entries_gone RENAME TO health_weight_entries`)
	})
	a.health.Weights = nil
	a.weigh(0, 7654321)
	a.later(2 * time.Hour)
	a.fetch("no table", tasks.ErrNothingToDo)
	a.exec(`ALTER TABLE health_weight_entries_gone RENAME TO health_weight_entries`)
	if c := a.connection(); c.Problem != database.GarminProblemStorage || len(c.HealthOf(database.GarminWeight).SkippedDays) != 1 {
		t.Errorf("without the table: %+v", c)
	}
	if !strings.Contains(log.String(), "left out") || !strings.Contains(log.String(), "broke off") || strings.Contains(log.String(), "7654321") || strings.Contains(log.String(), "health_weight") {
		t.Errorf("log: %s", log.String())
	}
}
