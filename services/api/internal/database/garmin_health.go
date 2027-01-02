package database

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// What is fetched of the health values of a Garmin account, and how far. The
// lock of the connection protects it. A fetch stores the values first and moves
// the state afterwards, so what it was reading when it ended is read again.

// GarminHealthKind is a kind of values with its own switch.
type GarminHealthKind string

const (
	// GarminDaily is the list of days. It also tells on which days the watch was
	// worn, so it is read for other kinds even if it is switched off.
	GarminDaily      GarminHealthKind = "daily"
	GarminSleep      GarminHealthKind = "sleep"
	GarminHRV        GarminHealthKind = "hrv"
	GarminWeight     GarminHealthKind = "weight"
	GarminFitnessAge GarminHealthKind = "fitness_age"

	GarminPulse       GarminHealthKind = "heart_rate"
	GarminBodyBattery GarminHealthKind = "body_battery"
	GarminOxygen      GarminHealthKind = "oxygen"

	// GarminCourses is only the switch of GarminCurves and has no state of its own.
	GarminCourses GarminHealthKind = "courses"
)

// GarminHealthKinds are all kinds in the order in which their recent days are
// read. Those with one request for each day share a limit and come last, first of
// them the pulse, because Garmin has it for some months only.
var GarminHealthKinds = []GarminHealthKind{GarminDaily, GarminSleep, GarminHRV, GarminWeight, GarminBodyBattery, GarminPulse, GarminOxygen, GarminFitnessAge}

// GarminHealthSwitches are what an account switches, in the order in which it is
// shown.
var GarminHealthSwitches = []GarminHealthKind{GarminDaily, GarminSleep, GarminHRV, GarminWeight, GarminFitnessAge, GarminCourses}

// GarminCurves are the kinds with the values over a day, in the order in which they
// are shown. GarminCourses switches them together.
var GarminCurves = []GarminHealthKind{GarminPulse, GarminBodyBattery, GarminOxygen}

// needsDays tells whether the history of a kind ends where the list of days has
// the first day with values of a watch.
func (k GarminHealthKind) needsDays() bool { return k != GarminDaily && k != GarminWeight }

// ByDay tells whether a kind takes one request for each day. Only days for which
// the list of days names a value are asked for. Garmin would also answer with an
// older fitness age for a day without a watch. So nothing of the kind is read
// without the list.
func (k GarminHealthKind) ByDay() bool {
	return k == GarminFitnessAge || k == GarminPulse || k == GarminOxygen
}

// The problems of a kind, next to GarminProblemUnavailable and
// GarminProblemThrottled.
const (
	GarminProblemRefused    = "refused"    // Garmin denies these values
	GarminProblemUnreadable = "unreadable" // the answer makes no sense
)

// GarminHealthRetry is how long a kind waits after a problem. The recent days
// are not read more often either.
const GarminHealthRetry = time.Hour

// GarminDayRequests is how many requests for a single day Garmin gets within an
// hour, of all kinds with one for each day together.
const GarminDayRequests = 300

// How far back the recent days reach: once a day a year, because a watch can send
// its values weeks later, otherwise GarminRecentDays.
const (
	GarminRecentDays = 30
	garminYear       = 365
)

// GarminHealth is the state of a kind. Days are at midnight UTC.
type GarminHealth struct {
	Kind    GarminHealthKind
	Enabled bool
	// The history has been read from today back to ReadBackTo, nil before the
	// first time. Complete tells that this is all of it.
	ReadBackTo *time.Time
	Complete   bool
	FirstDay   *time.Time // the first day with a value
	// WornSince is the first day with values of a watch, for GarminDaily only.
	WornSince *time.Time
	// ReadAt is when the last fetch began that read the recent days, nil if they
	// are to be read now. YearRead is the day of the last one that read all that
	// RecentPeriod names for the first time on a day.
	ReadAt   *time.Time
	YearRead *time.Time
	// ReadDays are the days that a kind with one request for each has read, as far
	// back as RecentPeriod can reach.
	ReadDays []time.Time
	// SkippedDays could not be read or stored.
	SkippedDays []time.Time
	// Problem tells why the last attempt failed. The next one waits until RetryAt.
	// Without a problem a kind with one request for each day waits for the next
	// ones until then.
	Problem string
	RetryAt *time.Time

	dueAt *time.Time
}

// RecentPeriod returns the first of the recent days that a fetch has to read. The
// first time on a day, or if the account asks for it, that is a year before the
// last time this was done. An open history reads what is before its own end.
func (h *GarminHealth) RecentPeriod(today time.Time) (first time.Time, year bool) {
	first = today.AddDate(0, 0, -GarminRecentDays)
	year = h.ReadAt == nil || h.YearRead == nil || h.YearRead.Before(today)
	if year && h.YearRead != nil {
		first = h.yearStart()
	}
	if !h.Complete && h.ReadBackTo != nil && first.Before(*h.ReadBackTo) {
		first = *h.ReadBackTo
	}
	return first, year
}

func (h *GarminHealth) yearStart() time.Time { return h.YearRead.AddDate(0, 0, 1-garminYear) }

// WentBackTo notes that the history was read down to a day.
func (h *GarminHealth) WentBackTo(day time.Time) {
	if h.ReadBackTo != nil && day.Before(*h.ReadBackTo) {
		h.ReadBackTo = &day
	}
}

// Skip replaces which days of a period were left out.
func (h *GarminHealth) Skip(first, last time.Time, days []time.Time) {
	kept := slices.DeleteFunc(slices.Clone(h.SkippedDays), func(d time.Time) bool { return !d.Before(first) && !d.After(last) })
	kept = append(kept, days...)
	slices.SortFunc(kept, time.Time.Compare)
	h.SkippedDays = slices.CompactFunc(kept, time.Time.Equal)
}

func readGarminHealth(ctx context.Context, q Querier, userID string) ([]GarminHealth, error) {
	all := make([]GarminHealth, len(GarminHealthKinds))
	for i, kind := range GarminHealthKinds {
		all[i].Kind = kind
	}
	rows, err := q.Query(ctx, `SELECT kind, enabled, read_back_to, complete, first_day, worn_since, read_at, year_read, read_days, skipped_days,
		COALESCE(problem, ''), retry_at, due_at FROM garmin_health WHERE user_id = $1`, userID)
	if err == nil {
		var h GarminHealth
		_, err = pgx.ForEachRow(rows, []any{&h.Kind, &h.Enabled, &h.ReadBackTo, &h.Complete, &h.FirstDay, &h.WornSince, &h.ReadAt, &h.YearRead, &h.ReadDays, &h.SkippedDays,
			&h.Problem, &h.RetryAt, &h.dueAt}, func() error {
			if i := slices.Index(GarminHealthKinds, h.Kind); i >= 0 {
				all[i] = h
			}
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read Garmin health state: %w", err)
	}
	return all, nil
}

// saveHealth stores what changed since the connection was read.
func (c *GarminConnection) saveHealth(ctx context.Context, tx pgx.Tx, userID string) error {
	for i, h := range c.Health {
		if reflect.DeepEqual(h, c.storedHealth[i]) {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO garmin_health (user_id, kind, enabled, read_back_to, complete, first_day, worn_since, read_at, year_read, read_days, skipped_days, problem, retry_at, due_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10::date[], '{}'), COALESCE($11::date[], '{}'), NULLIF($12, ''), $13, $14)
			ON CONFLICT (user_id, kind) DO UPDATE SET enabled = EXCLUDED.enabled, read_back_to = EXCLUDED.read_back_to, complete = EXCLUDED.complete,
			       first_day = EXCLUDED.first_day, worn_since = EXCLUDED.worn_since, read_at = EXCLUDED.read_at, year_read = EXCLUDED.year_read,
			       read_days = EXCLUDED.read_days, skipped_days = EXCLUDED.skipped_days, problem = EXCLUDED.problem, retry_at = EXCLUDED.retry_at, due_at = EXCLUDED.due_at`,
			userID, h.Kind, h.Enabled, h.ReadBackTo, h.Complete, h.FirstDay, h.WornSince, h.ReadAt, h.YearRead, h.ReadDays, h.SkippedDays, h.Problem, h.RetryAt, h.dueAt); err != nil {
			return fmt.Errorf("save Garmin health state: %w", err)
		}
	}
	return nil
}

// HealthOf returns the state of a kind.
func (c *GarminConnection) HealthOf(kind GarminHealthKind) *GarminHealth {
	return &c.Health[slices.Index(GarminHealthKinds, kind)]
}

// SwitchHealth turns a kind on or off. Turned on again, its whole history is
// read anew.
func (c *GarminConnection) SwitchHealth(kind GarminHealthKind, on bool) {
	if kind == GarminCourses {
		for _, curve := range GarminCurves {
			c.SwitchHealth(curve, on)
		}
		return
	}
	h := c.HealthOf(kind)
	if !on || h.Enabled {
		h.Enabled = on
		return
	}
	*h = GarminHealth{Kind: kind, Enabled: true}
}

// readsHealth tells whether a kind is fetched, for itself or for others.
func (c *GarminConnection) readsHealth(kind GarminHealthKind) bool {
	return slices.ContainsFunc(c.Health, func(h GarminHealth) bool {
		return h.Enabled && (h.Kind == kind || kind == GarminDaily && h.Kind.needsDays())
	})
}

// daysMissing tells that the history of a kind waits for the list of days.
func (c *GarminConnection) daysMissing(kind GarminHealthKind) bool {
	days := c.HealthOf(GarminDaily)
	return kind.needsDays() && (!days.Complete || days.Problem != "")
}

// waitsForDays tells that nothing of a kind can be read before the list of days.
func (c *GarminConnection) waitsForDays(kind GarminHealthKind) bool {
	return kind.ByDay() && c.HealthOf(GarminDaily).Problem != ""
}

// RecentDue tells whether a fetch that began when the connection was read has to
// read the recent days.
func (c *GarminConnection) RecentDue(kind GarminHealthKind) bool {
	h := c.HealthOf(kind)
	if !c.readsHealth(kind) || c.waitsForDays(kind) {
		return false
	}
	if h.Problem != "" {
		return !h.RetryAt.After(c.now)
	}
	at := c.recentAt(h)
	return at != nil && !at.After(c.now)
}

// recentAt returns when to read the recent days, nil for only on request.
func (c *GarminConnection) recentAt(h *GarminHealth) *time.Time {
	at := c.now
	if h.ReadAt != nil {
		if c.IntervalMinutes == 0 {
			return nil
		}
		at = h.ReadAt.Add(max(time.Duration(c.IntervalMinutes)*time.Minute, GarminHealthRetry))
	}
	if h.Kind.ByDay() && h.RetryAt != nil && h.RetryAt.After(at) {
		at = *h.RetryAt
	}
	return &at
}

// HistoryDue tells whether such a fetch can go on with the history.
func (c *GarminConnection) HistoryDue(kind GarminHealthKind) bool {
	h := c.HealthOf(kind)
	return c.readsHealth(kind) && !h.Complete && h.ReadBackTo != nil && !c.daysMissing(kind) && (h.RetryAt == nil || !h.RetryAt.After(c.now))
}

// healthDue returns when there is something to fetch of a kind, nil for never.
func (c *GarminConnection) healthDue(h *GarminHealth) *time.Time {
	switch {
	case !c.readsHealth(h.Kind), c.waitsForDays(h.Kind): // the list is due itself
		return nil
	case h.Problem != "":
		open := slices.ContainsFunc(c.Health, func(h GarminHealth) bool { return c.readsHealth(h.Kind) && !h.Complete })
		if c.IntervalMinutes == 0 && !open {
			return nil
		}
		return h.RetryAt
	}
	due := c.recentAt(h)
	// The list of days is due itself if the history waits for it.
	if !h.Complete && !c.daysMissing(h.Kind) {
		history := &c.now
		if h.RetryAt != nil && h.RetryAt.After(c.now) {
			history = h.RetryAt
		}
		due = earlier(due, history)
	}
	return due
}

// earlier returns the earlier of two times, of which nil is never.
func earlier(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.Before(*a) {
		return b
	}
	return a
}

// scheduleHealth notes when each kind is due, but not before earliest.
func (c *GarminConnection) scheduleHealth(earliest time.Time) {
	for i := range c.Health {
		h := &c.Health[i]
		if h.dueAt = c.healthDue(h); h.dueAt != nil && h.dueAt.Before(earliest) {
			h.dueAt = &earliest
		}
	}
}

// HealthProblem returns why values of a kind are missing and when the next
// attempt is, nil for only on request. What waits for the list of days has the
// problem of that.
func (c *GarminConnection) HealthProblem(kind GarminHealthKind) (problem string, retry *time.Time) {
	h := c.HealthOf(kind)
	if c.waitsForDays(kind) || h.Problem == "" && !h.Complete && kind.needsDays() {
		h = c.HealthOf(GarminDaily)
	}
	if h.Problem == "" || c.Paused || c.NeedsKey() {
		return h.Problem, nil
	}
	return h.Problem, c.healthDue(h)
}

// CheckGarminFetch returns ErrGarminOutdated or ErrGarminThrottled if the fetch
// has to end before its next request.
func (db *DB) CheckGarminFetch(ctx context.Context, userID string, fetch *GarminConnection) error {
	return checkGarminFetch(ctx, db.Pool, userID, fetch, "")
}

func checkGarminFetch(ctx context.Context, q Querier, userID string, fetch *GarminConnection, lock string) error {
	c, err := readGarminConnection(ctx, q, userID, lock)
	if errors.Is(err, ErrGarminNotConnected) || err == nil && (c.Change != fetch.Change || c.Paused) {
		return ErrGarminOutdated
	}
	if err != nil {
		return err
	}
	if c.ThrottledUntil != nil && c.ThrottledUntil.After(c.now) {
		return ErrGarminThrottled
	}
	var active bool
	if err := q.QueryRow(ctx, `SELECT is_active AND deleted_at IS NULL FROM users WHERE id = $1`, userID).Scan(&active); err != nil {
		return fmt.Errorf("check the account of a Garmin fetch: %w", err)
	}
	if !active {
		return ErrGarminOutdated
	}
	return nil
}

// CountGarminDayRequest notes a request for a single day before it is sent, so that
// neither a restart nor another kind gets around the limit. That it is sent again at
// once, for example with a new token, does not count. With GarminDayRequests
// within the last hour it notes none, and returns when all of them are over.
func (db *DB) CountGarminDayRequest(ctx context.Context, userID string) (full *time.Time, err error) {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE garmin_connections SET day_requests = ARRAY(SELECT at FROM unnest(day_requests) at WHERE at > clock_timestamp() - interval '1 hour') || clock_timestamp()
		WHERE user_id = $1 AND (SELECT count(*) FROM unnest(day_requests) at WHERE at > clock_timestamp() - interval '1 hour') < $2`, userID, GarminDayRequests)
	if err == nil && tag.RowsAffected() == 0 {
		err = db.Pool.QueryRow(ctx, `SELECT (SELECT max(at) FROM unnest(day_requests) at) + interval '1 hour' FROM garmin_connections WHERE user_id = $1`, userID).Scan(&full)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGarminOutdated // no longer connected
	}
	if err != nil {
		return nil, fmt.Errorf("count Garmin requests: %w", err)
	}
	return full, nil
}

// ChangeGarminHealth changes the state of a kind, also in fetch. It returns
// ErrGarminOutdated if the account did something with the connection since the
// fetch began. Recent days that were read prove that the key works. So does a
// history that went on or a single day that was not read before, which also ends
// the longer and longer waits.
func (db *DB) ChangeGarminHealth(ctx context.Context, userID string, fetch *GarminConnection, kind GarminHealthKind, change func(*GarminHealth)) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		c, err := lockGarminFetchTx(ctx, tx, userID, fetch)
		if err != nil {
			return err
		}
		if c == nil {
			return ErrGarminOutdated
		}
		h := c.HealthOf(kind)
		before := *h
		change(h)
		wentOn := h.Complete != before.Complete || !reflect.DeepEqual(h.ReadBackTo, before.ReadBackTo) || len(h.ReadDays) > len(before.ReadDays)
		if wentOn {
			c.failures, c.throttles = 0, 0
		}
		if wentOn || !reflect.DeepEqual(h.ReadAt, before.ReadAt) {
			c.keyWorks(false)
		}
		if h.YearRead != nil {
			h.ReadDays = slices.DeleteFunc(slices.Clone(h.ReadDays), h.yearStart().After)
		}
		if err := c.save(ctx, tx, userID); err != nil {
			return err
		}
		fetch.Health = c.Health
		return nil
	})
}

// LoadInputsPending reports whether an import of the account still changes what
// the training load is computed from: one that runs, or the history of the daily
// values, which has the resting pulse. It does not wait for a fetch that fails
// again and again.
func (db *DB) LoadInputsPending(ctx context.Context, userID string) (bool, error) {
	if running, err := db.ImportRunning(ctx, userID); err != nil || running {
		return running, err
	}
	var pending bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM garmin_health h JOIN garmin_connections c ON c.user_id = h.user_id
		WHERE h.user_id = $1 AND h.kind = $2 AND h.enabled AND NOT h.complete AND h.problem IS NULL AND h.due_at > now() - $3::interval
		  AND NOT c.paused AND c.key_rejections = 0 AND c.failures <= 1 AND (c.throttled_until IS NULL OR c.throttled_until <= now()))`,
		userID, GarminDaily, GarminHealthRetry).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("read Garmin health state: %w", err)
	}
	return pending, nil
}
