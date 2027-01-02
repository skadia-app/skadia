package garminconnect

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// daysAgo lists the numbers from first to last.
func daysAgo(first, last int) (list []int) {
	for n := first; n <= last; n++ {
		list = append(list, n)
	}
	return list
}

// only switches every other kind off. The list of days is read all the same.
func (a *healthAccount) only(kinds ...database.GarminHealthKind) {
	a.t.Helper()
	a.change(func(c *database.GarminConnection) {
		for _, kind := range without(database.GarminHealthKinds, kinds) {
			c.SwitchHealth(kind, false)
		}
	})
}

// asked returns the days of the requests by kind, and forgets these.
func (a *healthAccount) asked() map[string][]string {
	days := map[string][]string{}
	for _, asked := range a.garmin.Asked() {
		days[asked.Kind] = append(days[asked.Kind], asked.First)
	}
	return days
}

// wantAsked compares the days that were asked for, in any order.
func (a *healthAccount) wantAsked(step string, got []string, ago ...int) {
	a.t.Helper()
	var want []string
	for _, n := range ago {
		want = append(want, a.day(n))
	}
	slices.Sort(want)
	if got = slices.Sorted(slices.Values(got)); !slices.Equal(got, want) {
		a.t.Errorf("%s: asked for %d days %v, want %d", step, len(got), got, len(want))
	}
}

// wantEnd checks that a curve is complete and begins on a day.
func (a *healthAccount) wantEnd(step string, kind database.GarminHealthKind, first int) {
	a.t.Helper()
	h := a.connection().HealthOf(kind)
	if !h.Complete || h.Problem != "" || len(h.SkippedDays) > 0 || h.FirstDay == nil || h.FirstDay.Format(time.DateOnly) != a.day(first) {
		a.t.Errorf("%s: %s should begin on %s: %+v", step, kind, a.day(first), h)
	}
}

// Garmin has the pulse for some months only, but the resting one of years. Neither
// the history nor the fetches of the next days ask for more of it again and again.
func TestFetchCurves_PulseEnds(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.only(database.GarminCurves...)
	a.curve(database.GarminPulse, daysAgo(0, 121)...)
	a.name(database.GarminPulse, daysAgo(122, 200)...)
	for n := 220; n < 1500; n += 20 {
		a.name(database.GarminPulse, n)
	}
	a.curve(database.GarminBodyBattery, 0, 1, 250, 1480)
	a.fetch("history", tasks.ErrNothingToDo)
	asked := a.asked()
	a.wantAsked("history", asked[garmintest.Pulse], daysAgo(0, 151)...)
	if n := len(asked[garmintest.Oxygen]); n > 0 {
		t.Errorf("asked %d times for oxygen that the account does not have", n)
	}
	check := func(step string, ago int) {
		t.Helper()
		a.wantValues(step, a.expected())
		a.wantEnd(step, database.GarminPulse, 121+ago)
		a.wantEnd(step, database.GarminBodyBattery, 1480+ago)
		if h := a.connection().HealthOf(database.GarminOxygen); !h.Complete || h.Problem != "" || h.FirstDay != nil || len(h.SkippedDays) > 0 {
			t.Errorf("%s: oxygen: %+v", step, h)
		}
		a.wantDue(step, time.Hour)
	}
	check("history", 0)
	for ago := 1; ago <= 2; ago++ {
		a.later(24 * time.Hour)
		a.curve(database.GarminPulse, 0)
		a.fetch("next day", tasks.ErrNothingToDo)
		a.wantAsked("next day", a.asked()[garmintest.Pulse], 0, 1)
		check("next day", ago)
		a.later(2 * time.Hour)
		a.fetch("same day", tasks.ErrNothingToDo)
		a.wantAsked("same day", a.asked()[garmintest.Pulse], 0)
	}
}

// Some days without a curve do not end it, 30 in a row do, however many fetches
// they are spread over. Days without a watch do not count.
func TestFetchCurves_Gaps(t *testing.T) {
	for name, stop := range map[string]func(cancel context.CancelCauseFunc, w http.ResponseWriter){
		"server ends":  func(cancel context.CancelCauseFunc, _ http.ResponseWriter) { cancel(tasks.ErrCauseShutdown) },
		"process dies": func(cancel context.CancelCauseFunc, _ http.ResponseWriter) { cancel(tasks.ErrCauseOwnershipLost) },
		"throttled": func(_ context.CancelCauseFunc, w http.ResponseWriter) {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newHealthAccount(t, 0)
			a.only(database.GarminPulse)
			a.curve(database.GarminPulse, daysAgo(0, 4)...)
			a.name(database.GarminPulse, 5, 6, 7)
			a.curve(database.GarminPulse, 8, 9, 50)
			a.name(database.GarminPulse, daysAgo(51, 90)...)
			asked, runs, outer := map[string]int{}, 0, a.ctx
			for ; runs < 40 && !a.connection().HealthOf(database.GarminPulse).Complete; runs++ {
				ctx, cancel := context.WithCancelCause(outer)
				requests := 0
				a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
					of := garmintest.AskedFor(r)
					if of.Kind != garmintest.Pulse {
						return false
					}
					if requests++; requests == 7 {
						stop(cancel, w)
						return true
					}
					asked[of.First]++
					return false
				})
				a.ctx = ctx
				_ = a.fetcher.Fetch(ctx, a.user, a)
				cancel(nil)
				a.ctx = outer
				a.later(11 * time.Minute)
			}
			if runs < 6 || runs == 40 {
				t.Errorf("%d fetches", runs)
			}
			a.garmin.Refuse(nil)
			a.wantValues(name, a.expected())
			a.wantEnd(name, database.GarminPulse, 50)
			var days []string
			for day, n := range asked {
				if days = append(days, day); n > 1 && day != a.day(0) {
					t.Errorf("asked %d times for %s", n, day)
				}
			}
			a.wantAsked(name, days, slices.Concat(daysAgo(0, 9), daysAgo(50, 80))...)
		})
	}
}

// The body battery comes for many days at once, so its history goes back as far as
// the list of days, whatever is missing in between. What is wrong with one of its
// days does not hold up the others.
func TestFetchCurves_BodyBattery(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.only(database.GarminBodyBattery)
	a.curve(database.GarminBodyBattery, 51, 52, 54, 420, 900)
	a.name(database.GarminBodyBattery, daysAgo(0, 50)...)
	bad := garmintest.BodyBatteryOf(a.day(53), garmintest.Reading{At: a.today, Value: new(50.0)})
	bad.BodyBatteryValueDescriptorDTOList = nil
	sent := a.health
	sent.BodyBattery = append(slices.Clone(sent.BodyBattery), bad)
	// More than one answer without any value. Of a day without the watch the columns
	// are not described.
	for _, n := range daysAgo(600, 670) {
		empty := garmintest.BodyBatteryOf(a.day(n), garmintest.Reading{At: parseDay(a.day(n))}, garmintest.Reading{At: parseDay(a.day(n)).Add(15 * time.Minute)})
		if n%3 > 0 {
			empty.BodyBatteryValueDescriptorDTOList = nil
		}
		sent.BodyBattery = append(sent.BodyBattery, empty)
	}
	a.garmin.SetHealth("key", sent)
	a.fetch("history", tasks.ErrNothingToDo)
	if n := len(a.asked()[garmintest.BodyBattery]); n > 31 {
		t.Errorf("asked %d times", n)
	}
	a.wantValues("history", a.expected())
	if h := a.connection().HealthOf(database.GarminBodyBattery); !h.Complete || h.FirstDay.Format(time.DateOnly) != a.day(900) || len(h.SkippedDays) != 1 || !h.SkippedDays[0].Equal(parseDay(a.day(53))) {
		t.Errorf("%+v", h)
	}
}

// Some measure the oxygen by hand once in a while, and the list of days names a
// value for every night. Such a gap does not end the history.
func TestFetchCurves_RareOxygen(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.only(database.GarminOxygen)
	a.name(database.GarminOxygen, daysAgo(0, 119)...)
	a.curve(database.GarminOxygen, 5, 40, 75, 110)
	a.fetch("history", tasks.ErrNothingToDo)
	a.wantAsked("history", a.asked()[garmintest.Oxygen], daysAgo(0, 119)...)
	a.wantValues("history", a.expected())
	a.wantEnd("history", database.GarminOxygen, 110)
}

// If no answer has the known form, nothing counts as read, and the reason is shown.
// A version that knows the form then reads everything.
func TestFetchCurves_UnknownForm(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.only(database.GarminCurves...)
	for _, kind := range database.GarminCurves {
		a.curve(kind, daysAgo(0, 100)...)
	}
	unknown := a.health
	unknown.Pulse, unknown.BodyBattery, unknown.Oxygen = slices.Clone(unknown.Pulse), slices.Clone(unknown.BodyBattery), slices.Clone(unknown.Oxygen)
	for i := range unknown.Pulse {
		unknown.Pulse[i].HeartRateValueDescriptors = nil
		unknown.BodyBattery[i].BodyBatteryValueDescriptorDTOList = nil
		unknown.Oxygen[i].SpO2SingleValuesDescriptorList = nil
	}
	a.garmin.SetHealth("key", unknown)
	for range 2 {
		a.fetch("unknown form", tasks.ErrNothingToDo)
		a.wantValues("unknown form", nil)
		for _, kind := range database.GarminCurves {
			if h := a.connection().HealthOf(kind); h.Complete || h.Problem != database.GarminProblemUnreadable || len(h.SkippedDays) > 0 || len(h.ReadDays) > 0 {
				t.Errorf("%+v", h)
			}
		}
		a.later(2 * time.Hour)
	}
	a.garmin.SetHealth("key", a.health)
	a.fetch("known form", tasks.ErrNothingToDo)
	a.wantValues("known form", a.expected())
	a.wantDone("known form")
}

// The day of the account is read again until the watch was worn on a later one,
// also if that failed before. Curves have nothing computed again.
func TestFetchCurves_SameDay(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.wear(true, 1, 2, 40)
	a.curve(database.GarminOxygen, 2)
	a.fetch("yesterday", tasks.ErrNothingToDo)
	published, jobs := a.published, 0
	a.exec(`DELETE FROM background_jobs WHERE user_id = $1`, a.user)
	set := func(ago int, values ...int) {
		for _, kind := range database.GarminCurves {
			a.curves[kind][a.day(ago)] = values
			a.name(kind, ago)
		}
	}
	later := func(step string, want ...int) {
		t.Helper()
		a.later(2 * time.Hour)
		a.fetch(step, tasks.ErrNothingToDo)
		a.wantValues(step, a.expected())
		a.wantDone(step)
		asked := a.asked()
		a.wantAsked(step+", pulse", asked[garmintest.Pulse], want...)
		a.wantAsked(step+", oxygen", asked[garmintest.Oxygen], want...)
	}
	a.garmin.Asked()
	set(1, 61, 62)
	a.only(database.GarminCurves...) // what follows changes curves only
	later("in the morning", 1)
	set(1, 61, 62, 63, 64)
	later("in the evening", 1)
	set(0, 70)
	later("next day", 0, 1)
	set(0, 70, 71)
	later("only the next day", 0)
	if err := a.owner.QueryRow(t.Context(), `SELECT count(*) FROM background_jobs WHERE user_id = $1`, a.user).Scan(&jobs); err != nil || jobs > 0 || a.published != published {
		t.Errorf("%d jobs, readiness %d times instead of %d, %v", jobs, a.published, published, err)
	}

	// Garmin does not have this day for a while.
	set(0, 70, 71, 72)
	a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		refuse := garmintest.AskedFor(r) == garmintest.Asked{Kind: garmintest.Pulse, First: a.day(0), Last: a.day(0)}
		if refuse {
			w.WriteHeader(http.StatusInternalServerError)
		}
		return refuse
	})
	a.later(2 * time.Hour)
	a.fetch("failed", tasks.ErrNothingToDo)
	if h := a.connection().HealthOf(database.GarminPulse); len(h.SkippedDays) != 1 || h.Problem != "" {
		t.Errorf("failed: %+v", h)
	}
	a.garmin.Refuse(nil)
	a.asked()
	later("works again", 0)
}

// A curve that Garmin denies for a week holds up nothing else and has no gap
// afterwards.
func TestFetchCurves_FailsForAWeek(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.wear(true, 0, 3, 35, 70)
	a.refuseKind(garmintest.Pulse, http.StatusForbidden, "")
	for range 7 {
		a.fetch("denied", tasks.ErrNothingToDo)
		if n := len(a.asked()[garmintest.Pulse]); n == 0 || n > 2+otherDays {
			t.Errorf("asked %d times", n)
		}
		c := a.connection()
		if problem, retry := c.HealthProblem(database.GarminPulse); problem != database.GarminProblemRefused || retry == nil || c.Problem != "" {
			t.Errorf("problem %q, again at %v, %+v", problem, retry, c)
		}
		for _, h := range c.Health {
			if h.Kind != database.GarminPulse && (!h.Complete || h.Problem != "") {
				t.Errorf("%+v", h)
			}
		}
		a.wantValues("denied", slices.DeleteFunc(a.expected(), func(v string) bool { return v[:5] == "heart" }))
		a.later(24 * time.Hour)
		a.wear(true, 0)
	}
	a.garmin.Refuse(nil)
	a.fetch("works again", tasks.ErrNothingToDo)
	a.wantValues("works again", a.expected())
	a.wantDone("works again")
}

// Switched on again, the curves are read anew, which adds nothing twice.
func TestFetchCurves_SwitchedOffAndOn(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.only(database.GarminCurves...)
	a.curve(database.GarminPulse, daysAgo(0, 45)...)
	a.curve(database.GarminBodyBattery, 0, 1, 100)
	turn := func(on bool) {
		a.change(func(c *database.GarminConnection) {
			for _, kind := range database.GarminCurves {
				c.SwitchHealth(kind, on)
			}
		})
	}
	requests := 0
	a.garmin.Refuse(func(_ http.ResponseWriter, r *http.Request) bool {
		if garmintest.AskedFor(r).Kind == garmintest.Pulse {
			if requests++; requests == 40 {
				turn(false)
			}
		}
		return false
	})
	a.fetch("off in the history", tasks.ErrNothingToDo)
	if n := len(a.asked()[garmintest.Pulse]); n != 40 {
		t.Errorf("asked %d times", n)
	}
	before := a.stored()
	if len(before) == 0 {
		t.Error("the values are gone")
	}
	turn(true)
	a.fetch("on", tasks.ErrNothingToDo)
	a.wantAsked("on", a.asked()[garmintest.Pulse], daysAgo(0, 45)...)
	a.wantValues("on", a.expected())
	a.wantDone("on")
}

// All kinds together send at most so many requests for single days within an hour,
// whatever ends a fetch. The pulse comes first, and no kind is left out.
func TestFetchCurves_ShareTheLimit(t *testing.T) {
	a := newHealthAccount(t, 0)
	a.only(append(slices.Clone(database.GarminCurves), database.GarminFitnessAge)...)
	a.wear(true, daysAgo(0, 119)...)
	a.health.Nights, a.health.HRV = nil, nil
	for i := range a.health.Days {
		a.health.Days[i].Movement = nil // not to be stored
	}
	a.curve(database.GarminOxygen, daysAgo(0, 119)...)
	single := func() (asked map[string][]string, n int) {
		asked = a.asked()
		return asked, len(asked[garmintest.Pulse]) + len(asked[garmintest.Oxygen]) + len(asked[garmintest.FitnessAge])
	}
	outer, requests := a.ctx, 0
	ctx, cancel := context.WithCancelCause(outer)
	a.garmin.Refuse(func(_ http.ResponseWriter, r *http.Request) bool {
		if garmintest.AskedFor(r).Kind == garmintest.Pulse {
			if requests++; requests == 100 {
				cancel(tasks.ErrCauseOwnershipLost)
			}
		}
		return false
	})
	a.ctx = ctx
	a.fetch("dies", context.Canceled)
	a.ctx = outer
	a.garmin.Refuse(nil)
	a.later(5 * time.Minute)
	a.fetch("goes on", tasks.ErrNothingToDo)
	if asked, n := single(); n != database.GarminDayRequests || len(asked[garmintest.FitnessAge]) < recentDays {
		t.Errorf("asked %d times within an hour, %d of them for the fitness age", n, len(asked[garmintest.FitnessAge]))
	}
	a.wantEnd("first hour", database.GarminPulse, 119)
	if c := a.connection(); c.HealthOf(database.GarminFitnessAge).Complete || c.Problem != "" {
		t.Errorf("first hour: %+v", c)
	}
	a.change(func(*database.GarminConnection) {})
	a.fetch("on request", tasks.ErrNothingToDo)
	if _, n := single(); n > 0 {
		t.Errorf("asked %d times more on request", n)
	}
	a.wantDue("first hour", time.Hour)
	a.later(time.Hour)
	a.fetch("next hour", tasks.ErrNothingToDo)
	if _, n := single(); n < 60 || n > 75 {
		t.Errorf("asked %d times for the rest", n)
	}
	a.wantValues("all", a.expected())
	a.wantDone("all")
}
