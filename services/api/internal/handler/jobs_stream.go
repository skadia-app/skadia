package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// sseConnections tracks active SSE connections per user to prevent resource
// exhaustion (each connection holds a goroutine + NATS subscription + DB snapshots).
var sseConnections struct {
	sync.Mutex
	count map[string]int
}

func init() {
	sseConnections.count = make(map[string]int)
}

const maxSSEPerUser = 3

func sseAcquire(userID string) bool {
	sseConnections.Lock()
	defer sseConnections.Unlock()
	if sseConnections.count[userID] >= maxSSEPerUser {
		return false
	}
	sseConnections.count[userID]++
	return true
}

func sseRelease(userID string) {
	sseConnections.Lock()
	defer sseConnections.Unlock()
	sseConnections.count[userID]--
	if sseConnections.count[userID] <= 0 {
		delete(sseConnections.count, userID)
	}
}

const maxSSEErrorLen = 200

// jobStream is one open job stream and what its client has been sent.
type jobStream struct {
	h       *Handler
	w       http.ResponseWriter
	flusher http.Flusher
	userID  string
	isAdmin bool
	// session is the generation of the session that opened the stream; nil if
	// none did.
	session *int

	lists  activeJobLists
	marks  database.JobMarks // of the lists; older than them or equally old
	counts jobStreamCounts
}

// write sends one frame of the event stream.
func (s *jobStream) write(format string, args ...any) error {
	if _, err := fmt.Fprintf(s.w, format, args...); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

// errStreamEnded closes a stream whose account or session is no longer current.
var errStreamEnded = errors.New("the session of the stream has ended")

// mayContinue reports whether the account and the session that opened the
// stream are still current. An error of the database does not end the stream.
func (s *jobStream) mayContinue(ctx context.Context) bool {
	var current bool
	err := s.h.DB.Pool.QueryRow(ctx,
		"SELECT ($2::int IS NULL OR session_generation = $2) AND is_active FROM users WHERE id = $1", s.userID, s.session,
	).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		warnUnlessCanceled(ctx, "SSE: user revalidation query failed", err)
		return true
	}
	if !current {
		slog.Info("SSE: closing stream of an ended session", "user_id", s.userID)
	}
	return current
}

// load rereads the lists of the given sources and reports whether it could
// read any. marks has to be older than the call: a change in between then
// shows as a new mark at the next probe. A change that is undone before that
// probe, such as a job that appears and ends, leaves the mark as it was; what
// was read of it stays until the next complete list (jobStreamTiming.snapshot).
// With nil, a list that is not the one known so far loses its mark, which the
// next probe replaces. Keeping the mark would hide that the list changes back.
func (s *jobStream) load(ctx context.Context, sources []database.JobSource, marks database.JobMarks) bool {
	before := maps.Clone(s.lists)
	read := s.h.loadActiveJobs(ctx, s.userID, s.isAdmin, s.lists, sources)
	for _, source := range read {
		if marks != nil {
			s.marks[source] = marks[source]
		} else if !reflect.DeepEqual(before[source], s.lists[source]) {
			delete(s.marks, source)
		}
	}
	return len(read) > 0
}

// sendSnapshot reloads everything and sends it.
func (s *jobStream) sendSnapshot(ctx context.Context, marks database.JobMarks) error {
	if !s.load(ctx, database.JobSources, marks) {
		return nil
	}
	return s.sendJobs(ctx, readJobStreamCounts(ctx, s.h.DB, []string{s.userID})(s.userID))
}

// sendChanges reloads and sends what a probe found changed, or sends nothing.
func (s *jobStream) sendChanges(ctx context.Context, probe jobStreamProbe) error {
	var changed []database.JobSource
	for _, source := range database.JobSources {
		if known, ok := s.marks[source]; !ok || known != probe.marks[source] {
			changed = append(changed, source)
		}
	}
	reloaded := len(changed) > 0 && s.load(ctx, changed, probe.marks)
	if !reloaded && !probe.counts.differs(s.counts) {
		return nil
	}
	return s.sendJobs(ctx, probe.counts)
}

// sendJobs sends the loaded jobs together with the counters just read. A
// counter that was not read is left out; the client then keeps its value. If
// the session has ended, it sends nothing and returns errStreamEnded.
func (s *jobStream) sendJobs(ctx context.Context, counts jobStreamCounts) error {
	if !s.lists.complete() {
		return nil
	}
	if !s.mayContinue(ctx) {
		return errStreamEnded
	}
	jobs := s.lists.sorted()
	for i := range jobs {
		if jobs[i].Error != nil && len(*jobs[i].Error) > maxSSEErrorLen {
			runes := []rune(*jobs[i].Error)
			if len(runes) > maxSSEErrorLen {
				truncated := string(runes[:maxSSEErrorLen]) + "…"
				jobs[i].Error = &truncated
			}
		}
	}
	payload := map[string]any{"jobs": jobs}
	if counts.pendingEnrichments != nil {
		payload["pending_enrichments"] = *counts.pendingEnrichments
	}
	if counts.unreadNotifications != nil {
		payload["unread_notifications"] = *counts.unreadNotifications
	}
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("SSE: encode jobs failed", "error", err)
		return nil
	}
	s.counts = counts.or(s.counts)
	return s.write("event: init\ndata: %s\n\n", data)
}

// StreamJobProgress streams the user's jobs, counters and enrichment progress
// via Server-Sent Events. After the first snapshot it sends the jobs again
// when a probe of jobStreamWatch finds them changed, and at a slower pace
// regardless of it.
//
// GET /api/v1/jobs/stream
func (h *Handler) StreamJobProgress(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	isAdmin := middleware.GetIsAdmin(r.Context())

	flusher, ok := w.(http.Flusher)
	if !ok {
		httputil.WriteError(w, http.StatusInternalServerError, "Error", "streaming not supported", r.URL.Path)
		return
	}

	// Limit concurrent SSE connections per user (prevents DoS via rapid reconnects)
	if !sseAcquire(userID) {
		httputil.WriteError(w, http.StatusTooManyRequests, "Too Many Requests",
			"too many SSE connections", r.URL.Path)
		return
	}
	defer sseRelease(userID)

	w.Header().Set("Content-Type", "text/event-stream")
	httpcache.Set(w.Header(), httpcache.NoCache)
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Enrichment progress arrives as events; without an event connection the
	// channel stays nil and the stream carries the job snapshots only.
	var progress chan *natsgo.Msg
	if h.EventConn != nil {
		progress = make(chan *natsgo.Msg, 32)
		sub, err := h.EventConn.Subscribe("skadia.enrichment.progress."+userID, func(msg *natsgo.Msg) {
			select {
			case progress <- msg:
			default:
				// Drop the message instead of blocking the subscription.
			}
		})
		if err != nil {
			// The jobs do not depend on the event connection.
			slog.Error("SSE NATS subscribe failed", "err", err)
		} else {
			defer func() {
				if err := sub.Unsubscribe(); err != nil {
					slog.Debug("SSE NATS unsubscribe failed", "error", err)
				}
			}()
		}
	}

	stream := &jobStream{
		h: h, w: w, flusher: flusher, userID: userID, isAdmin: isAdmin,
		session: middleware.GetSessionGeneration(r.Context()),
		lists:   activeJobLists{}, marks: database.JobMarks{},
	}
	changes := h.jobStreams.subscribe(h.DB, userID, isAdmin)
	defer h.jobStreams.unsubscribe(changes)

	// Without these marks the first probe reloads every list once more.
	var marks database.JobMarks
	if listed, err := h.DB.ListedJobMarks(r.Context(), []string{userID}, isAdmin, hiddenTaskKeys()); err != nil {
		warnUnlessCanceled(r.Context(), "SSE: job list probe failed", err)
	} else {
		marks = listed.For(userID, isAdmin)
	}
	if err := stream.sendSnapshot(r.Context(), marks); err != nil {
		return
	}

	timing := h.jobStreams.intervals()
	snapshotTicker := time.NewTicker(timing.snapshot)
	defer snapshotTicker.Stop()
	keepaliveTicker := time.NewTicker(timing.keepalive)
	defer keepaliveTicker.Stop()
	revalidateTicker := time.NewTicker(timing.revalidate)
	defer revalidateTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return

		case <-revalidateTicker.C:
			if !stream.mayContinue(r.Context()) {
				return
			}

		case msg := <-progress:
			var payload struct {
				ActivityID string `json:"activity_id"`
				Stage      string `json:"stage"`
				Status     string `json:"status"`
				Detail     string `json:"detail"`
				UserID     string `json:"user_id"`
			}
			if err := json.Unmarshal(msg.Data, &payload); err != nil {
				continue
			}
			// Defense-in-depth: subject is already user-scoped, but verify anyway
			if payload.UserID != userID {
				continue
			}
			data, _ := json.Marshal(payload)
			if err := stream.write("event: progress\ndata: %s\n\n", data); err != nil {
				return
			}

		case <-changes.ready:
			if err := stream.sendChanges(r.Context(), changes.take()); err != nil {
				return
			}

		case <-snapshotTicker.C:
			// The snapshot reads the counts itself; those waiting are older.
			changes.take()
			if err := stream.sendSnapshot(r.Context(), nil); err != nil {
				return
			}

		case <-keepaliveTicker.C:
			if err := stream.write(": keepalive\n\n"); err != nil {
				return
			}
		}
	}
}
