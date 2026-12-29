package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func insertGPSActivityWithTrack(t *testing.T, db *database.DB, userID string, startedAt, endedAt time.Time, latBase, lngBase float64) string {
	t.Helper()
	return insertGPSActivityWithPoints(t, db, userID, startedAt, endedAt, fusionTestTrack(startedAt, latBase, lngBase))
}

// insertPartialRecording covers only the first half of the route of
// insertGPSActivityWithTrack: a candidate that is not grouped on its own.
func insertPartialRecording(t *testing.T, db *database.DB, userID string, startedAt, endedAt time.Time, latBase, lngBase float64) string {
	t.Helper()
	track := fusionTestTrack(startedAt, latBase, lngBase)
	return insertGPSActivityWithPoints(t, db, userID, startedAt, endedAt, track[:len(track)/2])
}

func insertGPSActivityWithPoints(t *testing.T, db *database.DB, userID string, startedAt, endedAt time.Time, points []model.StreamPoint) string {
	t.Helper()
	ctx := context.Background()
	actID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, has_gps, distance_m)
		 VALUES ($1, $2, 'cycling', $3, $4, TRUE, 5000)`,
		actID, userID, startedAt, endedAt,
	); err != nil {
		t.Fatalf("insert GPS activity: %v", err)
	}
	if err := db.InsertStreams(ctx, actID, points); err != nil {
		t.Fatalf("insert GPS streams: %v", err)
	}
	return actID
}

func cleanupUserJobsAndNotifs(t *testing.T, db *database.DB, userID string) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, userID)
	})
}

func countUserRows(t *testing.T, db *database.DB, table, userID string) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE user_id = $1", userID).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// waitForFusionJobEnd waits until no comparison of the user is running.
func waitForFusionJobEnd(t *testing.T, db *database.DB, userID string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		running, err := db.HasRunningJob(context.Background(), userID, "fusion_queue_compute")
		if err != nil {
			t.Fatal(err)
		}
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the job did not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFusionQueue_EmptyAndSingleActivityDoNotCreateJobOrNotification(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)

	h := &Handler{DB: db, FusionQueueDebounce: -1}

	// 1. Brand-new empty user calling GET /recording-groups and GET /fusion-queue.
	for _, path := range []string{"/api/v1/recording-groups", "/api/v1/fusion-queue"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		if path == "/api/v1/recording-groups" {
			h.GetRecordingGroups(rr, req)
		} else {
			h.GetFusionQueue(rr, req)
		}
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", path, rr.Code, rr.Body.String())
		}
		if path == "/api/v1/fusion-queue" {
			var resp fusionQueueResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode fusion-queue response: %v", err)
			}
			if resp.Computing {
				t.Fatal("empty user GET /fusion-queue computing = true, want false")
			}
		}
	}

	if jobs := countUserRows(t, db, "background_jobs", userID); jobs != 0 {
		t.Fatalf("empty user background_jobs = %d, want 0", jobs)
	}
	if notifs := countUserRows(t, db, "notifications", userID); notifs != 0 {
		t.Fatalf("empty user notifications = %d, want 0", notifs)
	}

	// 2. Single GPS activity: cache is stale after INSERT, but fast-path must sync
	// fusion_computed_seq without creating a background job or notification.
	base := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
	insertGPSActivityWithTrack(t, db, userID, base, base.Add(30*time.Minute), 47.0, 11.0)

	stateBefore, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState before: %v", err)
	}
	if !stateBefore.Stale {
		t.Fatal("expected cache stale after 1st activity insert")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/recording-groups", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.GetRecordingGroups(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /recording-groups status = %d", rr.Code)
	}

	stateAfter, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState after: %v", err)
	}
	if stateAfter.Stale {
		t.Fatalf("single-activity cache still stale (inv=%d, comp=%d), want synced via fast-path",
			stateAfter.InvalidationSeq, stateAfter.ComputedSeq)
	}
	if jobs := countUserRows(t, db, "background_jobs", userID); jobs != 0 {
		t.Fatalf("single-activity background_jobs = %d, want 0", jobs)
	}
	if notifs := countUserRows(t, db, "notifications", userID); notifs != 0 {
		t.Fatalf("single-activity notifications = %d, want 0", notifs)
	}
}

func TestFusionQueue_RecordingGroupsDefersDuringDebounceWindow(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)

	base := time.Date(2026, 6, 3, 9, 0, 0, 0, time.UTC)
	insertGPSActivityWithTrack(t, db, userID, base, base.Add(30*time.Minute), 47.0, 11.0)
	insertGPSActivityWithTrack(t, db, userID, base.Add(2*time.Hour), base.Add(3*time.Hour), 47.5, 11.5)

	h := &Handler{DB: db, FusionQueueDebounce: 5 * time.Minute}
	t.Cleanup(func() { h.StopPendingTimers() })

	// Both group lists defer when fusion_invalidated_at is fresh.
	for path, read := range map[string]http.HandlerFunc{
		"/api/v1/recording-groups":          h.GetRecordingGroups,
		"/api/v1/recording-groups/overview": h.GetRecordingGroupOverview,
	} {
		h.cancelPendingFusionQueueTimer(userID)
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		read(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", path, rr.Code)
		}
		h.fusionQueueMu.Lock()
		armed := h.fusionQueueTimers[userID] != nil
		h.fusionQueueMu.Unlock()
		if !armed {
			t.Errorf("GET %s did not schedule the deferred comparison", path)
		}
		if path == "/api/v1/recording-groups/overview" {
			var page database.RecordingGroupPage
			if err := json.Unmarshal(rr.Body.Bytes(), &page); err != nil || page.Total != 0 || page.Groups == nil || len(page.Groups) != 0 {
				t.Fatalf("unexpected empty overview: %s, %v", rr.Body, err)
			}
		}
	}
	if jobs := countUserRows(t, db, "background_jobs", userID); jobs != 0 {
		t.Fatalf("background_jobs during debounce window = %d, want 0", jobs)
	}

	// Verify state is still stale (waiting for debounce to elapse).
	state, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState: %v", err)
	}
	if !state.Stale {
		t.Fatal("expected cache to remain stale while deferred")
	}
}

func TestGetFusionQueue_TriggerParameter(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}

	for _, tc := range []struct {
		name, query string
		cases       bool
		wantStart   bool
	}{
		{"without the parameter", "?limit=100", false, true},
		{"debounced", "?limit=100&trigger=debounced", false, false},
		{"unknown value", "?limit=100&trigger=later", false, true},
		{"case count", "?limit=0", true, true},
		{"debounced case count", "?limit=0&trigger=debounced", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := insertTestUser(t, pool)
			cleanupUserJobsAndNotifs(t, db, userID)
			base := time.Date(2026, 6, 3, 9, 0, 0, 0, time.UTC)
			insertGPSActivityWithTrack(t, db, userID, base, base.Add(30*time.Minute), 47.0, 11.0)
			insertGPSActivityWithTrack(t, db, userID, base.Add(2*time.Hour), base.Add(3*time.Hour), 47.5, 11.5)

			h := &Handler{DB: db, FusionQueueDebounce: 5 * time.Minute}
			t.Cleanup(h.StopPendingTimers)

			path, read := "/api/v1/fusion-queue", h.GetFusionQueue
			if tc.cases {
				path, read = path+"/cases", h.GetFusionCases
			}
			req := httptest.NewRequest(http.MethodGet, path+tc.query, nil)
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
			rr := httptest.NewRecorder()
			read(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
			}
			var resp struct {
				Computing *bool                 `json:"computing"`
				Cases     []database.FusionCase `json:"cases"`
				Total     *int                  `json:"total"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.Computing == nil || *resp.Computing != tc.wantStart {
				t.Errorf("want computing = %v, got %s", tc.wantStart, rr.Body)
			}
			if tc.cases && (resp.Total == nil || *resp.Total != 0 || resp.Cases == nil || len(resp.Cases) != 0) {
				t.Errorf("unexpected count response: %s", rr.Body)
			}
			wantJobs := 0
			if tc.wantStart {
				wantJobs = 1
			}
			if jobs := countUserRows(t, db, "background_jobs", userID); jobs != wantJobs {
				t.Errorf("background_jobs = %d, want %d", jobs, wantJobs)
			}
			h.fusionQueueMu.Lock()
			armed := h.fusionQueueTimers[userID] != nil
			h.fusionQueueMu.Unlock()
			if armed == tc.wantStart {
				t.Errorf("deferred run armed = %v, want %v", armed, !tc.wantStart)
			}

			waitForFusionJobEnd(t, db, userID)
		})
	}
}

func TestFusionQueue_BurstOfFiveInsertsCoalescesIntoSingleJob(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)

	// Use a debounce window well above single-insert TimescaleDB/CI latency so the
	// 5-insert burst reliably stays inside the trailing window before the timer fires.
	h := &Handler{DB: db, FusionQueueDebounce: 500 * time.Millisecond}
	t.Cleanup(func() { h.StopPendingTimers() })

	base := time.Date(2026, 6, 8, 8, 0, 0, 0, time.UTC)
	for i := range 5 {
		start := base.Add(time.Duration(i*3) * time.Hour)
		insertGPSActivityWithTrack(t, db, userID, start, start.Add(20*time.Minute), 47.0+float64(i)*0.1, 11.0+float64(i)*0.1)
		// Mirror importer.PostProcess (which invalidates after InsertStreams commits)
		// so stream-copy latency does not eat into the trailing debounce window.
		if err := db.InvalidateFusionCache(ctx, userID); err != nil {
			t.Fatalf("InvalidateFusionCache(%d): %v", i, err)
		}
		h.MaybeTriggerFusionQueueCompute(ctx, userID)
		if i < 4 {
			time.Sleep(15 * time.Millisecond)
		}
	}

	// Wait for the single debounced timer + background compute to complete.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		state, err := db.GetFusionCacheState(ctx, userID)
		if err != nil {
			t.Fatalf("GetFusionCacheState: %v", err)
		}
		if !state.Stale {
			var running int
			if err := db.Pool.QueryRow(ctx,
				`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND status = 'running'`,
				userID,
			).Scan(&running); err == nil && running == 0 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	state, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("final GetFusionCacheState: %v", err)
	}
	if state.Stale {
		t.Fatalf("cache still stale after debounced burst (inv=%d, comp=%d)", state.InvalidationSeq, state.ComputedSeq)
	}
	if jobs := countUserRows(t, db, "background_jobs", userID); jobs != 1 {
		t.Fatalf("background_jobs created for 5-insert burst = %d, want exactly 1", jobs)
	}
}

func TestRunFusionQueueCompute_NotifiesOnlyOnNewCandidates(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)

	h := &Handler{DB: db, FusionQueueDebounce: -1}
	base := time.Date(2026, 6, 4, 10, 0, 0, 0, time.UTC)

	// 1. Two non-overlapping activities far apart → 0 candidates, 0 notifications.
	insertGPSActivityWithTrack(t, db, userID, base, base.Add(16*time.Minute), 47.0, 11.0)
	insertGPSActivityWithTrack(t, db, userID, base.Add(3*time.Hour), base.Add(4*time.Hour), 47.0, 11.0)

	runFusionJob(t, h, userID)

	if notifs := countUserRows(t, db, "notifications", userID); notifs != 0 {
		t.Fatalf("notifications after 0-candidate run = %d, want 0", notifs)
	}

	// 2. Add a partial recording of the first ride → 1 candidate, 1 fusion notification.
	insertPartialRecording(t, db, userID, base.Add(time.Minute), base.Add(16*time.Minute), 47.0, 11.0)

	runFusionJob(t, h, userID)

	notifs, err := db.ListNotifications(ctx, userID, 10)
	if err != nil {
		t.Fatalf("ListNotifications: %v", err)
	}
	if len(notifs) != 1 {
		t.Fatalf("notifications after new candidate = %d, want 1 (%+v)", len(notifs), notifs)
	}
	if notifs[0].Category != "fusion" {
		t.Errorf("notification category = %q, want fusion", notifs[0].Category)
	}
	if gotKey, _ := notifs[0].Data["key"].(string); gotKey != "notifications.fusion.candidatesFound" {
		t.Errorf("notification key = %q, want notifications.fusion.candidatesFound", gotKey)
	}

	// 3. Re-running with no new candidates must not emit a duplicate notification.
	if err := db.InvalidateFusionCache(ctx, userID); err != nil {
		t.Fatalf("InvalidateFusionCache: %v", err)
	}
	runFusionJob(t, h, userID)

	if total := countUserRows(t, db, "notifications", userID); total != 1 {
		t.Fatalf("notifications after repeat recompute = %d, want still 1", total)
	}

	// 4. A second full recording is grouped with the first one. Only its pair
	// with the partial recording is left to decide.
	insertGPSActivityWithTrack(t, db, userID, base, base.Add(16*time.Minute), 47.0, 11.0)
	runFusionJob(t, h, userID)
	if got := fusionAnnouncements(t, db, userID); !slices.Equal(got, []string{"1", "1"}) {
		t.Fatalf("announced candidates = %v, want [1 1]", got)
	}
}

func TestRunFusionQueueCompute_CancelledUsesDetachedCompletion(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)

	base := time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)
	insertGPSActivityWithTrack(t, db, userID, base, base.Add(30*time.Minute), 47.0, 11.0)
	insertGPSActivityWithTrack(t, db, userID, base.Add(time.Minute), base.Add(30*time.Minute), 47.0, 11.0)

	jobID, created, err := db.InsertBackgroundJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil || !created {
		t.Fatalf("InsertBackgroundJobGuarded: created=%v err=%v", created, err)
	}

	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()

	h := &Handler{DB: db, FusionQueueDebounce: -1}
	h.runFusionQueueCompute(cancelledCtx, jobID, userID)

	var status string
	var errText *string
	if err := db.Pool.QueryRow(ctx,
		`SELECT status, error FROM background_jobs WHERE id = $1`, jobID,
	).Scan(&status, &errText); err != nil {
		t.Fatalf("query cancelled job: %v", err)
	}
	if status != "failed" || errText == nil || *errText != "cancelled" {
		t.Fatalf("cancelled job = (status=%q, error=%v), want ('failed', 'cancelled')", status, errText)
	}
	if notifs := countUserRows(t, db, "notifications", userID); notifs != 0 {
		t.Fatalf("notifications after cancel = %d, want 0", notifs)
	}
	active, err := db.ListActiveBackgroundJobs(ctx, userID, false, nil)
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("cancelled fusion_queue_compute visible in active jobs: %+v", active)
	}
}

func TestRunFusionQueueCompute_DismissedPairExcludedFromCliqueIntegration(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)

	base := time.Date(2026, 6, 6, 10, 0, 0, 0, time.UTC)
	actA := insertGPSActivityWithTrack(t, db, userID, base, base.Add(25*time.Minute), 47.0, 11.0)
	actB := insertGPSActivityWithTrack(t, db, userID, base.Add(time.Minute), base.Add(25*time.Minute), 47.0, 11.0)
	if actA > actB {
		actA, actB = actB, actA
	}

	// Pre-seed the pair as dismissed before the job runs.
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, dismissed_at)
		 VALUES ($1, $2, $3, 95.0, NOW())`,
		userID, actA, actB,
	); err != nil {
		t.Fatalf("seed dismissed candidate: %v", err)
	}

	h := &Handler{DB: db, FusionQueueDebounce: -1}
	runFusionJob(t, h, userID)

	groups, err := db.GetRecordingGroupsForUser(ctx, userID, 10, 0)
	if err != nil {
		t.Fatalf("GetRecordingGroupsForUser: %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("recording groups created for dismissed pair = %d, want 0", len(groups))
	}
	if notifs := countUserRows(t, db, "notifications", userID); notifs != 0 {
		t.Fatalf("notifications for dismissed pair = %d, want 0", notifs)
	}
}

func TestTriggerFusionQueueCompute_NegativeAgeClampedAndStopPendingTimers(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)

	base := time.Date(2026, 6, 7, 10, 0, 0, 0, time.UTC)
	insertGPSActivityWithTrack(t, db, userID, base, base.Add(20*time.Minute), 47.0, 11.0)
	insertGPSActivityWithTrack(t, db, userID, base.Add(2*time.Hour), base.Add(3*time.Hour), 47.5, 11.5)

	future := time.Now().UTC().Add(5 * time.Second)
	h := &Handler{DB: db, FusionQueueDebounce: 2 * time.Minute}
	state := database.FusionCacheState{
		Stale:           true,
		InvalidationSeq: 2,
		ComputedSeq:     0,
		InvalidatedAt:   &future,
		DBNow:           time.Now().UTC(),
	}

	started := h.triggerFusionQueueCompute(ctx, userID, state, fusionDebounced)
	if started {
		t.Fatal("triggerFusionQueueCompute with negative age (InvalidatedAt > DBNow) started immediately, want deferred")
	}
	h.StopPendingTimers()

	// After StopPendingTimers, scheduling new timers must be ignored.
	h.scheduleFusionQueueCompute(ctx, userID, 10*time.Millisecond)
	h.fusionQueueMu.Lock()
	remainingTimers := len(h.fusionQueueTimers)
	h.fusionQueueMu.Unlock()
	if remainingTimers != 0 {
		t.Fatalf("fusionQueueTimers after StopPendingTimers = %d, want 0", remainingTimers)
	}

	// Verify shutdown.IsClosed() blocks new triggers and restart-interrupted
	// fusion_queue_compute rows (as the scheduler's reaper ends them) stay
	// hidden from the active jobs.
	jobID, created, err := db.InsertBackgroundJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil || !created {
		t.Fatalf("InsertBackgroundJobGuarded: created=%v err=%v", created, err)
	}
	if _, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'failed', finished_at = now(), error = 'interrupted' WHERE id = $1`, jobID); err != nil {
		t.Fatalf("mark interrupted: %v", err)
	}
	active, err := db.ListActiveBackgroundJobs(ctx, userID, false, nil)
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("interrupted fusion_queue_compute visible in active jobs: %+v", active)
	}
	if shutdown.IsClosed() {
		t.Fatal("default shutdown manager unexpectedly closed")
	}
}

func TestFusionQueueRecordingPages(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	ctx := context.WithValue(t.Context(), middleware.UserIDKey, userID)
	h := &Handler{DB: db, FusionQueueDebounce: time.Hour}
	t.Cleanup(h.StopPendingTimers)
	a, b := insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)
	group, err := db.CreateRecordingGroup(ctx, userID, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `WITH peers AS (
		INSERT INTO activities(user_id, sport_type, started_at, has_gps)
		SELECT $1::uuid, 'cycling', now(), true FROM generate_series(1,21) RETURNING id
	) INSERT INTO fusion_candidates(user_id, activity_id_a, activity_id_b, overlap_percent)
	SELECT $1::uuid::text, id, $2, 98 FROM peers`, userID, b); err != nil {
		t.Fatal(err)
	}
	read := func(fn http.HandlerFunc, path string, dst any) {
		t.Helper()
		rr := httptest.NewRecorder()
		fn(rr, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/"+path, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d", path, rr.Code)
		}
		if err := json.Unmarshal(rr.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
	for value, want := range map[string]int{"0": 0, "1": 1, "101": 20, "-1": 20, "invalid": 20, "": 20} {
		var page database.FusionCasePage
		read(h.GetFusionCases, "fusion-queue/cases?trigger=debounced&limit="+value, &page)
		if page.Total != 21 || page.Cases == nil || len(page.Cases) != want {
			t.Fatalf("limit %q: got %d cases of %d", value, len(page.Cases), page.Total)
		}
	}
	var groups database.RecordingGroupPage
	read(h.GetRecordingGroupOverview, "recording-groups/overview?limit=0&offset=-1", &groups)
	if groups.Total != 1 || len(groups.Groups) != 1 || groups.Groups[0].ID != group.ID || len(groups.Groups[0].Recordings) != 2 {
		t.Fatalf("unexpected group page: %+v", groups)
	}

	// A single group cannot distinguish the default from any smaller page.
	for range 50 {
		ids := []string{insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)}
		if _, err := db.CreateRecordingGroup(ctx, userID, ids, ids[0], ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{"", "?limit=0", "?limit=101", "?limit=invalid"} {
		read(h.GetRecordingGroupOverview, "recording-groups/overview"+query, &groups)
		if groups.Total != 51 || len(groups.Groups) != 50 {
			t.Fatalf("%q: got %d groups of %d, want 50 of 51", query, len(groups.Groups), groups.Total)
		}
	}
}

func TestRunFusionQueueCompute_RecordingGroupTitle(t *testing.T) {
	for _, count := range []int{1, 2} {
		h, db, user := fusionIncrementalSetup(t)
		fusionDays(t, db, user, count)
		runFusionJob(t, h, user)
		notifs, err := db.ListNotifications(t.Context(), user, 10)
		if err != nil || len(notifs) != 1 {
			t.Fatalf("notifications = %v, error = %v", notifs, err)
		}
		n := notifs[0]
		if n.Title != "New possible recording groups found" || n.Data["key"] != "notifications.fusion.candidatesFound" {
			t.Errorf("%d pairs: unexpected notification %q, %v", count, n.Title, n.Data)
		}
		if got := fusionAnnouncements(t, db, user); !slices.Equal(got, []string{strconv.Itoa(count)}) {
			t.Errorf("announced %v, want %d pairs", got, count)
		}
	}
}
