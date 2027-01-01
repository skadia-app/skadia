package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// jobStreamQueryCounter counts the statements of a pool by what the job
// stream uses them for.
type jobStreamQueryCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *jobStreamQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	kind := "other"
	switch sql := data.SQL; {
	case strings.Contains(sql, "hashtextextended"):
		kind = "probe"
	case strings.Contains(sql, "ROW_NUMBER() OVER"),
		strings.Contains(sql, "FROM garmin_import_jobs"),
		strings.Contains(sql, "FROM strava_import_jobs"),
		strings.Contains(sql, "FROM segment_recalculation_runs"):
		kind = "list"
	case strings.Contains(sql, "enrichment_status = 'pending'"), strings.Contains(sql, "NOT read"):
		kind = "count"
	case strings.Contains(sql, "is_active FROM users"):
		kind = "account"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[kind]++
	return ctx
}

func (*jobStreamQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *jobStreamQueryCounter) count(kind string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[kind]
}

// newJobStreamHandler returns a handler with its own pool and query counter,
// as one API process has them.
func newJobStreamHandler(t *testing.T) (*Handler, *jobStreamQueryCounter) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("parse test DSN: %v", err)
	}
	counter := &jobStreamQueryCounter{counts: map[string]int{}}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open traced pool: %v", err)
	}
	t.Cleanup(pool.Close)
	h := &Handler{DB: &database.DB{Pool: pool}}
	h.jobStreams.timing = &manualJobStreamTiming
	return h, counter
}

// manualJobStreamTiming never fires within a test: the test calls the probe
// itself, or shortens the one interval it is about.
var manualJobStreamTiming = jobStreamTiming{
	probe: time.Hour, countsEvery: 2, snapshot: time.Hour, keepalive: time.Hour, revalidate: time.Hour,
}

func probeJobStreams(h *Handler, withCounts bool) {
	h.jobStreams.probe(context.Background(), h.DB, withCounts)
}

type jobStreamEvent struct {
	Name string
	Data struct {
		Jobs                []database.BackgroundJob `json:"jobs"`
		PendingEnrichments  *int                     `json:"pending_enrichments"`
		UnreadNotifications *int                     `json:"unread_notifications"`
		ActivityID          string                   `json:"activity_id"`
	}
}

// jobStreamClient reads one open stream; events keeps everything received.
type jobStreamClient struct {
	t      *testing.T
	cancel context.CancelFunc
	events chan jobStreamEvent
	closed chan struct{}

	mu         sync.Mutex
	keepalives int
}

// openJobStream opens a stream, for the session of the given generation if there
// is one.
func openJobStream(t *testing.T, h *Handler, userID string, isAdmin bool, session ...int) *jobStreamClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), middleware.UserIDKey, userID)
		ctx = context.WithValue(ctx, middleware.IsAdminKey, isAdmin)
		if len(session) > 0 {
			ctx = context.WithValue(ctx, middleware.SessionGenerationKey, session[0])
		}
		h.StreamJobProgress(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("build stream request: %v", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		t.Fatalf("open stream: status %d", res.StatusCode)
	}
	c := &jobStreamClient{t: t, cancel: cancel, events: make(chan jobStreamEvent, 4096), closed: make(chan struct{})}
	go func() {
		defer close(c.closed)
		defer res.Body.Close()
		var event jobStreamEvent
		lines := bufio.NewScanner(res.Body)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			line := lines.Text()
			if strings.HasPrefix(line, ":") {
				c.mu.Lock()
				c.keepalives++
				c.mu.Unlock()
			} else if name, ok := strings.CutPrefix(line, "event: "); ok {
				event = jobStreamEvent{Name: name}
			} else if data, ok := strings.CutPrefix(line, "data: "); ok {
				if err := json.Unmarshal([]byte(data), &event.Data); err != nil {
					t.Errorf("decode stream event: %v", err)
					return
				}
				c.events <- event
			}
		}
	}()
	return c
}

// next returns the first event from now on that fulfils want.
func (c *jobStreamClient) next(what string, want func(jobStreamEvent) bool) jobStreamEvent {
	c.t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case event := <-c.events:
			if want(event) {
				return event
			}
		case <-c.closed:
			c.t.Fatalf("stream closed while waiting for %s", what)
		case <-timeout:
			c.t.Fatalf("no event with %s", what)
		}
	}
}

// jobTypes returns the job types of an event with their status.
func (e jobStreamEvent) jobTypes() map[string]string {
	types := map[string]string{}
	for _, job := range e.Data.Jobs {
		types[job.JobType] = job.Status
	}
	return types
}

// first returns the snapshot sent on connect.
func (c *jobStreamClient) first() jobStreamEvent {
	c.t.Helper()
	return c.next("the first snapshot", func(jobStreamEvent) bool { return true })
}

// mustBeQuiet fails if an event arrived that the test has not consumed.
func (c *jobStreamClient) mustBeQuiet(who string) {
	c.t.Helper()
	select {
	case event := <-c.events:
		c.t.Errorf("%s got an unexpected %s event with jobs %v", who, event.Name, event.jobTypes())
	default:
	}
}

func execStreamSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// seedStreamJob adds a running background job of the owner.
func seedStreamJob(t *testing.T, pool *pgxpool.Pool, owner, jobType string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO background_jobs (user_id, job_type, status, progress_total) VALUES ($1, $2, 'running', 10) RETURNING id`,
		owner, jobType).Scan(&id); err != nil {
		t.Fatalf("seed %s job: %v", jobType, err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, id); err != nil {
			t.Errorf("remove %s job: %v", jobType, err)
		}
	})
	return id
}

// seedImportAndSegmentJobs adds a running job to each of the three sources
// beside the background jobs.
func seedImportAndSegmentJobs(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()
	ctx := context.Background()
	for _, table := range []string{"garmin_import_jobs", "strava_import_jobs"} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO `+table+` (user_id, source_path, status, started_at) VALUES ($1, 'export.zip', 'running', NOW())`, userID); err != nil {
			t.Fatalf("seed %s: %v", table, err)
		}
	}
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{})
	activityID := insertObservationTestActivity(t, pool, userID, time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC))
	if _, err := pool.Exec(ctx, `
		WITH run AS (
			INSERT INTO segment_recalculation_runs
				(segment_id, actor_user_id, operation_key_hash, idempotency_key, generation, reason, total_activities, metadata)
			VALUES ($1::uuid, $2, $1::text, $1::text, 1, 'test', 1, '{"visibility": "user_visible"}') RETURNING id)
		INSERT INTO segment_recalculation_run_activities (run_id, activity_id, user_id) SELECT id, $3, $2 FROM run`,
		segmentID, userID, activityID); err != nil {
		t.Fatalf("seed segment recalculation: %v", err)
	}
}

func TestJobStreamAndJobListShowEverySource(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	seedStreamJob(t, pool, userID, "osm_import")
	seedImportAndSegmentJobs(t, pool, userID)
	want := map[string]string{
		"osm_import": "running", "garmin_import": "running", "strava_import": "running", "segment_recalculation": "running",
	}

	h, _ := newJobStreamHandler(t)
	event := openJobStream(t, h, userID, false).first()
	if event.Name != "init" || !maps.Equal(event.jobTypes(), want) {
		t.Errorf("stream sent %s %v, want init %v", event.Name, event.jobTypes(), want)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/active", nil)
	h.ListActiveJobs(rec, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID)))
	var list jobStreamEvent
	if err := json.Unmarshal(rec.Body.Bytes(), &list.Data); err != nil {
		t.Fatalf("decode job list: %v", err)
	}
	if !maps.Equal(list.jobTypes(), want) {
		t.Errorf("job list holds %v, want %v", list.jobTypes(), want)
	}
}

func TestIdleJobStreamsShareOneProbeAndReloadOnlyChangedLists(t *testing.T) {
	pool := testdb.Open(t)
	h, queries := newJobStreamHandler(t)
	const streams = 4
	var users []string
	var clients []*jobStreamClient
	for range streams {
		userID := insertTestUser(t, pool)
		client := openJobStream(t, h, userID, false)
		client.first()
		users, clients = append(users, userID), append(clients, client)
	}
	if got := queries.count("list"); got != 4*streams {
		t.Fatalf("connecting read %d lists, want %d", got, 4*streams)
	}
	probes, counts, accounts := queries.count("probe"), queries.count("count"), queries.count("account")

	for range 6 {
		probeJobStreams(h, false)
	}
	probeJobStreams(h, true)
	if got := queries.count("probe") - probes; got != 7 {
		t.Errorf("7 probes for %d streams took %d statements, want 7", streams, got)
	}
	if got := queries.count("count") - counts; got != 2*streams {
		t.Errorf("reading the counters for %d accounts took %d statements, want one bound count of each kind per account", streams, got)
	}

	// The event for this change is the first after the snapshot: the probes
	// before it neither reloaded nor sent anything.
	seedStreamJob(t, pool, users[0], "osm_import")
	probeJobStreams(h, false)
	event := clients[0].next("the new job", func(jobStreamEvent) bool { return true })
	if !maps.Equal(event.jobTypes(), map[string]string{"osm_import": "running"}) {
		t.Errorf("event after the change holds %v", event.jobTypes())
	}
	if got := queries.count("account") - accounts; got != 1 {
		t.Errorf("one event caused %d checks of an account, want 1", got)
	}
	if got := queries.count("list") - 4*streams; got != 1 {
		t.Errorf("one changed job list caused %d list reads, want 1", got)
	}
	for _, client := range clients[1:] {
		client.mustBeQuiet("an idle stream")
	}
}

func TestJobStreamsFollowJobsAcrossInstancesAndAccounts(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	owner, other, admin := insertTestUser(t, pool), insertTestUser(t, pool), insertTestUser(t, pool, WithIsAdmin(true))

	h1, _ := newJobStreamHandler(t)
	h2, _ := newJobStreamHandler(t)
	ownerStreams := []*jobStreamClient{openJobStream(t, h1, owner, false), openJobStream(t, h2, owner, false)}
	otherStreams := []*jobStreamClient{openJobStream(t, h1, other, false), openJobStream(t, h2, other, false)}
	adminStreams := []*jobStreamClient{openJobStream(t, h1, admin, true), openJobStream(t, h2, admin, true)}
	for _, client := range slices.Concat(ownerStreams, otherStreams, adminStreams) {
		client.first()
	}
	probeBoth := func() {
		probeJobStreams(h1, true)
		probeJobStreams(h2, true)
	}
	expect := func(streams []*jobStreamClient, what string, want func(job database.BackgroundJob) bool) {
		t.Helper()
		probeBoth()
		for _, client := range streams {
			client.next(what, func(e jobStreamEvent) bool { return slices.ContainsFunc(e.Data.Jobs, want) })
		}
	}
	is := func(id, status string) func(database.BackgroundJob) bool {
		return func(job database.BackgroundJob) bool { return job.ID == id && job.Status == status }
	}

	// The jobs are written straight to the table, as the ML service does.
	jobID := seedStreamJob(t, pool, owner, "photo_clip_embed")
	expect(ownerStreams, "the started job", is(jobID, "running"))
	execStreamSQL(t, pool, `UPDATE background_jobs SET progress_current = 4 WHERE id = $1`, jobID)
	expect(ownerStreams, "progress", func(job database.BackgroundJob) bool { return job.ID == jobID && job.ProgressCurrent == 4 })
	if err := db.CompleteBackgroundJob(ctx, jobID, false, ""); err != nil {
		t.Fatalf("complete job: %v", err)
	}
	expect(ownerStreams, "completion", is(jobID, "completed"))

	failed := seedStreamJob(t, pool, owner, "osm_import")
	expect(ownerStreams, "the job that will fail", is(failed, "running"))
	if err := db.FailBackgroundJob(ctx, failed); err != nil {
		t.Fatalf("fail job: %v", err)
	}
	expect(ownerStreams, "failure", is(failed, "failed"))
	cancelled := seedStreamJob(t, pool, owner, "rule_apply")
	expect(ownerStreams, "the job that will be cancelled", is(cancelled, "running"))
	execStreamSQL(t, pool, `UPDATE background_jobs SET status = 'cancelled', finished_at = NOW() WHERE id = $1`, cancelled)
	expect(ownerStreams, "cancellation", is(cancelled, "cancelled"))

	seedImportAndSegmentJobs(t, pool, owner)
	for _, jobType := range []string{"garmin_import", "strava_import", "segment_recalculation"} {
		probeBoth()
		for _, client := range ownerStreams {
			client.next(jobType, func(e jobStreamEvent) bool { return e.jobTypes()[jobType] == "running" })
		}
		execStreamSQL(t, pool, `UPDATE garmin_import_jobs SET completed_modules = completed_modules + 1 WHERE user_id = $1`, owner)
	}

	systemJob := seedStreamJob(t, pool, database.SystemJobUserID, "tile_build")
	expect(adminStreams, "the system job", is(systemJob, "running"))

	// All of that reached neither the other account nor, for the system job,
	// anybody but the administrator: the next event is their own job alone.
	for _, account := range []struct {
		id      string
		streams []*jobStreamClient
	}{{other, otherStreams}, {owner, ownerStreams}} {
		own := seedStreamJob(t, pool, account.id, "dem_import")
		probeBoth()
		for _, client := range account.streams {
			client.next("the own job", func(e jobStreamEvent) bool {
				for _, job := range e.Data.Jobs {
					if job.UserID != account.id {
						t.Errorf("stream of %s shows job %s of %s", account.id, job.JobType, job.UserID)
					}
				}
				if account.id == other && len(e.Data.Jobs) != 1 {
					t.Errorf("the other account was sent %v", e.jobTypes())
				}
				return slices.ContainsFunc(e.Data.Jobs, is(own, "running"))
			})
		}
	}
}

func TestJobStreamDropsFinishedJobsWhenTheirDisplayWindowEnds(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	kept := seedStreamJob(t, pool, userID, "osm_import")
	collapsed := seedStreamJob(t, pool, userID, "fusion_queue_compute")
	execStreamSQL(t, pool, `UPDATE background_jobs SET status = 'completed', finished_at = NOW() WHERE user_id = $1`, userID)
	h, _ := newJobStreamHandler(t)
	client := openJobStream(t, h, userID, false)
	if got := len(client.first().Data.Jobs); got != 2 {
		t.Fatalf("first snapshot has %d jobs, want 2", got)
	}

	execStreamSQL(t, pool, `UPDATE background_jobs SET finished_at = NOW() - INTERVAL '31 seconds' WHERE id = ANY($1::uuid[])`, []string{kept, collapsed})
	probeJobStreams(h, false)
	client.next("only the completion with the longer window", func(e jobStreamEvent) bool {
		return maps.Equal(e.jobTypes(), map[string]string{"osm_import": "completed"})
	})
	execStreamSQL(t, pool, `UPDATE background_jobs SET finished_at = NOW() - INTERVAL '6 minutes' WHERE id = $1`, kept)
	probeJobStreams(h, false)
	client.next("no job", func(e jobStreamEvent) bool { return len(e.Data.Jobs) == 0 })
}

func TestJobStreamKeepsBothCountersCurrent(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	h, queries := newJobStreamHandler(t)
	client := openJobStream(t, h, userID, false)
	counters := func(pending, unread int) func(jobStreamEvent) bool {
		return func(e jobStreamEvent) bool {
			return e.Data.PendingEnrichments != nil && *e.Data.PendingEnrichments == pending &&
				e.Data.UnreadNotifications != nil && *e.Data.UnreadNotifications == unread
		}
	}
	if event := client.first(); !counters(0, 0)(event) {
		t.Fatalf("first snapshot has no zero counters: %+v", event.Data)
	}
	lists := queries.count("list")

	execStreamSQL(t, pool, `INSERT INTO notifications (user_id, category, title) VALUES ($1, 'test', 'Example')`, userID)
	probeJobStreams(h, true)
	client.next("the unread notification", counters(0, 1))
	execStreamSQL(t, pool, `INSERT INTO activities (user_id, sport_type, started_at, enrichment_status) VALUES ($1, 'cycling', NOW(), 'pending')`, userID)
	probeJobStreams(h, true)
	client.next("the pending enrichment", counters(1, 1))
	execStreamSQL(t, pool, `UPDATE notifications SET read = true WHERE user_id = $1`, userID)
	execStreamSQL(t, pool, `UPDATE activities SET enrichment_status = 'complete' WHERE user_id = $1`, userID)
	probeJobStreams(h, true)
	client.next("both counters back at zero", counters(0, 0))
	if got := queries.count("list") - lists; got != 0 {
		t.Errorf("changed counters caused %d list reads, want none", got)
	}
}

// unavailableEvents is an event connection that can no longer subscribe.
type unavailableEvents struct{}

func (unavailableEvents) IsConnected() bool { return false }

func (unavailableEvents) Subscribe(string, natsgo.MsgHandler) (*natsgo.Subscription, error) {
	return nil, natsgo.ErrConnectionClosed
}

// silentEvents accepts subscriptions and never delivers anything.
type silentEvents struct{}

func (silentEvents) IsConnected() bool { return true }

func (silentEvents) Subscribe(string, natsgo.MsgHandler) (*natsgo.Subscription, error) {
	return &natsgo.Subscription{}, nil
}

// recordedEvents hands out the subscribed handler, so that a test can deliver.
type recordedEvents struct{ handlers chan natsgo.MsgHandler }

func (recordedEvents) IsConnected() bool { return true }

func (e recordedEvents) Subscribe(_ string, handler natsgo.MsgHandler) (*natsgo.Subscription, error) {
	e.handlers <- handler
	return &natsgo.Subscription{}, nil
}

func TestJobStreamForwardsEnrichmentProgressOfItsUser(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	h, _ := newJobStreamHandler(t)
	events := recordedEvents{handlers: make(chan natsgo.MsgHandler, 1)}
	h.EventConn = events
	client := openJobStream(t, h, userID, false)
	client.first()
	deliver := <-events.handlers
	deliver(&natsgo.Msg{Data: []byte(`{"activity_id": "foreign", "stage": "weather", "status": "done", "user_id": "someone-else"}`)})
	deliver(&natsgo.Msg{Data: []byte(`{"activity_id": "own", "stage": "weather", "status": "done", "user_id": "` + userID + `"}`)})
	if got := client.next("a progress event", func(jobStreamEvent) bool { return true }); got.Name != "progress" || got.Data.ActivityID != "own" {
		t.Errorf("got %s for activity %q, want the user's own progress", got.Name, got.Data.ActivityID)
	}
}

func TestJobStreamFindsJobsWithoutEvents(t *testing.T) {
	pool := testdb.Open(t)
	for name, events := range map[string]event.EventConn{
		"no event connection": nil, "subscription fails": unavailableEvents{}, "events are lost": silentEvents{},
	} {
		t.Run(name, func(t *testing.T) {
			userID := insertTestUser(t, pool)
			h, _ := newJobStreamHandler(t)
			timing := manualJobStreamTiming
			timing.probe = 20 * time.Millisecond
			h.jobStreams.timing = &timing
			h.EventConn = events
			client := openJobStream(t, h, userID, false)
			client.first()
			jobID := seedStreamJob(t, pool, userID, "osm_import")
			client.next("the new job", func(e jobStreamEvent) bool { return e.jobTypes()["osm_import"] == "running" })
			execStreamSQL(t, pool, `UPDATE background_jobs SET status = 'failed', finished_at = NOW() WHERE id = $1`, jobID)
			client.next("its end", func(e jobStreamEvent) bool { return e.jobTypes()["osm_import"] == "failed" })
		})
	}
}

// Even if the probes report nothing, a stream catches up within its snapshot
// interval, and a new connection starts with the current state.
func TestJobStreamSnapshotsHealAMissedChange(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	h, _ := newJobStreamHandler(t)
	timing := manualJobStreamTiming
	timing.snapshot = 50 * time.Millisecond
	h.jobStreams.timing = &timing
	client := openJobStream(t, h, userID, false)
	client.first()
	seedStreamJob(t, pool, userID, "osm_import")
	client.next("the missed job", func(e jobStreamEvent) bool {
		return e.jobTypes()["osm_import"] == "running" && e.Data.PendingEnrichments != nil && e.Data.UnreadNotifications != nil
	})
	client.cancel()
	<-client.closed

	// The reconnect reaches another instance.
	h, _ = newJobStreamHandler(t)
	event := openJobStream(t, h, userID, false).first()
	if event.jobTypes()["osm_import"] != "running" || event.Data.PendingEnrichments == nil || event.Data.UnreadNotifications == nil {
		t.Errorf("snapshot after the reconnect is incomplete: %+v", event.Data)
	}
}

// A job that appears for a snapshot and is gone again before the next probe
// leaves the rows as the last probe saw them. The stream must notice anyway.
func TestJobStreamForgetsMarksThatDoNotMatchItsLists(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	h, _ := newJobStreamHandler(t)
	stream := &jobStream{h: h, userID: userID, lists: activeJobLists{}, marks: database.JobMarks{}}
	marks := func() database.JobMarks {
		listed, err := h.DB.ListedJobMarks(t.Context(), []string{userID}, false, nil)
		if err != nil {
			t.Fatalf("ListedJobMarks: %v", err)
		}
		return listed.For(userID, false)
	}
	stream.load(t.Context(), database.JobSources, marks())
	stream.load(t.Context(), database.JobSources, nil)
	if len(stream.marks) != len(database.JobSources) {
		t.Errorf("marks after an unchanged snapshot = %v, want all kept", stream.marks)
	}

	jobID := seedStreamJob(t, pool, userID, "osm_import")
	stream.load(t.Context(), database.JobSources, nil)
	execStreamSQL(t, pool, `DELETE FROM background_jobs WHERE id = $1`, jobID)
	if known, ok := stream.marks[database.JobSourceBackground]; ok {
		t.Errorf("mark %q stayed although the list has changed; the rows have the mark %q again",
			known, marks()[database.JobSourceBackground])
	}
	if len(stream.marks) != len(database.JobSources)-1 {
		t.Errorf("marks = %v, want those of the unchanged lists kept", stream.marks)
	}
}

func TestJobStreamWatchSurvivesAPanickingProbe(t *testing.T) {
	var w jobStreamWatch
	w.streams = map[*jobStreamSubscription]struct{}{
		{userID: "00000000-0000-4000-8000-000000000364"}: {},
	}
	w.probeSafely(t.Context(), nil, false) // no database: the probe panics
}

func TestJobStreamWatchRunsOnlyWhileStreamsAreOpen(t *testing.T) {
	pool := testdb.Open(t)
	h, queries := newJobStreamHandler(t)
	timing := manualJobStreamTiming
	timing.probe = 10 * time.Millisecond
	h.jobStreams.timing = &timing
	clients := []*jobStreamClient{
		openJobStream(t, h, insertTestUser(t, pool), false), openJobStream(t, h, insertTestUser(t, pool), false),
	}
	running := func() bool {
		h.jobStreams.mu.Lock()
		defer h.jobStreams.mu.Unlock()
		return h.jobStreams.stop != nil
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not happen", what)
			}
		}
	}
	clients[0].cancel()
	eventually("closing one stream", func() bool {
		h.jobStreams.mu.Lock()
		defer h.jobStreams.mu.Unlock()
		return len(h.jobStreams.streams) == 1
	})
	seen := queries.count("probe")
	eventually("probing for the open stream", func() bool { return queries.count("probe") > seen+2 })
	clients[1].cancel()
	eventually("stopping the watch", func() bool { return !running() })

	// A later stream starts it again.
	clients = append(clients, openJobStream(t, h, insertTestUser(t, pool), false))
	seen = queries.count("probe")
	eventually("probing after the restart", func() bool { return queries.count("probe") > seen+2 })
	clients[2].cancel()
	eventually("stopping the watch again", func() bool { return !running() })
}

func TestJobStreamKeepsAliveAndClosesForDeactivatedAccount(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	h, _ := newJobStreamHandler(t)
	timing := manualJobStreamTiming
	timing.keepalive, timing.revalidate = 10*time.Millisecond, 20*time.Millisecond
	h.jobStreams.timing = &timing
	client := openJobStream(t, h, userID, false)
	client.first()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		client.mu.Lock()
		keepalives := client.keepalives
		client.mu.Unlock()
		if keepalives > 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no keepalives")
		}
	}
	execStreamSQL(t, pool, `UPDATE users SET is_active = false WHERE id = $1`, userID)
	select {
	case <-client.closed:
	case <-time.After(20 * time.Second):
		t.Fatal("stream stayed open for a deactivated account")
	}
}

func TestJobStreamClosesWithItsSession(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	h, _ := newJobStreamHandler(t)
	client, withoutSession := openJobStream(t, h, userID, false, 0), openJobStream(t, h, userID, false)
	client.first()
	withoutSession.first()
	execStreamSQL(t, pool, `UPDATE users SET session_generation = 1 WHERE id = $1`, userID)
	seedStreamJob(t, pool, userID, "osm_import")
	probeJobStreams(h, false)
	withoutSession.next("the new job", func(e jobStreamEvent) bool { return e.jobTypes()["osm_import"] != "" })
	select {
	case <-client.closed:
	case <-time.After(20 * time.Second):
		t.Fatal("stream stayed open after its session")
	}
	client.mustBeQuiet("the ended session")
}

func TestJobStreamSubscriptionKeepsUntakenCounts(t *testing.T) {
	sub := &jobStreamSubscription{ready: make(chan struct{}, 1)}
	sub.deliver(jobStreamProbe{marks: database.JobMarks{database.JobSourceBackground: "a"}, counts: jobStreamCounts{unreadNotifications: new(3)}})
	sub.deliver(jobStreamProbe{marks: database.JobMarks{database.JobSourceBackground: "b"}})
	got := sub.take()
	if got.marks[database.JobSourceBackground] != "b" || got.counts.unreadNotifications == nil || *got.counts.unreadNotifications != 3 {
		t.Errorf("took %+v, want the new marks with the untaken count", got)
	}
	if again := sub.take(); again.counts.unreadNotifications != nil {
		t.Error("counts were handed out twice")
	}
}
