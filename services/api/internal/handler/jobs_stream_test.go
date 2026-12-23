package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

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

func openJobStream(t *testing.T, h *Handler, userID string, isAdmin bool) *jobStreamClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), middleware.UserIDKey, userID)
		ctx = context.WithValue(ctx, middleware.IsAdminKey, isAdmin)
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
	if _, err := pool.Exec(ctx, `
		INSERT INTO segment_recalculation_runs
			(segment_id, actor_user_id, operation_key_hash, idempotency_key, generation, reason, metadata)
		VALUES ($1::uuid, $2, $1::text, $1::text, 1, 'test', '{"visibility": "user_visible"}')`, segmentID, userID); err != nil {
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

	h := newTestHandler(t, pool)
	event := openJobStream(t, h, userID, false).next("the first snapshot", func(jobStreamEvent) bool { return true })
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
