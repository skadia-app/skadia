package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/event"
)

func buildAdminStreamDedupTestRouter(h *Handler) chi.Router {
	r := chi.NewRouter()
	r.Post("/api/v1/admin/streams/dedup/dry-run", h.AdminStreamDedupDryRun)
	r.Post("/api/v1/admin/streams/dedup/apply", h.AdminStreamDedupApply)
	r.Get("/api/v1/admin/streams/dedup/latest", h.GetAdminStreamDedupLatest)
	r.Get("/api/v1/admin/streams/dedup/{jobID}", h.GetAdminStreamDedupJob)
	return r
}

func insertDedupTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	var userID string
	uname := "dedup-test-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, uname, uname+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func insertDedupTestActivity(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID string, startedAt time.Time, distM, avgSpeed, avgHR float64) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, distance_m, avg_speed_ms, avg_heart_rate, elapsed_time_s)
		VALUES ($1, 'cycling', $2, $3, $4, $5, $6, 120)
		RETURNING id`,
		userID, startedAt, startedAt.Add(2*time.Minute), distM, avgSpeed, avgHR).Scan(&id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return id
}

// insertRawStreamRow inserts directly into activity_streams, bypassing
// copyStreams's lossless consolidation guard so legacy duplicates can be staged.
func insertRawStreamRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, activityID string, at time.Time, lat, lng *float64, hr, power *int16) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_streams (time, activity_id, lat, lng, heart_rate, power_w)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, at, activityID, lat, lng, hr, power); err != nil {
		t.Fatalf("insert raw stream row: %v", err)
	}
}

func waitForDedupJob(t *testing.T, r chi.Router, jobID string) StreamDedupReport {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/streams/dedup/"+jobID, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET job %s: status %d, body %s", jobID, rec.Code, rec.Body.String())
		}
		var rep StreamDedupReport
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal report: %v", err)
		}
		if rep.Status == "completed" || rep.Status == "failed" {
			return rep
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for stream dedup job %s", jobID)
	return StreamDedupReport{}
}

func cleanupSystemDedupJobs(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
			adminStreamDedupSystemUser, adminStreamDedupJobType)
	})
}

func TestAdminStreamDedup_Validation(t *testing.T) {
	h := &Handler{}
	r := buildAdminStreamDedupTestRouter(h)

	// Invalid jobID UUID -> 400
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/streams/dedup/not-a-uuid", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid jobID status = %d, want 400", rec.Code)
	}

	// Disallowed conflict_mode, unknown fields, trailing tokens, limit=0,
	// mutually exclusive filters, and oversized activity_ids -> 400
	tooManyIDs := make([]string, maxStreamDedupActivityIDs+1)
	for i := range tooManyIDs {
		tooManyIDs[i] = uuid.NewString()
	}
	tooManyBody, _ := json.Marshal(map[string]any{"activity_ids": tooManyIDs})

	for _, body := range []string{
		`{"conflict_mode":"reprocess_from_source"}`,
		`{"conflict_mode":"last_non_nil"}`,
		`{"user_id":"bad-uuid"}`,
		`{"after_activity_id":"bad-uuid"}`,
		`{"activity_ids":["bad-uuid"]}`,
		`{"limit":0}`,
		`{"limit":-1}`,
		`{"limit":1001}`,
		`{"activity_id":"` + uuid.NewString() + `"}`,
		`{"userId":"` + uuid.NewString() + `"}`,
		`{} {}`,
		`{"activity_ids":["` + uuid.NewString() + `"],"after_activity_id":"` + uuid.NewString() + `"}`,
		string(tooManyBody),
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/apply", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, want 400 (resp=%s)", body, rec.Code, rec.Body.String())
		}
	}
}

// A caller may start the next batch as soon as a job is reported as finished,
// so the cluster lock of the run must be free by then.
func TestAdminStreamDedupReleasesClusterLockBeforeJobIsFinished(t *testing.T) {
	ctx := context.Background()
	other := &database.DB{Pool: testdb.Open(t)}
	type lockState struct {
		free bool
		err  error
	}
	seen := make(chan lockState, 1)
	// The hook runs right after the statement that ends the job, before the
	// job run continues, and looks at the lock from another session.
	pool := hookedTestPool(t, queryHook{
		text: "finished_at = NOW(), error = NULLIF",
		onEnd: func() {
			lockCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			unlock, free, err := other.TryAcquireAdminStreamDedupLock(lockCtx)
			if free {
				unlock()
			}
			select {
			case seen <- lockState{free, err}:
			default: // Only the first job end counts.
			}
		},
	})
	cleanupSystemDedupJobs(t, pool)
	_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
		adminStreamDedupSystemUser, adminStreamDedupJobType)

	h := &Handler{DB: &database.DB{Pool: pool}, AnalyticsInvalidator: &event.FakeInvalidator{}}
	r := buildAdminStreamDedupTestRouter(h)
	body, _ := json.Marshal(map[string]any{
		"user_id":       insertDedupTestUser(t, ctx, pool),
		"conflict_mode": "skip",
		"limit":         10,
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/dry-run", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("dry-run status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var started map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if rep := waitForDedupJob(t, r, started["job_id"].(string)); rep.Status != "completed" {
		t.Fatalf("job status = %q, want completed: %+v", rep.Status, rep)
	}
	select {
	case state := <-seen:
		if state.err != nil {
			t.Fatalf("try the cluster lock: %v", state.err)
		}
		if !state.free {
			t.Fatal("the cluster lock was still held when the job was reported as finished")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the statement that ends the job was not seen")
	}
}

func TestAdminStreamDedup_DryRunApplyCursorAndSingleAnalyticsInvalidation(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	cleanupSystemDedupJobs(t, pool)
	// Ensure no stale running dedup job from a prior test.
	_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
		adminStreamDedupSystemUser, adminStreamDedupJobType)

	db := &database.DB{Pool: pool}
	inv := &event.FakeInvalidator{}
	h := &Handler{
		DB:                   db,
		AnalyticsInvalidator: inv,
	}
	r := buildAdminStreamDedupTestRouter(h)

	userID := insertDedupTestUser(t, ctx, pool)
	base := time.Date(2026, 4, 12, 8, 0, 0, 0, time.UTC)

	// Create 3 activities for the same user:
	// - lossless1 & lossless2: exact duplicates + complementary splits
	// - conflicting: genuine HR conflict on same timestamp
	const (
		origDistM    = 12345.0
		origAvgSpeed = 8.25
		origAvgHR    = 152.5
	)
	actA := insertDedupTestActivity(t, ctx, pool, userID, base, origDistM, origAvgSpeed, origAvgHR)
	actB := insertDedupTestActivity(t, ctx, pool, userID, base, origDistM, origAvgSpeed, origAvgHR)
	actC := insertDedupTestActivity(t, ctx, pool, userID, base, origDistM, origAvgSpeed, origAvgHR)

	// Sort UUIDs so we know deterministic keyset order: first = conflicting, second & third = lossless.
	ids := []string{actA, actB, actC}
	slices.Sort(ids)
	conflictActID, lossless1ID, lossless2ID := ids[0], ids[1], ids[2]

	lat, lng := 47.12, 11.34
	hr1, hr2 := int16(140), int16(175)
	pw1, pw2 := int16(210), int16(260)

	// Stage conflicting activity (lowest UUID -> encountered first in keyset scan).
	// Row 1 has GPS + HR=140 (no power); Row 2 has HR=175 + Power=260 (no GPS)
	// so most_complete must resolve conflicting HR while preserving BOTH non-conflicting GPS and Power.
	insertRawStreamRow(t, ctx, pool, conflictActID, base, &lat, &lng, &hr1, nil)
	insertRawStreamRow(t, ctx, pool, conflictActID, base, nil, nil, &hr2, &pw2)

	// Stage lossless1: exact dup + complementary GPS/HR split.
	insertRawStreamRow(t, ctx, pool, lossless1ID, base.Add(10*time.Second), &lat, &lng, nil, nil)
	insertRawStreamRow(t, ctx, pool, lossless1ID, base.Add(10*time.Second), nil, nil, &hr1, &pw1)
	insertRawStreamRow(t, ctx, pool, lossless1ID, base.Add(10*time.Second), nil, nil, &hr1, &pw1)

	// Stage lossless2: exact dup.
	insertRawStreamRow(t, ctx, pool, lossless2ID, base.Add(20*time.Second), &lat, &lng, &hr1, &pw1)
	insertRawStreamRow(t, ctx, pool, lossless2ID, base.Add(20*time.Second), &lat, &lng, &hr1, &pw1)

	// 1. Dry-run with user_id filter -> detects all 3 affected, mutates 0 rows.
	dryReqBody, _ := json.Marshal(map[string]any{
		"user_id":       userID,
		"conflict_mode": "skip",
		"limit":         10,
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/dry-run", bytes.NewReader(dryReqBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("dry-run start status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var startResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &startResp)
	dryJobID := startResp["job_id"].(string)

	dryRep := waitForDedupJob(t, r, dryJobID)
	if dryRep.Status != "completed" || !dryRep.DryRun {
		t.Fatalf("dry-run report unexpected status: %+v", dryRep)
	}
	if dryRep.AffectedActivities != 3 || dryRep.CleanedActivities != 0 || dryRep.SkippedConflictActivities != 1 {
		t.Fatalf("dry-run counts = affected:%d cleaned:%d skipped:%d, want 3, 0, 1",
			dryRep.AffectedActivities, dryRep.CleanedActivities, dryRep.SkippedConflictActivities)
	}
	if dryRep.TotalExtraRowsFound != 4 || dryRep.TotalRowsRemoved != 0 {
		t.Fatalf("dry-run extra=%d removed=%d, want 4, 0", dryRep.TotalExtraRowsFound, dryRep.TotalRowsRemoved)
	}
	if len(dryRep.Conflicts) != 1 || dryRep.Conflicts[0].ActivityID != conflictActID {
		t.Fatalf("dry-run conflicts = %+v, want conflictActID=%s", dryRep.Conflicts, conflictActID)
	}
	if !slices.Equal(dryRep.Conflicts[0].Columns, []string{"heart_rate"}) {
		t.Fatalf("conflict columns = %v, want [heart_rate]", dryRep.Conflicts[0].Columns)
	}
	if !dryRep.Exhausted {
		t.Fatalf("expected dryRep.Exhausted = true, got false")
	}

	// 2. Apply Batch 1 with limit=1 and conflict_mode="skip":
	// hits conflictActID (skipped, untouched) and returns next_after_activity_id == conflictActID.
	apply1Body, _ := json.Marshal(map[string]any{
		"user_id":       userID,
		"conflict_mode": "skip",
		"limit":         1,
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/apply", bytes.NewReader(apply1Body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply batch 1 status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &startResp)
	rep1 := waitForDedupJob(t, r, startResp["job_id"].(string))
	if rep1.AffectedActivities != 1 || rep1.SkippedConflictActivities != 1 || rep1.CleanedActivities != 0 {
		t.Fatalf("apply batch 1 unexpected: %+v", rep1)
	}
	if rep1.NextAfterActivityID != conflictActID {
		t.Fatalf("next_after_activity_id = %q, want %q", rep1.NextAfterActivityID, conflictActID)
	}

	// 3. Apply Batch 2 using after_activity_id cursor -> advances past skipped conflict
	// and cleans BOTH lossless1ID and lossless2ID while firing PublishAnalyticsInvalidate ONCE!
	apply2Body, _ := json.Marshal(map[string]any{
		"user_id":           userID,
		"conflict_mode":     "skip",
		"after_activity_id": rep1.NextAfterActivityID,
		"limit":             10,
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/apply", bytes.NewReader(apply2Body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply batch 2 status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &startResp)
	rep2 := waitForDedupJob(t, r, startResp["job_id"].(string))
	if rep2.CleanedActivities != 2 || rep2.TotalRowsRemoved != 3 || rep2.Note == "" {
		t.Fatalf("apply batch 2 unexpected: %+v", rep2)
	}

	// Verify device summary metrics on cleaned activity were NOT overwritten (H1).
	actAfter, err := db.GetActivity(ctx, lossless1ID)
	if err != nil || actAfter == nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if actAfter.DistanceM == nil || *actAfter.DistanceM != origDistM ||
		actAfter.AvgSpeedMS == nil || *actAfter.AvgSpeedMS != origAvgSpeed ||
		actAfter.AvgHeartRate == nil || *actAfter.AvgHeartRate != origAvgHR {
		t.Fatalf("device summary metrics were overwritten: dist=%v speed=%v hr=%v",
			actAfter.DistanceM, actAfter.AvgSpeedMS, actAfter.AvgHeartRate)
	}

	// Verify PublishAnalyticsInvalidate fired ONCE for userID even though 2 activities were cleaned (M13).
	invCalls := inv.CallsCopy()
	if len(invCalls) != 1 || invCalls[0] != userID {
		t.Fatalf("analytics invalidations = %v, want single [%s]", invCalls, userID)
	}

	// Verify conflicting activity is still untouched (2 rows).
	var conflictRows int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, conflictActID).Scan(&conflictRows)
	if conflictRows != 2 {
		t.Fatalf("conflict activity rows under skip = %d, want 2", conflictRows)
	}

	// 4. Apply with conflict_mode="most_complete" on explicit activity_ids -> cleans conflictActID to 1 row.
	mcBody, _ := json.Marshal(map[string]any{
		"user_id":       "", // empty string must normalize to nil
		"activity_ids":  []string{conflictActID},
		"conflict_mode": "most_complete",
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/apply", bytes.NewReader(mcBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("most_complete start status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &startResp)
	repMC := waitForDedupJob(t, r, startResp["job_id"].(string))
	if repMC.CleanedActivities != 1 || repMC.TotalRowsRemoved != 1 {
		t.Fatalf("most_complete report unexpected: %+v", repMC)
	}
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, conflictActID).Scan(&conflictRows)
	if conflictRows != 1 {
		t.Fatalf("conflict activity rows after most_complete = %d, want 1", conflictRows)
	}
	// Verify non-conflicting columns from BOTH rows survived most_complete (GPS from row 1, Power from row 2).
	ptsAfterMC, err := db.GetStreamPoints(ctx, conflictActID)
	if err != nil || len(ptsAfterMC) != 1 {
		t.Fatalf("GetStreamPoints after most_complete: len=%d err=%v", len(ptsAfterMC), err)
	}
	if ptsAfterMC[0].Lat == nil || ptsAfterMC[0].Lng == nil || *ptsAfterMC[0].Lat != lat || *ptsAfterMC[0].Lng != lng {
		t.Fatalf("most_complete dropped non-conflicting GPS: lat=%v lng=%v", ptsAfterMC[0].Lat, ptsAfterMC[0].Lng)
	}
	if ptsAfterMC[0].PowerW == nil || *ptsAfterMC[0].PowerW != pw2 {
		t.Fatalf("most_complete dropped non-conflicting PowerW: %v", ptsAfterMC[0].PowerW)
	}
	if ptsAfterMC[0].HeartRate == nil || *ptsAfterMC[0].HeartRate != hr1 {
		t.Fatalf("most_complete expected winner (row 1, score 3 vs row 2 score 2) HR=%d, got %v", hr1, ptsAfterMC[0].HeartRate)
	}

	// 5. GET /latest returns the most recent job (repMC).
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/streams/dedup/latest", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /latest status = %d, want 200", rec.Code)
	}
	var latestRep StreamDedupReport
	_ = json.Unmarshal(rec.Body.Bytes(), &latestRep)
	if latestRep.JobID != repMC.JobID {
		t.Fatalf("GET /latest job_id = %q, want %q", latestRep.JobID, repMC.JobID)
	}
}

func TestAdminStreamDedup_ConcurrentGuardReturns409(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	cleanupSystemDedupJobs(t, pool)
	_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
		adminStreamDedupSystemUser, adminStreamDedupJobType)

	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	r := buildAdminStreamDedupTestRouter(h)

	// Pre-insert a running job to simulate an active dedup run.
	runningJobID, created, err := db.InsertBackgroundJobGuarded(ctx, adminStreamDedupSystemUser, adminStreamDedupJobType, nil, nil, 10)
	if err != nil || !created {
		t.Fatalf("seed running job: created=%v err=%v", created, err)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/dry-run", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("concurrent dry-run status = %d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "already_running" || resp["job_id"] != runningJobID {
		t.Fatalf("409 body = %+v, want already_running + job_id=%s", resp, runningJobID)
	}
}

func TestAdminStreamDedup_GenericPlanTrimmedEditedAndDerivedRecompute(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	cleanupSystemDedupJobs(t, pool)
	_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
		adminStreamDedupSystemUser, adminStreamDedupJobType)

	db := &database.DB{Pool: pool}
	inv := &event.FakeInvalidator{}
	h := &Handler{
		DB:                   db,
		BestEfforts:          &bestefforts.Service{Store: db},
		AnalyticsInvalidator: inv,
	}
	r := buildAdminStreamDedupTestRouter(h)

	// 1. GET /latest & GET /{jobID} (including urn:uuid: normalization) return 404 when empty.
	for _, path := range []string{
		"/api/v1/admin/streams/dedup/latest",
		"/api/v1/admin/streams/dedup/" + uuid.NewString(),
		"/api/v1/admin/streams/dedup/urn:uuid:" + uuid.NewString(),
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404 (body=%s)", path, rec.Code, rec.Body.String())
		}
	}

	userID := insertDedupTestUser(t, ctx, pool)

	// 2. Call ListStreamDedupCandidatesBatch >= 8 times with empty afterActivityID
	// so pgx enters generic plan mode and verifies zero 22P02 UUID cast error.
	for i := range 10 {
		if _, err := db.ListStreamDedupCandidatesBatch(ctx, &userID, "", 50); err != nil {
			t.Fatalf("ListStreamDedupCandidatesBatch iter %d: %v", i, err)
		}
	}

	// 3. Logically trimmed GPS running activity (has_edits = true) with a duplicate
	// outside [started_at - 1h, ended_at + 1h] plus running dynamics -> detected,
	// cleaned, and derived recompute (Best Efforts + Running Form) runs cleanly.
	base := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	var runActID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, has_gps, has_edits, started_at, ended_at, distance_m, elapsed_time_s)
		VALUES ($1, 'running', true, true, $2, $3, 5000, 1200)
		RETURNING id`, userID, base, base.Add(20*time.Minute)).Scan(&runActID); err != nil {
		t.Fatalf("insert running activity: %v", err)
	}

	// Insert duplicate rows 3 hours BEFORE started_at (simulating logical trim).
	trimmedTime := base.Add(-3 * time.Hour)
	lat, lng := 47.12, 11.34
	hr := int16(150)
	insertRawStreamRow(t, ctx, pool, runActID, trimmedTime, &lat, &lng, &hr, nil)
	insertRawStreamRow(t, ctx, pool, runActID, trimmedTime, &lat, &lng, &hr, nil)

	// Insert 60 running dynamics stream rows every 20 s (19:40 min inside the
	// window) so BestEfforts + RunningForm execute on the window rows.
	for i := range 60 {
		sec := i * 20
		ts := base.Add(time.Duration(sec) * time.Second)
		dist := float64(sec) * 4.0
		spd := 4.0
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_streams (time, activity_id, lat, lng, distance_m, speed_ms, heart_rate, cadence, ground_contact_time_ms, vertical_oscillation_mm, stance_time_percent, stance_time_balance_pct, step_length_mm)
			VALUES ($1, $2, $3, $4, $5, $6, 155, 176, 240, 82, 34.5, 50.2, 1100.0)
		`, ts, runActID, lat+float64(sec)*0.00003, lng, dist, spd); err != nil {
			t.Fatalf("insert running stream row %d: %v", i, err)
		}
	}

	applyBody, _ := json.Marshal(map[string]any{
		"user_id":       userID,
		"conflict_mode": "skip",
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/apply", bytes.NewReader(applyBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply trimmed running activity status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var startResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &startResp)
	rep := waitForDedupJob(t, r, startResp["job_id"].(string))
	if rep.Status != "completed" || rep.CleanedActivities != 1 || rep.TotalExtraRowsFound != 1 || rep.TotalRowsRemoved != 1 {
		t.Fatalf("trimmed running dedup report unexpected: %+v", rep)
	}

	// Verify Running Form was computed on the cleaned running activity.
	var rfTier *string
	if err := pool.QueryRow(ctx, `SELECT running_form_tier FROM activities WHERE id = $1`, runActID).Scan(&rfTier); err != nil {
		t.Fatalf("query running_form_tier: %v", err)
	}
	if rfTier == nil || *rfTier == "" {
		t.Fatalf("expected running_form_tier to be populated after dedup derived recompute, got %v", rfTier)
	}
}
