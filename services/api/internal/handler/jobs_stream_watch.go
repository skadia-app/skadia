package handler

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// jobStreamTiming holds the intervals of the job stream.
type jobStreamTiming struct {
	// probe is how often the process looks for changed job lists, and so the
	// longest a new job or new progress stays unnoticed.
	probe time.Duration
	// countsEvery is the number of probes from one read of the pending
	// enrichments and unread notifications to the next.
	countsEvery int
	// snapshot is how often a stream reloads and resends everything even if
	// no probe reported a change. It bounds how long a client can show an
	// outdated list, and stays below the 120 s after which clients that hear
	// nothing poll the job list themselves.
	snapshot time.Duration
	// keepalive and revalidate are the pauses between two keepalive comments
	// and between two checks that the account and the session are still current.
	// A stream also checks this whenever it has jobs to send.
	keepalive  time.Duration
	revalidate time.Duration
}

var defaultJobStreamTiming = jobStreamTiming{
	probe:       5 * time.Second,
	countsEvery: 6,
	snapshot:    time.Minute,
	keepalive:   30 * time.Second,
	revalidate:  5 * time.Minute,
}

// jobStreamProbeTimeout ends a probe that hangs, so that it frees its
// connection.
const jobStreamProbeTimeout = 15 * time.Second

// jobStreamWatch looks for changed job lists on behalf of all job streams of
// this process, with one query for all of them. Jobs are written by every API
// process and by the ML service directly in the database, without an event
// that all of them send, so the database itself is what the watch asks. It
// runs while at least one stream is open. The zero value is ready to use.
type jobStreamWatch struct {
	timing *jobStreamTiming // nil: defaultJobStreamTiming

	mu      sync.Mutex
	streams map[*jobStreamSubscription]struct{}
	stop    context.CancelFunc
}

// jobStreamSubscription hands the results of the probes to one stream.
type jobStreamSubscription struct {
	userID  string
	isAdmin bool
	// ready holds a token while a result waits to be taken.
	ready chan struct{}

	mu     sync.Mutex
	latest jobStreamProbe
}

// jobStreamProbe is what a probe found for one stream.
type jobStreamProbe struct {
	marks  database.JobMarks
	counts jobStreamCounts
}

// jobStreamCounts are the counters of the job stream; nil means not read.
type jobStreamCounts struct {
	pendingEnrichments  *int
	unreadNotifications *int
}

func (w *jobStreamWatch) intervals() jobStreamTiming {
	if w.timing != nil {
		return *w.timing
	}
	return defaultJobStreamTiming
}

// subscribe registers a stream and starts the watch with the first one.
func (w *jobStreamWatch) subscribe(db *database.DB, userID string, isAdmin bool) *jobStreamSubscription {
	sub := &jobStreamSubscription{userID: userID, isAdmin: isAdmin, ready: make(chan struct{}, 1)}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.streams == nil {
		w.streams = map[*jobStreamSubscription]struct{}{}
	}
	w.streams[sub] = struct{}{}
	if w.stop == nil {
		ctx, cancel := context.WithCancel(context.Background())
		w.stop = cancel
		go w.run(ctx, db)
	}
	return sub
}

// unsubscribe removes a stream and stops the watch with the last one.
func (w *jobStreamWatch) unsubscribe(sub *jobStreamSubscription) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.streams, sub)
	if len(w.streams) == 0 && w.stop != nil {
		w.stop()
		w.stop = nil
	}
}

func (w *jobStreamWatch) run(ctx context.Context, db *database.DB) {
	timing := w.intervals()
	ticker := time.NewTicker(timing.probe)
	defer ticker.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.probeSafely(ctx, db, n%timing.countsEvery == 0)
		}
	}
}

// probeSafely keeps a panic in one probe from ending the process: the watch
// runs outside of any request. The next probe tries again.
func (w *jobStreamWatch) probeSafely(ctx context.Context, db *database.DB, withCounts bool) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("SSE: job list probe panicked", "panic", rec, "stack", string(debug.Stack()))
		}
	}()
	w.probe(ctx, db, withCounts)
}

// probe reads the marks, and the counts when asked to, for all open streams.
func (w *jobStreamWatch) probe(ctx context.Context, db *database.DB, withCounts bool) {
	ctx, cancel := context.WithTimeout(ctx, jobStreamProbeTimeout)
	defer cancel()

	var subs []*jobStreamSubscription
	users := map[string]struct{}{}
	anyAdmin := false
	w.mu.Lock()
	for sub := range w.streams {
		// One ID that is no UUID would fail the query for everybody.
		if uuid.Validate(sub.userID) != nil {
			continue
		}
		subs = append(subs, sub)
		users[sub.userID] = struct{}{}
		anyAdmin = anyAdmin || sub.isAdmin
	}
	w.mu.Unlock()
	if len(subs) == 0 {
		return
	}
	userIDs := slices.Collect(maps.Keys(users))

	// The lists of all streams are one read of the queue. What a stream may
	// see of it is decided by For, the counters are read as each account.
	marks, err := db.ListedJobMarks(dbaccount.System(ctx, dbaccount.Jobs), userIDs, anyAdmin, hiddenTaskKeys())
	if err != nil {
		warnUnlessCanceled(ctx, "SSE: job list probe failed", err)
		return
	}
	countsOf := func(string) jobStreamCounts { return jobStreamCounts{} }
	if withCounts {
		countsOf = readJobStreamCounts(ctx, db, userIDs)
	}
	for _, sub := range subs {
		sub.deliver(jobStreamProbe{marks: marks.For(sub.userID, sub.isAdmin), counts: countsOf(sub.userID)})
	}
}

// readJobStreamCounts reads the counters of several users, each account in
// one pass. A counter that cannot be read stays nil.
func readJobStreamCounts(ctx context.Context, db *database.DB, userIDs []string) func(userID string) jobStreamCounts {
	sampled, err := db.SampleAccountCounts(ctx, userIDs)
	if err != nil {
		warnUnlessCanceled(ctx, "SSE: reading the counters of the job display failed", err)
	}
	return func(userID string) jobStreamCounts {
		c := sampled[userID]
		return jobStreamCounts{pendingEnrichments: c.PendingEnrichments, unreadNotifications: c.UnreadNotifications}
	}
}

// warnUnlessCanceled logs a failed read, except where it only failed because
// the last stream closed.
func warnUnlessCanceled(ctx context.Context, msg string, err error) {
	if !errors.Is(ctx.Err(), context.Canceled) {
		slog.Warn(msg, "error", err)
	}
}

// deliver replaces a result the stream has not taken yet, but keeps its
// counts if the new one has none.
func (s *jobStreamSubscription) deliver(probe jobStreamProbe) {
	s.mu.Lock()
	defer s.mu.Unlock()
	probe.counts = probe.counts.or(s.latest.counts)
	s.latest = probe
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// take returns the latest result and removes its counts.
func (s *jobStreamSubscription) take() jobStreamProbe {
	s.mu.Lock()
	defer s.mu.Unlock()
	probe := s.latest
	s.latest.counts = jobStreamCounts{}
	return probe
}

// or returns the counts with those that were not read filled in from other.
func (c jobStreamCounts) or(other jobStreamCounts) jobStreamCounts {
	return jobStreamCounts{
		pendingEnrichments:  cmp.Or(c.pendingEnrichments, other.pendingEnrichments),
		unreadNotifications: cmp.Or(c.unreadNotifications, other.unreadNotifications),
	}
}

// differs reports whether a counter that was read is not the one in known.
func (c jobStreamCounts) differs(known jobStreamCounts) bool {
	changed := func(now, before *int) bool { return now != nil && (before == nil || *now != *before) }
	return changed(c.pendingEnrichments, known.pendingEnrichments) ||
		changed(c.unreadNotifications, known.unreadNotifications)
}
