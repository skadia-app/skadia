package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func seedFusionTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	userID := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID,
		"fus_"+userID[:8],
		"fus_"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func seedFusionTestActivity(t *testing.T, pool *pgxpool.Pool, userID string, startedAt time.Time, endedAt *time.Time, hasGPS bool) string {
	t.Helper()
	actID := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, has_gps)
		 VALUES ($1, $2, 'cycling', $3, $4, $5)`,
		actID, userID, startedAt, endedAt, hasGPS,
	); err != nil {
		t.Fatalf("insert test activity: %v", err)
	}
	return actID
}

func TestGetFusionCacheState_NewAndNonexistentUserNotStale(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := seedFusionTestUser(t, pool)

	state, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState(new user): %v", err)
	}
	if state.Stale {
		t.Fatalf("new user Stale = true (inv=%d, comp=%d), want false", state.InvalidationSeq, state.ComputedSeq)
	}
	if state.InvalidatedAt != nil {
		t.Fatalf("new user InvalidatedAt = %v, want nil", *state.InvalidatedAt)
	}

	missingState, err := db.GetFusionCacheState(ctx, uuid.NewString())
	if err != nil {
		t.Fatalf("GetFusionCacheState(missing user): %v", err)
	}
	if missingState.Stale {
		t.Fatal("missing user Stale = true, want false")
	}
}

// applyFusionMatches runs a pass that listed and compared exactly these matching
// pairs and returns the number of new candidates.
func applyFusionMatches(ctx context.Context, db *DB, userID string, seq int64, matches ...FusionCandidateInsert) (int, error) {
	pass := FusionPass{InvalidationSeq: seq}
	var results []FusionPairResult
	for _, m := range matches {
		pair := FusionPair{ActivityIDA: m.ActivityIDA, ActivityIDB: m.ActivityIDB, Fingerprint: "test"}
		pass.Pairs = append(pass.Pairs, pair)
		results = append(results, FusionPairResult{Pair: pair, Candidate: &m})
	}
	if err := db.StoreFusionResults(ctx, userID, pass, results); err != nil {
		return 0, err
	}
	if _, err := db.ApplyFusionPass(ctx, userID, pass, nil); err != nil {
		return 0, err
	}
	return db.AnnounceNewFusionCandidates(ctx, userID, func(pgx.Tx, int) error { return nil })
}

// Candidates of a notification that could not be stored are announced by the
// next job.
func TestAnnounceNewFusionCandidates_FailedNotification(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := t.Context()
	userID := seedFusionTestUser(t, pool)
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(30 * time.Minute)
	low, high := seedFusionTestActivity(t, pool, userID, now, &end, true), seedFusionTestActivity(t, pool, userID, now, &end, true)
	if low > high {
		low, high = high, low
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec, announced)
		 VALUES ($1, $2, $3, 90, 1, 1, 0, false)`, userID, low, high); err != nil {
		t.Fatal(err)
	}

	errNotify := errors.New("not stored")
	if _, err := db.AnnounceNewFusionCandidates(ctx, userID, func(pgx.Tx, int) error { return errNotify }); !errors.Is(err, errNotify) {
		t.Fatalf("error = %v, want that of the notification", err)
	}
	for _, want := range []int{1, 0} {
		notified := 0
		n, err := db.AnnounceNewFusionCandidates(ctx, userID, func(_ pgx.Tx, count int) error {
			notified = count
			return nil
		})
		if err != nil || n != want || notified != want {
			t.Errorf("announced %d, notified of %d, %v, want %d", n, notified, err, want)
		}
	}
}

// Most pairs have the same overlap, so the rest of the order decides which rows
// the queue shows and where.
func TestGetCachedFusionCandidates_Order(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := t.Context()
	userID := seedFusionTestUser(t, pool)
	base := time.Date(2030, 5, 1, 8, 0, 0, 0, time.UTC)

	type pair struct {
		a, b           string
		startA, startB time.Time
		overlap        float64
	}
	day := func(n int) time.Time { return base.AddDate(0, 0, n) }
	id := func(n int) string { return fmt.Sprintf("%s%04d", userID[:32], n) }
	// In the expected order. The third pair is ahead of the fourth only by its
	// second activity; the last three differ only in their IDs, first in the
	// second and then in the first one.
	want := []pair{
		{id(80), id(81), day(9), day(9), 100},
		{id(70), id(71), day(8), day(1), 100},
		{id(60), id(61), day(2), day(7), 100},
		{id(50), id(51), day(6), day(6), 100},
		{id(10), id(20), day(5), day(5), 100},
		{id(10), id(21), day(5), day(5), 100},
		{id(11), id(20), day(5), day(5), 100},
		{id(30), id(31), day(20), day(20), 90},
	}
	// Stored in another order than expected, and not simply reversed.
	for _, i := range []int{3, 6, 0, 7, 5, 2, 4, 1} {
		p := want[i]
		if _, err := pool.Exec(ctx,
			`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps)
			 VALUES ($1, $3, 'cycling', $4, true), ($2, $3, 'cycling', $5, true)
			 ON CONFLICT (id) DO NOTHING`, p.a, p.b, userID, p.startA, p.startB); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec)
			 VALUES ($1, $2, $3, $4, 1, 1, 0)`, userID, p.a, p.b, p.overlap); err != nil {
			t.Fatal(err)
		}
	}

	check := func(when string) {
		t.Helper()
		for limit := 1; limit <= len(want); limit++ {
			rows, err := db.GetCachedFusionCandidates(ctx, userID, limit)
			if err != nil {
				t.Fatal(err)
			}
			var got, expected []string
			for _, r := range rows {
				got = append(got, r.ActivityIDA[32:]+"-"+r.ActivityIDB[32:])
			}
			for _, p := range want[:limit] {
				expected = append(expected, p.a[32:]+"-"+p.b[32:])
			}
			if !slices.Equal(got, expected) {
				t.Errorf("%s, limit %d: pairs = %v, want %v", when, limit, got, expected)
			}
		}
	}
	check("after insert")

	// Dismissing a pair and taking it back writes its row to another place.
	first := []string{want[0].a, want[0].b}
	if _, err := pool.Exec(ctx, `INSERT INTO fusion_pair_checks (user_id, activity_id_a, activity_id_b, fingerprint, is_candidate)
		SELECT user_id::uuid, activity_id_a, activity_id_b, 'test', true FROM fusion_candidates WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if err := DismissFusionCandidates(ctx, pool, userID, first); err != nil {
		t.Fatal(err)
	}
	if err := db.RestoreFusionPair(ctx, userID, first, nil); err != nil {
		t.Fatal(err)
	}
	check("after undo")
}

func TestApplyFusionPass_PreservesDismissedAndMonotonicSeq(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := seedFusionTestUser(t, pool)
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(30 * time.Minute)
	act1 := seedFusionTestActivity(t, pool, userID, now, &end, true)
	act2 := seedFusionTestActivity(t, pool, userID, now.Add(time.Minute), &end, true)
	act3 := seedFusionTestActivity(t, pool, userID, now.Add(2*time.Minute), &end, true)

	low, high := act1, act2
	if low > high {
		low, high = high, low
	}

	if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 5000 WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	// First discovery: 1 new candidate.
	newCount, err := applyFusionMatches(ctx, db, userID, 5,
		FusionCandidateInsert{
			ActivityIDA:    low,
			ActivityIDB:    high,
			OverlapPercent: 92.5,
			FieldRichnessA: 4,
			FieldRichnessB: 7,
			TimeDiffSec:    60,
		},
	)
	if err != nil {
		t.Fatalf("first replace: %v", err)
	}
	if newCount != 1 {
		t.Fatalf("first newCount = %d, want 1", newCount)
	}

	var storedA, storedB string
	var richA, richB int
	if err := pool.QueryRow(ctx,
		`SELECT activity_id_a, activity_id_b, field_richness_a, field_richness_b
		 FROM fusion_candidates WHERE user_id = $1`,
		userID,
	).Scan(&storedA, &storedB, &richA, &richB); err != nil {
		t.Fatalf("query stored candidate: %v", err)
	}
	if storedA != low || storedB != high || richA != 4 || richB != 7 {
		t.Fatalf("stored = (%s,%s, rich=%d,%d), want (%s,%s, rich=4,7)", storedA, storedB, richA, richB, low, high)
	}

	// Dismiss the pair and recompute with an older seq (3 < 5):
	// stale snapshot must be a complete no-op.
	if _, err := pool.Exec(ctx,
		`UPDATE fusion_candidates SET dismissed_at = NOW()
		 WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3`,
		userID, low, high,
	); err != nil {
		t.Fatalf("dismiss candidate: %v", err)
	}

	newCount, err = applyFusionMatches(ctx, db, userID, 3)
	if err != nil {
		t.Fatalf("stale-seq nil replace: %v", err)
	}
	if newCount != 0 {
		t.Fatalf("stale-seq newCount = %d, want 0", newCount)
	}

	var dismissedAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT dismissed_at FROM fusion_candidates
		 WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3`,
		userID, low, high,
	).Scan(&dismissedAt); err != nil {
		t.Fatalf("query dismissed_at after stale replace: %v", err)
	}
	if dismissedAt == nil {
		t.Fatal("dismissed_at was cleared by ApplyFusionPass, want preserved")
	}

	// GetAllFusionCandidatePairs (used by clique integration) must exclude dismissed pairs.
	cliquePairs, err := db.GetAllFusionCandidatePairs(ctx, userID, NewRecordingMatchRules(75, model.DefaultFusionTimeWindowMin, nil))
	if err != nil {
		t.Fatalf("GetAllFusionCandidatePairs: %v", err)
	}
	if len(cliquePairs) != 0 {
		t.Fatalf("GetAllFusionCandidatePairs returned %d dismissed pairs, want 0", len(cliquePairs))
	}

	state, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState: %v", err)
	}
	if state.ComputedSeq != 5 {
		t.Fatalf("fusion_computed_seq = %d, want 5 (must not regress to 3)", state.ComputedSeq)
	}

	// Pair already sharing a recording_group must not count as a brand-new candidate,
	// and candidates referencing a concurrently deleted (nonexistent) activity ID
	// must be filtered out without failing with FK violation 23503.
	if _, err := db.CreateRecordingGroup(ctx, userID, []string{act2, act3}, act2, ""); err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	missingActID := uuid.NewString()
	newCount, err = applyFusionMatches(ctx, db, userID, 6,
		FusionCandidateInsert{ActivityIDA: low, ActivityIDB: high, OverlapPercent: 92.5},
		FusionCandidateInsert{ActivityIDA: min(act2, act3), ActivityIDB: max(act2, act3), OverlapPercent: 95.0},
		FusionCandidateInsert{ActivityIDA: min(act1, missingActID), ActivityIDB: max(act1, missingActID), OverlapPercent: 99.0},
	)
	if err != nil {
		t.Fatalf("third replace: %v", err)
	}
	if newCount != 0 {
		t.Fatalf("third newCount = %d, want 0 (pair already in same recording group)", newCount)
	}

	// Empty recompute at seq 7 must preserve dismissed rows while clearing non-dismissed rows.
	if _, err := applyFusionMatches(ctx, db, userID, 7); err != nil {
		t.Fatalf("fourth replace (empty): %v", err)
	}
	var remainingTotal, remainingNonDismissed int
	if err := pool.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE dismissed_at IS NULL)
		 FROM fusion_candidates WHERE user_id = $1`,
		userID,
	).Scan(&remainingTotal, &remainingNonDismissed); err != nil {
		t.Fatalf("count remaining candidates: %v", err)
	}
	if remainingTotal != 1 || remainingNonDismissed != 0 {
		t.Fatalf("remaining (total=%d, non_dismissed=%d), want (1, 0)", remainingTotal, remainingNonDismissed)
	}
}

func TestApplyFusionPass_SkipsLockedActivityWithoutAdvancingSeq(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := seedFusionTestUser(t, pool)
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(30 * time.Minute)
	act1 := seedFusionTestActivity(t, pool, userID, now, &end, true)
	act2 := seedFusionTestActivity(t, pool, userID, now.Add(time.Minute), &end, true)

	stateBefore, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState before: %v", err)
	}

	// Hold an exclusive row lock on act2 in a separate transaction (simulating an
	// in-flight DELETE FROM activities before its trigger touches users).
	lockTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	defer lockTx.Rollback(ctx) //nolint:errcheck
	if _, err := lockTx.Exec(ctx, `SELECT id FROM activities WHERE id = $1 FOR UPDATE`, act2); err != nil {
		t.Fatalf("lock act2 FOR UPDATE: %v", err)
	}

	// ApplyFusionPass must NOT block/deadlock, must skip
	// the locked pair, and must NOT advance fusion_computed_seq so a rollback of
	// lockTx cannot lose the candidate.
	replaceCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	newCount, err := applyFusionMatches(replaceCtx, db, userID, stateBefore.InvalidationSeq,
		FusionCandidateInsert{ActivityIDA: min(act1, act2), ActivityIDB: max(act1, act2), OverlapPercent: 95.0},
	)
	if err != nil {
		t.Fatalf("ApplyFusionPass under activity lock: %v", err)
	}
	if newCount != 0 {
		t.Fatalf("newCount with locked activity = %d, want 0", newCount)
	}

	stateMid, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState mid: %v", err)
	}
	if !stateMid.Stale || stateMid.ComputedSeq != stateBefore.ComputedSeq {
		t.Fatalf("cache advanced despite skipped locked activity: before=%d mid=%d stale=%v",
			stateBefore.ComputedSeq, stateMid.ComputedSeq, stateMid.Stale)
	}

	// Once lockTx rolls back, a subsequent replace succeeds and advances computed_seq.
	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("rollback lock tx: %v", err)
	}
	newCount, err = applyFusionMatches(ctx, db, userID, stateBefore.InvalidationSeq,
		FusionCandidateInsert{ActivityIDA: min(act1, act2), ActivityIDB: max(act1, act2), OverlapPercent: 95.0},
	)
	if err != nil {
		t.Fatalf("replace after rollback: %v", err)
	}
	if newCount != 1 {
		t.Fatalf("newCount after rollback = %d, want 1", newCount)
	}
	stateAfter, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState after: %v", err)
	}
	if stateAfter.Stale {
		t.Fatalf("cache still stale after clean replace: inv=%d comp=%d",
			stateAfter.InvalidationSeq, stateAfter.ComputedSeq)
	}
}

func TestSyncEmptyFusionCandidatesIfUnchanged_GuardsConcurrentChanges(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := seedFusionTestUser(t, pool)
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(20 * time.Minute)
	seedFusionTestActivity(t, pool, userID, now, &end, true)

	state, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState: %v", err)
	}

	// Mismatched expectedInvalidationSeq must no-op.
	synced, err := db.SyncEmptyFusionCandidatesIfUnchanged(ctx, userID, state.InvalidationSeq-1)
	if err != nil || synced {
		t.Fatalf("stale seq sync = (%v, %v), want (false, nil)", synced, err)
	}

	// Running fusion_queue_compute job must block fast-path sync.
	jobID, created, err := db.InsertBackgroundJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil || !created {
		t.Fatalf("InsertBackgroundJobGuarded: created=%v err=%v", created, err)
	}
	synced, err = db.SyncEmptyFusionCandidatesIfUnchanged(ctx, userID, state.InvalidationSeq)
	if err != nil || synced {
		t.Fatalf("sync while running = (%v, %v), want (false, nil)", synced, err)
	}
	if err := db.CompleteBackgroundJobWithOptions(ctx, jobID, false, "", CompleteJobOptions{SuppressSuccessNotification: true}); err != nil {
		t.Fatalf("complete job: %v", err)
	}

	// Now fast-path sync succeeds for single-activity user.
	synced, err = db.SyncEmptyFusionCandidatesIfUnchanged(ctx, userID, state.InvalidationSeq)
	if err != nil || !synced {
		t.Fatalf("valid fast-path sync = (%v, %v), want (true, nil)", synced, err)
	}

	// Second activity makes eligible count >= 2 → fast-path must refuse.
	seedFusionTestActivity(t, pool, userID, now.Add(time.Minute), &end, true)
	state2, err := db.GetFusionCacheState(ctx, userID)
	if err != nil {
		t.Fatalf("GetFusionCacheState #2: %v", err)
	}
	synced, err = db.SyncEmptyFusionCandidatesIfUnchanged(ctx, userID, state2.InvalidationSeq)
	if err != nil || synced {
		t.Fatalf("sync with 2 activities = (%v, %v), want (false, nil)", synced, err)
	}
}

func TestCompleteBackgroundJobWithOptions_AndFusionVisibilityCap(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := seedFusionTestUser(t, pool)

	// 1. Silent completion must not insert a notification.
	silentJobID, err := db.InsertBackgroundJob(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil {
		t.Fatalf("insert silent job: %v", err)
	}
	if err := db.CompleteBackgroundJobWithOptions(ctx, silentJobID, false, "", CompleteJobOptions{
		SuppressSuccessNotification: true,
	}); err != nil {
		t.Fatalf("complete silent job: %v", err)
	}
	var notifCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1`, userID).Scan(&notifCount); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if notifCount != 0 {
		t.Fatalf("notifications after silent completion = %d, want 0", notifCount)
	}

	// 2. Failure notification detection via HasRecentJobFailureNotification.
	failedJobID, err := db.InsertBackgroundJob(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil {
		t.Fatalf("insert failed job: %v", err)
	}
	if err := db.CompleteBackgroundJobWithOptions(ctx, failedJobID, true, "db timeout", CompleteJobOptions{}); err != nil {
		t.Fatalf("complete failed job: %v", err)
	}
	recent, err := db.HasRecentJobFailureNotification(ctx, userID, "fusion_queue_compute", 30*time.Minute)
	if err != nil || !recent {
		t.Fatalf("HasRecentJobFailureNotification = (%v, %v), want (true, nil)", recent, err)
	}

	// Clear seeded jobs to assert exact ListActiveBackgroundJobs filtering.
	if _, err := pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1`, userID); err != nil {
		t.Fatalf("cleanup jobs: %v", err)
	}

	now := time.Now().UTC()
	fusionOlderCompletedID := uuid.NewString()
	fusionNewestCompletedID := uuid.NewString()
	fusionExpiredCompletedID := uuid.NewString()
	cancelledFusionID := uuid.NewString()
	interruptedFusionID := uuid.NewString()
	genuineFailedFusionID := uuid.NewString()

	tMinus45s := now.Add(-45 * time.Second)
	tMinus20s := now.Add(-20 * time.Second)
	tMinus15s := now.Add(-15 * time.Second)
	tMinus12s := now.Add(-12 * time.Second)
	tMinus10s := now.Add(-10 * time.Second)
	tMinus5s := now.Add(-5 * time.Second)

	if _, err := pool.Exec(ctx,
		`INSERT INTO background_jobs (id, user_id, job_type, status, started_at, finished_at, error)
		 VALUES ($1, $7, 'fusion_queue_compute', 'completed', $8, $8, NULL),
		        ($2, $7, 'fusion_queue_compute', 'completed', $9, $9, NULL),
		        ($3, $7, 'fusion_queue_compute', 'completed', $13, $13, NULL),
		        ($4, $7, 'fusion_queue_compute', 'failed', $10, $10, 'cancelled'),
		        ($5, $7, 'fusion_queue_compute', 'failed', $11, $11, 'interrupted'),
		        ($6, $7, 'fusion_queue_compute', 'failed', $12, $12, NULL)`,
		fusionExpiredCompletedID, fusionOlderCompletedID, fusionNewestCompletedID,
		cancelledFusionID, interruptedFusionID, genuineFailedFusionID,
		userID, tMinus45s, tMinus20s, tMinus15s, tMinus12s, tMinus10s, tMinus5s,
	); err != nil {
		t.Fatalf("seed fusion jobs: %v", err)
	}

	active, err := db.ListActiveBackgroundJobs(ctx, userID, false, nil)
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("active jobs len = %d, want 2 (newest completed + genuine failed); got=%+v", len(active), active)
	}
	ids := map[string]bool{active[0].ID: true, active[1].ID: true}
	if !ids[fusionNewestCompletedID] || !ids[genuineFailedFusionID] {
		t.Fatalf("unexpected visible jobs: %+v", active)
	}
}
