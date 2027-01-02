package garminconnect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The part of a fetch that reads health values. Every kind first reads the
// recent days. Its history goes on from there, back to the first day on which the
// watch was worn. Values are stored before the state moves. What is read twice
// after an interruption changes nothing.

const (
	recentDays = database.GarminRecentDays
	// otherDays are asked for to find out whether a failure is due to a day.
	otherDays = 3
	// The pulse ends before so many days in a row that have a resting one but no
	// curve.
	pulseGap = 30
	// batteryChunks are the parts of a day of which Garmin names the lowest and
	// highest body battery.
	batteryChunks = 96
)

// healthStart is how far back the list of days and the weights are read.
var healthStart = time.Date(2008, 1, 1, 0, 0, 0, 0, time.UTC)

// histories are read in this order: those that need few requests come first, those
// with one for each day last, as in GarminHealthKinds.
var histories = []database.GarminHealthKind{database.GarminDaily, database.GarminHRV, database.GarminSleep,
	database.GarminBodyBattery, database.GarminPulse, database.GarminOxygen, database.GarminFitnessAge}

// daysPerRequest are the longest periods to ask for. Weights come at once. The history
// of a kind with one request for each day goes back in steps of recentDays.
var daysPerRequest = map[database.GarminHealthKind]int{database.GarminDaily: 365, database.GarminHRV: 365, database.GarminSleep: 31, database.GarminBodyBattery: 31}

// healthDays is what a fetch knows about the days of the account.
type healthDays struct {
	zone  *time.Location
	today time.Time // at midnight UTC, like all days here
	// listed are all days of the lists read so far.
	listed map[time.Time]garmin.WatchDay
}

// healthRecord is one value or one set of values of a day.
type healthRecord struct {
	day time.Time // the zero time if unknown
	err error     // why there is nothing to store
	// store reports whether the readiness depends on what it changed.
	store func(context.Context) (readiness bool, err error)
}

// healthPart is what became of a period that was read.
type healthPart struct {
	first   *time.Time // the first day with a value
	skipped []time.Time
}

// kindError means that a kind cannot be read now. Others can.
type kindError struct {
	kind database.GarminHealthKind
	// problem is empty if only the requests for single days are used up.
	problem string
	until   time.Time // without a problem and for GarminProblemThrottled
}

func (e *kindError) Error() string {
	return "garmin health values: " + cmp.Or(e.problem, "no more single days now")
}

// endError ends the fetch.
type endError struct {
	end     database.GarminFetchEnd
	problem string
}

func (e *endError) Error() string { return "garmin fetch ended: " + e.problem }

// ending tells how an error ends the fetch.
func (p *pass) ending(err error) (end database.GarminFetchEnd, problem string) {
	if e, ok := errors.AsType[*endError](err); ok {
		return e.end, e.problem
	}
	switch {
	case errors.Is(err, database.ErrGarminOutdated):
		return database.GarminFetchDone, ""
	case errors.Is(err, database.ErrGarminThrottled):
		return database.GarminFetchThrottled, database.GarminProblemThrottled
	}
	return p.broken(err)
}

// throttledKinds are those at which Garmin last asked for fewer requests.
func (p *pass) throttledKinds() (kinds []database.GarminHealthKind) {
	for _, h := range p.c.Health {
		if h.Problem == database.GarminProblemThrottled {
			kinds = append(kinds, h.Kind)
		}
	}
	return kinds
}

func without(all, some []database.GarminHealthKind) []database.GarminHealthKind {
	return slices.DeleteFunc(slices.Clone(all), func(k database.GarminHealthKind) bool { return slices.Contains(some, k) })
}

// fetchHealth reads what is due of these kinds. An error ends the fetch.
func (p *pass) fetchHealth(ctx context.Context, kinds []database.GarminHealthKind) error {
	if p.health.zone == nil {
		now, err := p.DB.AccountNow(ctx, p.user)
		if err != nil {
			return err
		}
		p.health = healthDays{zone: now.Location(), today: database.CalendarDay(now), listed: map[time.Time]garmin.WatchDay{}}
	}
	for _, kind := range kinds {
		if p.c.RecentDue(kind) {
			if err := p.note(ctx, p.recent(ctx, kind)); err != nil {
				return err
			}
		}
	}
	for _, kind := range histories {
		if slices.Contains(kinds, kind) {
			if err := p.note(ctx, p.history(ctx, kind)); err != nil {
				return err
			}
		}
	}
	return nil
}

// note stores why a kind cannot be read now. Any other error ends the fetch.
func (p *pass) note(ctx context.Context, err error) error {
	e, ok := errors.AsType[*kindError](err)
	if !ok {
		return err
	}
	if e.problem == "" {
		return p.change(ctx, e.kind, func(h *database.GarminHealth) { h.RetryAt = &e.until })
	}
	throttled, retry := e.problem == database.GarminProblemThrottled, time.Now().Add(database.GarminHealthRetry)
	again := p.c.HealthOf(e.kind).Problem == database.GarminProblemThrottled
	if throttled && (!again || e.until.After(retry)) {
		retry = e.until
	}
	if err := p.change(ctx, e.kind, func(h *database.GarminHealth) {
		h.Problem = e.problem
		if h.RetryAt == nil || h.RetryAt.Before(retry) {
			h.RetryAt = &retry
		}
	}); err != nil {
		return err
	}
	if throttled {
		return &endError{database.GarminFetchThrottled, database.GarminProblemThrottled}
	}
	return nil
}

func (p *pass) change(ctx context.Context, kind database.GarminHealthKind, change func(*database.GarminHealth)) error {
	return p.DB.ChangeGarminHealth(ctx, p.user, p.c, kind, change)
}

// recent reads the last days of a kind. Only what was read to the end counts, so
// whatever gets in between, the next fetch reads the same period.
func (p *pass) recent(ctx context.Context, kind database.GarminHealthKind) error {
	first, year := p.c.HealthOf(kind).RecentPeriod(p.health.today)
	if kind == database.GarminWeight && year {
		first = healthStart
	}
	_, err := p.period(ctx, kind, first, p.health.today, func(h *database.GarminHealth) {
		h.Problem, h.ReadAt = "", new(p.c.Began())
		if year {
			h.YearRead = &p.health.today
		}
		if h.ReadBackTo == nil {
			h.ReadBackTo = &first
		}
		if kind == database.GarminWeight {
			h.Complete = true
		}
	})
	return err
}

// period reads the days from first to last. If nothing stops it, done is true and
// finish changes the state together with what became of them. Kinds with one request
// for each day go through the single days.
func (p *pass) period(ctx context.Context, kind database.GarminHealthKind, first, last time.Time, finish func(*database.GarminHealth)) (done bool, err error) {
	if kind.ByDay() {
		if done, err = p.singleDays(ctx, kind, first, last); err != nil || !done {
			return false, err
		}
		return true, p.change(ctx, kind, finish)
	}
	var part healthPart
	if err := p.read(ctx, kind, first, last, &part); err != nil {
		return false, err
	}
	return true, p.change(ctx, kind, func(h *database.GarminHealth) {
		p.add(h, first, last, part)
		finish(h)
	})
}

// singleDays reads the days of a period that were not read yet, the newest
// first, and notes each of them. If there are many, it ends with done being false
// once the fetch ran long enough. The last day on which the watch was worn is read again
// until there is a later one, because the watch can still send values for it.
func (p *pass) singleDays(ctx context.Context, kind database.GarminHealthKind, first, last time.Time) (done bool, err error) {
	if listed, err := p.dayListed(ctx, p.health.today); err != nil || !listed {
		return false, err
	}
	days, known, err := p.daysWith(ctx, kind, first, last)
	if err != nil || !known {
		return false, err
	}
	read := p.c.HealthOf(kind).ReadDays
	days = slices.DeleteFunc(days, func(day time.Time) bool { return slices.ContainsFunc(read, day.Equal) })
	many := len(days) > recentDays+1
	for _, day := range days {
		if many && time.Now().After(p.until) {
			return false, nil
		}
		if ended, known, err := p.ended(ctx, kind, day); err != nil || !known || ended {
			return ended, err
		}
		var part healthPart
		if err := p.readDay(ctx, kind, day, &part); err != nil {
			return false, err
		}
		if err := p.change(ctx, kind, func(h *database.GarminHealth) {
			h.Problem = ""
			if p.wornAfter(day) {
				h.ReadDays = append(h.ReadDays, day)
			}
			h.WentBackTo(day)
			p.add(h, day, day, part)
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// wornAfter tells whether the lists read so far have a later day on which the watch
// was worn.
func (p *pass) wornAfter(day time.Time) bool {
	for other, d := range p.health.listed {
		if d.Worn && other.After(day) {
			return true
		}
	}
	return false
}

// add notes what became of a period.
func (p *pass) add(h *database.GarminHealth, first, last time.Time, part healthPart) {
	h.FirstDay = earliest(h.FirstDay, part.first)
	h.Skip(first, last, part.skipped)
	if h.Kind != database.GarminDaily {
		return
	}
	for day, d := range p.health.listed {
		if d.Worn && !day.Before(first) && !day.After(last) {
			h.WornSince = earliest(h.WornSince, &day)
		}
	}
}

func earliest(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.Before(*a) {
		return b
	}
	return a
}

// history reads on from where the history of a kind was left, until it is
// complete or the fetch ran long enough.
func (p *pass) history(ctx context.Context, kind database.GarminHealthKind) error {
	if !p.c.HistoryDue(kind) {
		return nil
	}
	end, step := p.historyEnd(kind), cmp.Or(daysPerRequest[kind], recentDays)
	for !p.c.HealthOf(kind).Complete && time.Now().Before(p.until) {
		last := p.c.HealthOf(kind).ReadBackTo.AddDate(0, 0, -1)
		if ended, known, err := p.ended(ctx, kind, last); err != nil || !known {
			return err
		} else if ended {
			return p.change(ctx, kind, func(h *database.GarminHealth) { h.Complete = true })
		}
		first := later(last.AddDate(0, 0, 1-step), end)
		if done, err := p.period(ctx, kind, first, last, func(h *database.GarminHealth) {
			h.WentBackTo(first)
			h.Complete = !first.After(end)
		}); err != nil || !done {
			return err
		}
	}
	return nil
}

// historyEnd returns the day with which the history of a kind ends. If no watch
// was ever worn, that is after all days.
func (p *pass) historyEnd(kind database.GarminHealthKind) time.Time {
	if kind == database.GarminDaily {
		return healthStart
	}
	if since := p.c.HealthOf(database.GarminDaily).WornSince; since != nil {
		return *since
	}
	return p.health.today
}

// ended tells whether Garmin has nothing of a kind for a day and before, although the
// list of days goes on. That is so for the pulse, which Garmin keeps for some months
// only. The days after this one were read already, so those before the first one with
// a curve had none. known is false if the list of days cannot be read now.
func (p *pass) ended(ctx context.Context, kind database.GarminHealthKind, day time.Time) (ended, known bool, err error) {
	if kind != database.GarminPulse {
		return false, true, nil
	}
	h, last := p.c.HealthOf(kind), p.health.today
	if h.FirstDay != nil {
		last = h.FirstDay.AddDate(0, 0, -1)
	}
	empty, known, err := p.daysWith(ctx, kind, day.AddDate(0, 0, 1), last)
	empty = slices.DeleteFunc(empty, func(day time.Time) bool { return slices.ContainsFunc(h.SkippedDays, day.Equal) })
	return len(empty) >= pulseGap, known, err
}

func later(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

// readDay reads the value of a day. If that fails twice but works for another day,
// it is due to the day, which is left out.
func (p *pass) readDay(ctx context.Context, kind database.GarminHealthKind, day time.Time, part *healthPart) error {
	var failed error
	for range 2 {
		if failed = p.read(ctx, kind, day, day, part); !aboutKind(failed) {
			return failed
		}
	}
	others, err := p.othersThan(ctx, kind, day)
	if err != nil {
		return err
	}
	for _, other := range others {
		err := p.request(ctx, kind, func(s *garminapi.Session, state string) error {
			_, err := p.records(ctx, s, kind, other, other, state)
			return err
		})
		if err == nil {
			slog.Warn("garmin fetch: health values of a day left out", "kind", kind, "error", failed)
			part.skipped = append(part.skipped, day)
			return nil
		}
		if !aboutKind(err) {
			return err
		}
	}
	return failed
}

// othersThan returns the days that tell whether a failure is due to a day: ones
// with a value about one, two and three months before it, near the start of the history
// also after it. It returns none if the list of days cannot be read now.
func (p *pass) othersThan(ctx context.Context, kind database.GarminHealthKind, day time.Time) (others []time.Time, err error) {
	const reach = otherDays*recentDays + recentDays/2
	last := day.AddDate(0, 0, reach)
	if last.After(p.health.today) {
		last = p.health.today
	}
	days, known, err := p.daysWith(ctx, kind, day.AddDate(0, 0, -reach), last)
	if err != nil || !known {
		return nil, err
	}
	for _, direction := range []int{-1, 1} {
		for i := 1; i <= otherDays && len(others) < otherDays; i++ {
			near := day.AddDate(0, 0, direction*i*recentDays)
			distance := func(d time.Time) time.Duration { return d.Sub(near).Abs() }
			candidates := slices.DeleteFunc(slices.Clone(days), func(d time.Time) bool { return distance(d) >= recentDays/2*24*time.Hour })
			if len(candidates) > 0 {
				others = append(others, slices.MinFunc(candidates, func(a, b time.Time) int { return cmp.Compare(distance(a), distance(b)) }))
			}
		}
	}
	if len(others) == 0 {
		others = append(others, day.AddDate(0, 0, -recentDays)) // nothing of it is stored
	}
	return others, nil
}

// aboutKind tells that a request failed for a reason other than too many.
func aboutKind(err error) bool {
	e, ok := errors.AsType[*kindError](err)
	return ok && e.problem != "" && e.problem != database.GarminProblemThrottled
}

// daysWith returns the days of a period for which the list of days names a value of
// a kind, for the fitness age any of a watch. The newest comes first. known is false
// if the list cannot be read now.
func (p *pass) daysWith(ctx context.Context, kind database.GarminHealthKind, first, last time.Time) (days []time.Time, known bool, err error) {
	for day := last; !day.Before(first); day = day.AddDate(0, 0, -1) {
		if listed, err := p.dayListed(ctx, day); err != nil || !listed {
			return nil, false, err
		}
		d := p.health.listed[day]
		named := d.Worn
		switch kind {
		case database.GarminPulse:
			named = d.RestingPulse
		case database.GarminBodyBattery:
			named = d.BodyBattery
		case database.GarminOxygen:
			named = d.Oxygen
		}
		if named {
			days = append(days, day)
		}
	}
	return days, true, nil
}

// dayListed asks for the list with a day unless one was read already. It reports false
// if that cannot be read now.
func (p *pass) dayListed(ctx context.Context, day time.Time) (bool, error) {
	if _, ok := p.health.listed[day]; ok {
		return true, nil
	}
	if p.c.HealthOf(database.GarminDaily).Problem != "" {
		return false, nil
	}
	err := p.request(ctx, database.GarminDaily, func(s *garminapi.Session, _ string) error {
		return p.list(ctx, s, day.AddDate(0, 0, 1-daysPerRequest[database.GarminDaily]), day, nil)
	})
	return err == nil, p.note(ctx, err)
}

// read asks for the values of a period and stores them, the newest first.
func (p *pass) read(ctx context.Context, kind database.GarminHealthKind, first, last time.Time, part *healthPart) error {
	size := daysPerRequest[kind]
	if size == 0 {
		size = int(last.Sub(first)/(24*time.Hour)) + 1
	}
	for end := last; !end.Before(first); end = end.AddDate(0, 0, -size) {
		begin := later(end.AddDate(0, 0, 1-size), first)
		var records []healthRecord
		if err := p.request(ctx, kind, func(s *garminapi.Session, state string) (err error) {
			records, err = p.records(ctx, s, kind, begin, end, state)
			return err
		}); err != nil {
			return err
		}
		store := func(ctx context.Context) error { return p.store(ctx, kind, records, part) }
		var err error
		if kind == database.GarminDaily && !p.c.HealthOf(kind).Complete {
			err = p.DB.CollectLoadChanges(ctx, p.user, store)
		} else {
			err = store(ctx)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// request sends one for a kind if the fetch may go on. read gets the state of the
// values that it asks for.
func (p *pass) request(ctx context.Context, kind database.GarminHealthKind, read func(s *garminapi.Session, state string) error) error {
	if busy, err := p.DB.ImportRunning(ctx, p.user); err != nil {
		return err
	} else if busy {
		return &endError{database.GarminFetchWaits, database.GarminProblemOtherImport}
	}
	if err := p.DB.CheckGarminFetch(ctx, p.user, p.c); err != nil {
		return err
	}
	if kind.ByDay() {
		if full, err := p.DB.CountGarminDayRequest(ctx, p.user); err != nil {
			return err
		} else if full != nil {
			return &kindError{kind: kind, until: *full}
		}
	}
	err := p.ask(ctx, func(s *garminapi.Session) error { return read(s, model.ExportStateAt(time.Now().In(p.health.zone))) })
	_, closed := errors.AsType[*accessError](err)
	if !closed && errors.Is(err, garminapi.ErrRejected) && !p.answered {
		// Nothing worked yet, so the key can be the reason. If Garmin lists
		// activities for it, only these values are denied.
		if other := p.ask(ctx, func(s *garminapi.Session) error {
			_, err := s.SearchActivities(ctx, garminapi.ActivitySearch{Limit: 1})
			return err
		}); other != nil {
			err, closed = other, true
		}
	}
	if closed {
		end, problem := p.refused(err)
		return &endError{end, problem}
	}
	if wait, ok := errors.AsType[*WaitError](err); ok {
		return &kindError{kind: kind, problem: database.GarminProblemThrottled, until: wait.Until}
	}
	problem := ""
	switch {
	case errors.Is(err, garminapi.ErrRejected), errors.Is(err, garminapi.ErrForbidden), errors.Is(err, garminapi.ErrBadRequest):
		problem = database.GarminProblemRefused
	case errors.Is(err, garminapi.ErrUnexpected), errors.Is(err, garminapi.ErrTooLarge):
		problem = database.GarminProblemUnreadable
	case garminapi.IsUnavailable(err):
		problem = database.GarminProblemUnavailable
	default:
		return err
	}
	slog.Warn("garmin fetch: no health values", "kind", kind, "error", err) // names the status, never an answer
	return &kindError{kind: kind, problem: problem}
}

// records asks for the values of a period and converts them.
func (p *pass) records(ctx context.Context, s *garminapi.Session, kind database.GarminHealthKind, first, last time.Time, state string) ([]healthRecord, error) {
	switch kind {
	case database.GarminDaily:
		return p.dailyRecords(ctx, s, first, last, state)
	case database.GarminSleep:
		return p.sleepRecords(ctx, s, first, last, state)
	case database.GarminHRV:
		return p.hrvRecords(ctx, s, first, last, state)
	case database.GarminWeight:
		return p.weightRecords(ctx, s, first, last, state)
	case database.GarminFitnessAge:
		return p.fitnessAgeRecords(ctx, s, first, state)
	case database.GarminBodyBattery:
		return p.bodyBatteryRecords(ctx, s, first, last)
	case database.GarminPulse:
		answer, err := s.HeartRate(ctx, first)
		if err != nil {
			return nil, err
		}
		samples, err := garmin.PulseOfDay(p.user, first, answer)
		return p.curve(first, samples), unreadable(err)
	case database.GarminOxygen:
		answer, err := s.SpO2(ctx, first)
		if err != nil {
			return nil, err
		}
		samples, err := garmin.OxygenOfDay(p.user, first, answer)
		return p.curve(first, samples), unreadable(err)
	}
	return nil, errors.New("unknown kind of health values")
}

func (p *pass) dailyRecords(ctx context.Context, s *garminapi.Session, first, last time.Time, state string) (records []healthRecord, err error) {
	err = p.list(ctx, s, first, last, func(d garminapi.DailySummary) {
		if !p.c.HealthOf(database.GarminDaily).Enabled {
			return // only read to know the days
		}
		v, err := garmin.DailySummary(p.user, d, state)
		if v != nil || err != nil {
			records = append(records, healthRecord{parseDay(d.CalendarDate), err, func(ctx context.Context) (bool, error) {
				err := p.DB.UpsertHealthDailySummary(ctx, v)
				return slices.Contains(v.Origin.Changed, "resting_heart_rate"), err
			}})
		}
	})
	return records, err
}

func (p *pass) sleepRecords(ctx context.Context, s *garminapi.Session, first, last time.Time, state string) (records []healthRecord, err error) {
	list, err := s.SleepSummaries(ctx, first, last)
	if err != nil {
		return nil, err
	}
	var nights []*model.HealthSleep
	for _, d := range list {
		if v, err := garmin.SleepNight(p.user, d, state); err != nil {
			records = append(records, healthRecord{day: parseDay(d.CalendarDate), err: err})
		} else if v != nil {
			nights = append(nights, v)
		}
	}
	slices.SortStableFunc(nights, garmin.CompareNights)
	for _, v := range nights {
		records = append(records, healthRecord{day: parseDay(v.CalendarDate), store: func(ctx context.Context) (bool, error) {
			err := p.DB.UpsertHealthSleep(ctx, v)
			return len(v.Origin.Changed) > 0, err
		}})
	}
	return records, nil
}

func (p *pass) hrvRecords(ctx context.Context, s *garminapi.Session, first, last time.Time, state string) (records []healthRecord, err error) {
	list, err := s.HRVSummaries(ctx, first, last)
	if err != nil || list == nil {
		return nil, err
	}
	for _, d := range list.HRVSummaries {
		v, err := garmin.HRVNight(p.user, d, state)
		if v != nil || err != nil {
			records = append(records, healthRecord{parseDay(d.CalendarDate), err, func(ctx context.Context) (bool, error) {
				err := p.DB.UpsertHealthHRVSnapshot(ctx, v)
				return len(v.Origin.Changed) > 0, err
			}})
		}
	}
	return records, nil
}

func (p *pass) weightRecords(ctx context.Context, s *garminapi.Session, first, last time.Time, state string) (records []healthRecord, err error) {
	list, err := s.WeightRange(ctx, first, last, true)
	if err != nil || list == nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, d := range list.DailyWeightSummaries {
		entries := d.AllWeightMetrics
		if len(entries) == 0 && d.LatestWeight != nil {
			entries = append(entries, *d.LatestWeight)
		}
		for _, w := range entries {
			v, err := garmin.Weight(p.user, w, state, p.health.zone)
			if v == nil && err == nil || v != nil && seen[v.Origin.MeasurementKey] {
				continue
			}
			if v != nil {
				seen[v.Origin.MeasurementKey] = true
			}
			records = append(records, healthRecord{parseDay(cmp.Or(w.CalendarDate, d.SummaryDate)), err, func(ctx context.Context) (bool, error) {
				return false, p.DB.UpsertHealthWeightEntry(ctx, v)
			}})
		}
	}
	return records, nil
}

func (p *pass) fitnessAgeRecords(ctx context.Context, s *garminapi.Session, day time.Time, state string) ([]healthRecord, error) {
	answer, err := s.FitnessAge(ctx, day, true)
	if err != nil {
		return nil, err
	}
	v := garmin.FitnessAge(p.user, day.Format(time.DateOnly), answer, state)
	if v == nil {
		return nil, nil
	}
	return []healthRecord{{day: day, store: func(ctx context.Context) (bool, error) { return false, p.DB.UpsertHealthFitnessAge(ctx, v) }}}, nil
}

func (p *pass) bodyBatteryRecords(ctx context.Context, s *garminapi.Session, first, last time.Time) (records []healthRecord, err error) {
	reports, err := s.BodyBattery(ctx, first, last, batteryChunks)
	if err != nil {
		return nil, err
	}
	// One day that cannot be read is left out. If there are more and no other day has
	// values, the form of the answer is not the known one.
	bad := 0
	for _, r := range reports {
		samples, err := garmin.BodyBatteryOfDay(p.user, r)
		if err != nil {
			bad++
			records = append(records, healthRecord{day: parseDay(r.Date), err: err})
		}
		records = append(records, p.curve(parseDay(r.Date), samples)...)
	}
	if bad > 1 && bad == len(records) {
		return nil, unreadable(records[0].err)
	}
	return records, nil
}

// unreadable says of an error in the values of an answer that the answer has not the
// known form.
func unreadable(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", garminapi.ErrUnexpected, err)
}

// curve makes a record of the samples of a day, none if it has no samples.
func (p *pass) curve(day time.Time, samples []model.MonitoringSample) []healthRecord {
	if len(samples) == 0 {
		return nil
	}
	return []healthRecord{{day: day, store: func(ctx context.Context) (bool, error) {
		_, err := p.DB.SupplementMonitoringSamples(ctx, p.user, samples)
		return false, err
	}}}
}

// list reads the list of days and notes which values of a watch they have.
func (p *pass) list(ctx context.Context, s *garminapi.Session, first, last time.Time, each func(garminapi.DailySummary)) error {
	list, err := s.DailySummaries(ctx, first, last)
	if err != nil {
		return err
	}
	for day := last; !day.Before(first); day = day.AddDate(0, 0, -1) {
		p.health.listed[day] = garmin.WatchDay{}
	}
	if list == nil {
		return nil
	}
	for _, d := range list.Data {
		if w := garmin.WatchDayOf(d); w.Worn {
			p.health.listed[parseDay(d.CalendarDate)] = w
		}
		if each != nil {
			each(d)
		}
	}
	return nil
}

func parseDay(s string) time.Time {
	day, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}
	}
	return day
}

// store writes the values of a period. What is wrong with one record does not
// hold up the others.
func (p *pass) store(ctx context.Context, kind database.GarminHealthKind, records []healthRecord, part *healthPart) error {
	for _, r := range records {
		err := r.err
		if err == nil {
			var readiness bool
			readiness, err = r.store(ctx)
			*p.readiness = *p.readiness || err == nil && readiness
			if errors.Is(err, database.ErrHealthConflict) {
				err = nil // the value of the account stays
			} else if err != nil && !aboutRecord(err) {
				return err
			}
		}
		if err != nil {
			slog.Warn("garmin fetch: health record left out", "kind", kind, "error", importutil.LogReason(err))
			part.skipped = append(part.skipped, countedDay(r.day))
			continue
		}
		if !r.day.IsZero() {
			part.first = earliest(part.first, &r.day)
		}
	}
	return nil
}

// countedDay counts records without a day under the first one.
func countedDay(day time.Time) time.Time { return later(day, healthStart) }

// aboutRecord tells that a record itself cannot be stored, and not that the
// database does not work.
func aboutRecord(err error) bool {
	if errors.Is(err, database.ErrIncompleteSleep) {
		return true
	}
	e, ok := errors.AsType[*pgconn.PgError](err)
	return ok && slices.Contains([]string{"22", "23", "P0", "P4"}, e.Code[:2])
}
