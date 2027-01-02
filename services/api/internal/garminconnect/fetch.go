package garminconnect

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const (
	// longEnough is how long a fetch begins with further recordings, so that
	// other accounts get their turn.
	longEnough = 30 * time.Minute
	// shortWait is the longest time that a fetch itself waits for Garmin.
	shortWait = 5 * time.Minute
	// enoughFaults in a row that are not due to the files end a fetch.
	enoughFaults = 3
	// maxRecording is the largest file, as for other imports.
	maxRecording = 500 << 20
)

// Fetcher imports what an account does not have from Garmin. Which activities are
// left to import is not stored: every fetch compares Garmin's list again.
type Fetcher struct {
	Service
	Recordings interface {
		Import(ctx context.Context, userID string, r garmin.Recording) (activityID string, created bool, err error)
	}
	// Tests replace the time that passes.
	runs  time.Duration // longEnough if 0
	sleep func(context.Context, time.Duration) error
}

// Fetch works until nothing is due any more or it ran long enough. It returns
// tasks.ErrNothingToDo if it did not begin with any recording, so health values
// alone leave no run in the history. The connection tells what went wrong, so
// this is no error either.
func (f Fetcher) Fetch(ctx context.Context, userID string, report tasks.Reporter) error {
	until, tried := time.Now().Add(cmp.Or(f.runs, longEnough)), 0
	if f.sleep == nil {
		f.sleep = sleep
	}
	readiness := false
	defer func() {
		if publish := f.DB.HealthAnalyticsInvalidation(userID, "sleep", true); readiness && publish != nil {
			publish(context.WithoutCancel(ctx))
		}
	}()
	for {
		c, err := f.DB.BeginGarminFetch(ctx, userID)
		if err == nil {
			p := pass{Fetcher: f, user: userID, c: c, until: until, report: report, tried: tried, readiness: &readiness}
			end, problem := p.run(ctx)
			tried = p.tried
			if errors.Is(context.Cause(ctx), tasks.ErrCauseOwnershipLost) {
				return ctx.Err() // another run may be fetching for this account already
			}
			if ctx.Err() != nil {
				end, problem = stopped(ctx)
			}
			var current bool
			current, err = f.DB.FinishGarminFetch(context.WithoutCancel(ctx), userID, c, end, problem)
			if err == nil && !current && ctx.Err() == nil && time.Now().Before(until) {
				continue // the account changed something, which can make a fetch due
			}
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && !errors.Is(err, database.ErrGarminNotDue):
			return err
		case tried == 0:
			return tasks.ErrNothingToDo
		}
		return nil
	}
}

// stopped tells how a fetch ended whose context did.
func stopped(ctx context.Context) (end database.GarminFetchEnd, problem string) {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, tasks.ErrCauseCancelled):
		return database.GarminFetchCancelled, ""
	case errors.Is(cause, tasks.ErrCauseTimeout), errors.Is(cause, tasks.ErrCauseDiskLow):
		return database.GarminFetchDisrupted, database.GarminProblemStorage
	default:
		return database.GarminFetchShutdown, ""
	}
}

// pass is a fetch for one state of the connection.
type pass struct {
	Fetcher
	user    string
	c       *database.GarminConnection
	until   time.Time
	report  tasks.Reporter
	tried   int // recordings that were begun
	key     string
	session *garminapi.Session
	listed  []int64
	// answered is set once Garmin answered a request with the key.
	answered bool

	// readiness is set once a value changed on which the readiness depends.
	readiness *bool
	asked     int // requests for health values
	health    healthDays
}

func (p *pass) run(ctx context.Context) (end database.GarminFetchEnd, problem string) {
	if busy, err := p.DB.ImportRunning(ctx, p.user); err != nil {
		return p.broken(err)
	} else if busy {
		return database.GarminFetchWaits, database.GarminProblemOtherImport
	}
	var err error
	if p.key, err = p.Service.key(p.user, p.c); err != nil {
		slog.Error("garmin fetch: no key", "error", err)
		if errors.Is(err, secretstore.ErrNoKey) {
			return database.GarminFetchDisrupted, database.GarminProblemNoMasterKey
		}
		return database.GarminFetchKeyUnreadable, database.GarminProblemKeyUnreadable
	}
	// Whether Garmin works at all is told by the exchange of the key and, if it is
	// their time, by the list of activities.
	if err := p.ask(ctx, nil); err != nil {
		return p.refused(err)
	}
	late := p.throttledKinds()
	if err := p.fetchHealth(ctx, without(database.GarminHealthKinds, late)); err != nil {
		return p.ending(err)
	}
	if p.c.Activities {
		if end, problem = p.activities(ctx); end != database.GarminFetchDone {
			return end, problem
		}
		p.c.ActivitiesDone = ctx.Err() == nil
	}
	// A kind that made Garmin ask for fewer requests holds up nothing else.
	if err := p.fetchHealth(ctx, late); err != nil {
		return p.ending(err)
	}
	return database.GarminFetchDone, ""
}

// activities imports the missing ones.
func (p *pass) activities(ctx context.Context) (end database.GarminFetchEnd, problem string) {
	var list []garminapi.Activity
	if err := p.ask(ctx, func(session *garminapi.Session) (err error) {
		list, err = readList(ctx, session, p.c.Since)
		return err
	}); err != nil {
		return p.refused(err)
	}
	for _, a := range list {
		p.listed = append(p.listed, *a.ActivityID)
	}
	found, err := p.settle(ctx, p.user, p.c, p.c.Since, p.c.Change, list)
	if errors.Is(err, database.ErrGarminOutdated) || errors.Is(err, database.ErrGarminNotConnected) {
		return database.GarminFetchDone, ""
	}
	if err != nil {
		return p.broken(err)
	}
	// What failed before comes last, so that it holds up nothing.
	slices.SortStableFunc(found.Missing, func(a, b garminapi.Activity) int {
		_, before := found.tried[*a.ActivityID]
		_, after := found.tried[*b.ActivityID]
		switch {
		case before == after:
			return 0
		case before:
			return 1
		default:
			return -1
		}
	})
	return p.load(ctx, found.Missing)
}

// refused ends a fetch that got no access or no list.
func (p *pass) refused(err error) (end database.GarminFetchEnd, problem string) {
	if _, ok := errors.AsType[*WaitError](err); ok {
		return database.GarminFetchThrottled, database.GarminProblemThrottled
	}
	switch {
	case errors.Is(err, garminapi.ErrRejected), errors.Is(err, garminapi.ErrForbidden):
		return database.GarminFetchKeyRejected, database.GarminProblemKeyRejected
	case garminapi.IsUnavailable(err):
		slog.Warn("garmin fetch: no answer", "error", err)
		return database.GarminFetchDisrupted, database.GarminProblemUnavailable
	}
	return p.broken(err)
}

// broken ends a fetch because something in Skadia does not work. An error of the
// database can contain values, so only its kind is logged.
func (p *pass) broken(err error) (end database.GarminFetchEnd, problem string) {
	if !errors.Is(err, context.Canceled) {
		slog.Error("garmin fetch broke off", "error", importutil.LogReason(err))
	}
	return database.GarminFetchDisrupted, database.GarminProblemStorage
}

// load imports the missing entries.
func (p *pass) load(ctx context.Context, missing []garminapi.Activity) (end database.GarminFetchEnd, problem string) {
	p.report.SetTotal(int64(p.tried + len(missing)))
	faults := 0
	for _, entry := range missing {
		if ctx.Err() != nil || time.Now().After(p.until) {
			break
		}
		if busy, err := p.DB.ImportRunning(ctx, p.user); err != nil {
			return p.broken(err)
		} else if busy {
			return database.GarminFetchWaits, database.GarminProblemOtherImport
		}
		wanted, err := p.DB.BeginGarminAttempt(ctx, p.user, p.c, *entry.ActivityID, startDay(entry))
		switch {
		case errors.Is(err, database.ErrGarminOutdated):
			return database.GarminFetchDone, ""
		case errors.Is(err, database.ErrGarminThrottled):
			return database.GarminFetchThrottled, database.GarminProblemThrottled
		case errors.Is(err, database.ErrGarminSkipped):
			continue
		case err != nil:
			return p.broken(err)
		}
		p.tried++
		fault, failure := p.importEntry(ctx, entry, wanted)
		p.report.SetProgress(int64(p.tried))
		switch {
		case failure == database.GarminFailureThrottled:
			return database.GarminFetchThrottled, database.GarminProblemThrottled
		case failure != "" && fault == database.GarminServiceFault:
			if faults++; faults == enoughFaults {
				if failure == database.GarminFailureStorage {
					return database.GarminFetchDisrupted, database.GarminProblemStorage
				}
				return database.GarminFetchDisrupted, database.GarminProblemUnavailable
			}
		default:
			faults = 0
		}
	}
	return database.GarminFetchDone, ""
}

// startDay returns the local day on which an entry began, or today if Garmin
// does not say.
func startDay(entry garminapi.Activity) time.Time {
	day, err := time.Parse(time.DateOnly, entry.StartTimeLocal[:min(len(entry.StartTimeLocal), len(time.DateOnly))])
	if err != nil {
		return time.Now().UTC()
	}
	return day
}

// importEntry downloads and imports an entry and stores what became of it.
// failure is empty if that is settled.
func (p *pass) importEntry(ctx context.Context, entry garminapi.Activity, wanted time.Time) (fault database.GarminFaultOf, failure string) {
	id := *entry.ActivityID
	// What is known about the entry now is stored even if the fetch has to end.
	store := context.WithoutCancel(ctx)
	result, err := p.transfer(ctx, entry, wanted)
	if err == nil {
		if err = p.DB.SettleGarminImport(store, p.user, p.c, result); err == nil {
			if result.ActivityID != "" {
				p.DB.StoreGarminIDs(store, p.user, map[int64]string{id: result.ActivityID}, p.listed)
			}
			return 0, ""
		}
	}
	if ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), tasks.ErrCauseShutdown) {
			if err := p.DB.ReturnGarminAttempt(store, p.user, p.c, id); err != nil {
				slog.Error("garmin fetch: attempt not returned", "error", err)
			}
		}
		return 0, ""
	}
	fault, failure = reasonOf(err)
	level := slog.LevelWarn
	if failure == database.GarminFailureStorage {
		level = slog.LevelError
	}
	cause := importutil.LogReason(err)
	if garminapi.IsUnavailable(err) {
		cause = err.Error() // names the status
	}
	slog.Log(ctx, level, "garmin fetch: recording not imported", "reason", failure, "error", cause)
	if err := p.DB.FailGarminAttempt(store, p.user, p.c, id, fault, failure); err != nil {
		slog.Error("garmin fetch: failure not stored", "error", err)
	}
	return fault, failure
}

func (p *pass) transfer(ctx context.Context, entry garminapi.Activity, wanted time.Time) (database.GarminImport, error) {
	result := database.GarminImport{GarminID: *entry.ActivityID, WantedSince: wanted}
	var file garminapi.Recording
	if err := p.ask(ctx, func(session *garminapi.Session) (err error) {
		file, err = session.ActivityFile(ctx, result.GarminID, maxRecording)
		return err
	}); err != nil {
		return result, err
	}
	recording := garmin.Recording{ActivityID: result.GarminID, Name: file.Name, Data: file.Data, WantedSince: wanted}
	if entry.ActivityType != nil {
		recording.TypeKey = entry.ActivityType.TypeKey
	}
	var err error
	result.ActivityID, result.Created, err = p.Recordings.Import(ctx, p.user, recording)
	if errors.Is(err, importer.ErrDeletedRecording) || errors.Is(err, importer.ErrLegsKept) {
		return result, nil
	}
	return result, err
}

// reasonOf tells what the failure of an attempt is due to.
func reasonOf(err error) (database.GarminFaultOf, string) {
	if _, ok := errors.AsType[*WaitError](err); ok {
		return database.GarminServiceFault, database.GarminFailureThrottled
	}
	for _, known := range []struct {
		err     error
		fault   database.GarminFaultOf
		failure string
	}{
		{garminapi.ErrNotFound, database.GarminFileFault, database.GarminFailureNoFile},
		{garminapi.ErrNoRecording, database.GarminFileFault, database.GarminFailureNoFile},
		{garminapi.ErrTooLarge, database.GarminFileFault, database.GarminFailureTooLarge},
		{garminapi.ErrDamagedArchive, database.GarminFileFault, database.GarminFailureUnreadable},
		{garminapi.ErrSeveralRecordings, database.GarminFileFault, database.GarminFailureUnreadable},
		{garmin.ErrUnreadable, database.GarminFileFault, database.GarminFailureUnreadable},
		{garmin.ErrReadingTooLong, database.GarminHopelessFile, database.GarminFailureSlow},
		{garminapi.ErrRejected, database.GarminServiceFault, database.GarminFailureDenied},
		{garminapi.ErrForbidden, database.GarminServiceFault, database.GarminFailureDenied},
	} {
		if errors.Is(err, known.err) {
			return known.fault, known.failure
		}
	}
	if garminapi.IsUnavailable(err) {
		return database.GarminServiceFault, database.GarminFailureUnavailable
	}
	return database.GarminServiceFault, database.GarminFailureStorage
}

// ask sends requests with the token of the fetch, or only opens a session if read
// is nil. It opens another session if the
// token has expired, and waits once if Garmin asks for a short time. Otherwise
// that is a *WaitError. An *accessError means that there is no session.
func (p *pass) ask(ctx context.Context, read func(*garminapi.Session) error) error {
	reopened, waited := false, false
	for {
		var err error
		fresh := p.session == nil
		if fresh {
			if p.session, err = p.Garmin.Open(ctx, p.key); err != nil {
				err = &accessError{err}
			}
		}
		if err == nil && read != nil {
			err = read(p.session)
			p.answered = p.answered || err == nil
		}
		throttled, ok := errors.AsType[*garminapi.ThrottledError](err)
		switch {
		case ok:
			until, err := p.DB.ThrottleGarmin(ctx, p.user, p.c.ID, throttled.Wait)
			if err != nil {
				return err
			}
			if wait := time.Until(until); waited || wait > shortWait {
				return &WaitError{until}
			} else if err := p.sleep(ctx, wait); err != nil {
				return err
			}
			waited = true
		case errors.Is(err, garminapi.ErrRejected) && !fresh && !reopened:
			p.session, reopened = nil, true
		default:
			return err
		}
	}
}

// accessError is a failed exchange of the key for access to the account.
type accessError struct{ error }

func (e *accessError) Unwrap() error { return e.error }

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
