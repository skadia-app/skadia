package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/backfill"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// newActivityBackfillEnv is the environment of the takeover tests with a
// handler whose connections are bound to accounts.
func newActivityBackfillEnv(t *testing.T) *resumeTestEnv {
	t.Helper()
	env := newResumeTestEnv(t)
	pool, sw := strict.Open(t)
	env.h.DB = &database.DB{Pool: pool, Accounts: sw}
	return env
}

func waitForLocalJobs(t *testing.T, e *tasks.Engine) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); e.LocalJobCount() > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d local jobs still running", e.LocalJobCount())
		}
	}
}

// Beside a running map data job both backfills are accepted and wait. When
// the process shuts down meanwhile, the row stays for the next one, with the
// options of the run.
func TestActivityBackfillsAreAcceptedBesideAMapDataJob(t *testing.T) {
	for kind, start := range map[string]func(*Handler, http.ResponseWriter, *http.Request){
		backfill.ActivityEnrichmentsJobType: (*Handler).AdminBackfillActivityEnrichments,
		backfill.ActivityCountriesJobType:   (*Handler).AdminBackfillActivityCountries,
	} {
		t.Run(kind, func(t *testing.T) {
			env := newActivityBackfillEnv(t)
			e := startResumeEngine(t, env)
			if _, err := env.pool.Exec(t.Context(), `
				INSERT INTO background_jobs (user_id, job_type, status, resource_class)
				VALUES ($1, 'wait_test_job', 'running', $2)`, env.userID, database.ResourceClassGeodata); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(dbaccount.Administration(t.Context(), true, true), http.MethodPost, "/?force=true", nil)
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, env.userID))
			rec := httptest.NewRecorder()
			start(env.h, rec, req)

			var reply struct {
				Status  string `json:"status"`
				JobID   string `json:"job_id"`
				Waiting bool   `json:"waiting_for_map_data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
				t.Fatalf("reply %q: %v", rec.Body, err)
			}
			if rec.Code != http.StatusAccepted || reply.Status != "started" || !reply.Waiting {
				t.Fatalf("status %d, reply %s, want an accepted job that waits", rec.Code, rec.Body)
			}

			state := func() backfill.JobState {
				var raw []byte
				if err := env.pool.QueryRow(t.Context(), `SELECT metadata FROM background_jobs WHERE id = $1`, reply.JobID).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				s, err := backfill.ReadJobState(raw)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			for deadline := time.Now().Add(15 * time.Second); !state().WaitingForMapData; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the job does not wait")
				}
			}
			e.BeginShutdown(context.Background())
			waitForLocalJobs(t, e)
			if status, errText, _, _ := env.jobState(t, reply.JobID); status != "running" {
				t.Fatalf("status %s (error %q) after the shutdown, want running", status, errText)
			}
			if s := state(); s.Force == nil || !*s.Force || !s.WaitingForMapData {
				t.Fatalf("state %+v, want the options and the mark", s)
			}
		})
	}
}

// A backfill whose process ended while it waited goes on in another process,
// also when the map data job took longer than the limit for takeovers.
func TestWaitingActivityBackfillsAreTakenOver(t *testing.T) {
	for _, kind := range []string{backfill.ActivityEnrichmentsJobType, backfill.ActivityCountriesJobType} {
		t.Run(kind, func(t *testing.T) {
			env := newActivityBackfillEnv(t)
			seedMapData(t, env.pool)
			insertMapDataArea(t, env.pool, recomputeBoxP)
			e := startResumeEngine(t, env)
			jobID, _ := env.insertRunningJob(t, kind)
			if _, err := env.pool.Exec(t.Context(), `
				UPDATE background_jobs
				   SET worker_id = $2, started_at = now() - interval '10 hours',
				       metadata = '{"force": false, "waiting_for_map_data": true}'
				 WHERE id = $1`, jobID, "test-dead-"+uuid.NewString()[:8]); err != nil {
				t.Fatal(err)
			}
			e.ReapOnce(t.Context())
			waitForLocalJobs(t, e)
			status, errText, worker, _ := env.jobState(t, jobID)
			if status != "completed" || worker == nil || *worker != e.WorkerID() {
				t.Fatalf("status %s (error %q), worker %v, want completed by %s", status, errText, worker, e.WorkerID())
			}
		})
	}
}

// startBackfillRequest calls a start route as an admin.
func startBackfillRequest(t *testing.T, env *resumeTestEnv, kind, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(dbaccount.Administration(t.Context(), true, true), http.MethodPost, "/"+query, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, env.userID))
	rec := httptest.NewRecorder()
	if kind == backfill.ActivityCountriesJobType {
		env.h.AdminBackfillActivityCountries(rec, req)
	} else {
		env.h.AdminBackfillActivityEnrichments(rec, req)
	}
	return rec
}

// A process that does not read the installed routing tiles would compute
// other results: it neither takes an enrichment run over nor starts one, also
// beside a map data job. The countries need no tiles.
func TestActivityBackfillNeedsTheInstalledRoutingTiles(t *testing.T) {
	env := newActivityBackfillEnv(t)
	seedMapData(t, env.pool)
	insertMapDataArea(t, env.pool, recomputeBoxP)
	e := startResumeEngine(t, env)
	insertRoutingTile(t, env.pool)
	stale := func(kind string) string {
		jobID, _ := env.insertRunningJob(t, kind)
		if _, err := env.pool.Exec(t.Context(), `UPDATE background_jobs SET worker_id = $2, metadata = '{"force": false}' WHERE id = $1`,
			jobID, "test-dead-"+uuid.NewString()[:8]); err != nil {
			t.Fatal(err)
		}
		return jobID
	}

	if rec := startBackfillRequest(t, env, backfill.ActivityEnrichmentsJobType, ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "feature_unavailable") {
		t.Fatalf("start without the tiles = %d %s", rec.Code, rec.Body)
	}
	if rec := startBackfillRequest(t, env, backfill.ActivityEnrichmentsJobType, "?dry_run=true"); rec.Code != http.StatusOK {
		t.Fatalf("dry run = %d %s", rec.Code, rec.Body)
	}
	enrichments, countries := stale(backfill.ActivityEnrichmentsJobType), stale(backfill.ActivityCountriesJobType)
	e.ReapOnce(t.Context())
	waitForLocalJobs(t, e)
	if status, _, worker, _ := env.jobState(t, countries); status != "completed" || worker == nil || *worker != e.WorkerID() {
		t.Fatalf("countries: %s by %v", status, worker)
	}
	if status, _, worker, _ := env.jobState(t, enrichments); status != "running" || worker == nil || *worker == e.WorkerID() {
		t.Fatalf("enrichments: %s by %v, want the row left for another process", status, worker)
	}

	// The same process once it reads the tiles.
	env.h.GraphManager = activeGraph(t)
	e.ReapOnce(t.Context())
	waitForLocalJobs(t, e)
	if status, errText, worker, _ := env.jobState(t, enrichments); status != "completed" || worker == nil || *worker != e.WorkerID() {
		t.Fatalf("enrichments with the tiles: %s (%s) by %v", status, errText, worker)
	}
}

// Without any map data a run would replace stored results with empty ones.
// Countries without force also come from the stored country codes.
func TestActivityBackfillStartWithoutMapData(t *testing.T) {
	env := newActivityBackfillEnv(t)
	e := startResumeEngine(t, env)
	if areas, err := env.h.areasWithMapData(t.Context()); err != nil || len(areas) != 0 {
		t.Fatalf("the test database has map data of its own: %v %v", areas, err)
	}
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	for _, tc := range []struct {
		kind, query string
		rows        bool // the server still counts as one with map data
		want        int
	}{
		{backfill.ActivityEnrichmentsJobType, "", false, http.StatusServiceUnavailable},
		{backfill.ActivityCountriesJobType, "?force=true", false, http.StatusServiceUnavailable},
		{backfill.ActivityCountriesJobType, "", false, http.StatusAccepted},
		{backfill.ActivityEnrichmentsJobType, "", true, http.StatusServiceUnavailable},
	} {
		if tc.rows {
			seedMapData(t, env.pool)
		}
		if rec := startBackfillRequest(t, env, tc.kind, tc.query); rec.Code != tc.want {
			t.Errorf("%s%s = %d %s, want %d", tc.kind, tc.query, rec.Code, rec.Body, tc.want)
		}
	}
	waitForLocalJobs(t, e)
	var rows int
	if err := env.pool.QueryRow(t.Context(), `SELECT count(*) FROM background_jobs WHERE user_id = $1`, env.userID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("job rows = %d (%v), want only that of the accepted run", rows, err)
	}
}

func insertRoutingTile(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	const tile = `kind = 'routing_tile' AND cell = '-89_-178'`
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM geo_artifacts WHERE `+tile) })
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO geo_artifacts (kind, cell, state, origin) VALUES ('routing_tile', '-89_-178', 'present', 'build')`); err != nil {
		t.Fatal(err)
	}
}

func TestActivityBackfillTakeoverLimit(t *testing.T) {
	now := time.Now()
	old := now.Add(-maxResumableJobAge - time.Minute)
	at := func(ts time.Time) string { return ts.UTC().Format(time.RFC3339Nano) }
	for name, tc := range map[string]struct {
		started  time.Time
		metadata string
		want     bool
	}{
		"new":                          {now, `{"force": false}`, true},
		"without its options":          {now, ``, false},
		"options missing":              {now, `{"processed": 3}`, false},
		"unreadable":                   {now, `[]`, false},
		"old":                          {old, `{"force": true}`, false},
		"old, still waiting":           {old, `{"force": true, "waiting_for_map_data": true}`, true},
		"old, worked since the wait":   {old, `{"force": true, "work_started_at": "` + at(now.Add(-time.Hour)) + `"}`, true},
		"old, worked beyond the limit": {old.Add(-time.Hour), `{"force": true, "work_started_at": "` + at(old) + `"}`, false},
	} {
		for _, kind := range []string{backfill.ActivityEnrichmentsJobType, backfill.ActivityCountriesJobType} {
			job := tasks.LegacyJob{JobType: kind, StartedAt: tc.started, Metadata: []byte(tc.metadata)}
			if got := (&Handler{}).IsResumableJob(job); got != tc.want {
				t.Errorf("%s, %s: IsResumableJob = %v, want %v", kind, name, got, tc.want)
			}
		}
	}
}
