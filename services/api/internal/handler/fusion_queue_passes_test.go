package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func compareFusionTestPairs(t *testing.T, db *database.DB, userID string, pass database.FusionPass, pairs []database.FusionPair) []database.FusionPairResult {
	t.Helper()
	comparer := importer.NewTier2Comparer(db, userID, pass.Threshold)
	results := make([]database.FusionPairResult, len(pairs))
	for i, pair := range pairs {
		match, err := comparer.Compare(context.Background(), pair.ActivityIDA, pair.ActivityIDB)
		if err != nil {
			t.Fatal(err)
		}
		results[i] = fusionPairResult(pair, match)
	}
	return results
}

func fusionTestCacheStale(t *testing.T, db *database.DB, userID string) bool {
	t.Helper()
	state, err := db.GetFusionCacheState(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return state.Stale
}

func fusionTestJobStatus(t *testing.T, db *database.DB, jobID string) string {
	t.Helper()
	var status string
	if err := db.Pool.QueryRow(context.Background(), `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func fusionKeys(pairs []database.FusionPair) []string {
	keys := make([]string, len(pairs))
	for i, pair := range pairs {
		keys[i] = fusionPairKey(pair.ActivityIDA, pair.ActivityIDB)
	}
	return keys
}

// A cancelled job stores what it has compared, and the next one continues
// there. The candidates of both are announced once.
func TestFusionQueue_CancelledPassContinues(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	fusionDays(t, db, userID, 3)
	keys := fusionKeys(loadFusionTestPass(t, db, userID).Pairs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var compared *[]string
	compared = recordFusionCompares(h, userID, func(_, _ string) error {
		if len(*compared) == 2 {
			cancel()
			return ctx.Err()
		}
		return nil
	})
	jobID, _, err := db.InsertBackgroundJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.runFusionQueueCompute(ctx, jobID, userID)
	assertFusionCompares(t, compared, "cancelled run", keys[:2]...)
	if got := storedFusionCandidates(t, db, userID); len(got) != 1 || got[keys[0]].Values == "" {
		t.Fatalf("cancelled run stored %v, want %s", got, keys[0])
	}
	if status := fusionTestJobStatus(t, db, jobID); status != "failed" || !fusionTestCacheStale(t, db, userID) {
		t.Fatalf("cancelled job: status %s, cache stale %v", status, fusionTestCacheStale(t, db, userID))
	}

	compared = recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "next run", keys[1:]...)
	assertFusionCandidatesComplete(t, db, userID, "next run")
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	if got := fusionAnnouncements(t, db, userID); !slices.Equal(got, []string{"3"}) {
		t.Errorf("announced candidates = %v, want [3]", got)
	}
}

// A process that ends without a trace after it has stored some results.
func TestFusionQueue_StoredBatchSurvivesProcessEnd(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	fusionDays(t, db, userID, 4)
	pass := loadFusionTestPass(t, db, userID)
	keys := fusionKeys(pass.Pairs)
	if pass.JobPhase() != database.JobPhaseFusionFullCheck {
		t.Error("the first pass of an account is not marked as such")
	}
	batch := compareFusionTestPairs(t, db, userID, pass, pass.Pairs[:2])
	for range 2 { // a repeated batch, as after a lost confirmation, changes nothing
		if err := db.StoreFusionResults(ctx, userID, pass, batch); err != nil {
			t.Fatal(err)
		}
	}
	if !fusionTestCacheStale(t, db, userID) {
		t.Fatal("storing a batch made the cache current")
	}
	if loadFusionTestPass(t, db, userID).JobPhase() != database.JobPhaseFusionChangeCheck {
		t.Error("a pass that continues is marked as the first")
	}
	compared := recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "next run", keys[2:]...)
	assertFusionCandidatesComplete(t, db, userID, "next run")
	if got := fusionAnnouncements(t, db, userID); !slices.Equal(got, []string{"4"}) {
		t.Errorf("announced candidates = %v, want [4]", got)
	}

	// A stored match without its candidate row is not a result.
	execFusionTestSQL(t, db, `DELETE FROM fusion_candidates WHERE user_id = $1 AND activity_id_a = $2`, userID, pass.Pairs[0].ActivityIDA)
	if pending := loadFusionTestPass(t, db, userID).Pending(); !slices.Equal(fusionKeys(pending), keys[:1]) {
		t.Errorf("pending without the candidate row = %v, want %s", pending, keys[0])
	}
}

// Passes of several processes in every order, with changes and dismissals in
// between. Whenever the cache counts as current, it equals a full scan, and the
// next job always repairs the rest.
func TestFusionQueue_OverlappingPasses(t *testing.T) {
	type running struct {
		pass    database.FusionPass
		pending []database.FusionPair
	}
	for seed := range uint64(4) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			h, db, userID := fusionIncrementalSetup(t)
			ctx := context.Background()
			rng := rand.New(rand.NewPCG(seed, 7))
			var ids []string
			for _, pair := range fusionDays(t, db, userID, 3) {
				ids = append(ids, pair[:]...)
			}
			passes := make([]*running, 3)
			var log []string
			current := 0
			for range 90 {
				i := rng.IntN(len(passes))
				p := passes[i]
				switch op := rng.IntN(10); {
				case op == 0: // another route, unnoticed until something invalidates
					id := ids[rng.IntN(len(ids))]
					day := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
					if err := db.ReplaceStreams(ctx, id, fusionTestTrack(day, 47+float64(rng.IntN(2)), 11)); err != nil {
						t.Fatal(err)
					}
					invalidateFusionTestCache(t, db, userID)
					log = append(log, "route")
				case op == 1: // on another day, or back
					execFusionTestSQL(t, db, `UPDATE activities SET started_at = started_at + $2::int * interval '1 day',
						ended_at = ended_at + $2::int * interval '1 day' WHERE id = $1`, ids[rng.IntN(len(ids))], rng.IntN(3)-1)
					invalidateFusionTestCache(t, db, userID)
					log = append(log, "day")
				case op == 2:
					execFusionTestSQL(t, db, `UPDATE fusion_candidates SET dismissed_at = now() WHERE user_id = $1 AND $2 IN (activity_id_a, activity_id_b)`,
						userID, ids[rng.IntN(len(ids))])
				case op == 3 && rng.IntN(3) == 0:
					if err := db.RequestFusionRescan(ctx, userID); err != nil {
						t.Fatal(err)
					}
					log = append(log, "rescan")
				case p == nil:
					pass := loadFusionTestPass(t, db, userID)
					passes[i] = &running{pass, pass.Pending()}
					log = append(log, fmt.Sprintf("load %d", i))
				case len(p.pending) > 0:
					n := 1 + rng.IntN(len(p.pending))
					if err := db.StoreFusionResults(ctx, userID, p.pass, compareFusionTestPairs(t, db, userID, p.pass, p.pending[:n])); err != nil {
						t.Fatal(err)
					}
					p.pending = p.pending[n:]
					log = append(log, fmt.Sprintf("store %d", i))
				default:
					if _, err := db.ApplyFusionPass(ctx, userID, p.pass, nil); err != nil {
						t.Fatal(err)
					}
					passes[i] = nil
					log = append(log, fmt.Sprintf("apply %d", i))
				}
				if !fusionTestCacheStale(t, db, userID) {
					current++
					assertFusionCandidatesComplete(t, db, userID, strings.Join(log, ", "))
				}
			}
			if current == 0 {
				t.Error("no pass ever completed")
			}
			invalidateFusionTestCache(t, db, userID)
			runFusionJob(t, h, userID)
			assertFusionCandidatesComplete(t, db, userID, "next job")
		})
	}
}

// A batch of a slower pass lands between the last batch of a newer pass and its
// end. The newer pass must not count as complete with that result.
func TestFusionQueue_OutdatedBatchIsRepaired(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	days := fusionDays(t, db, userID, 2)
	older := loadFusionTestPass(t, db, userID)
	outdated := compareFusionTestPairs(t, db, userID, older, older.Pairs)
	if err := db.ReplaceStreams(ctx, days[0][0], fusionTestTrack(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC), 48, 11)); err != nil {
		t.Fatal(err)
	}
	invalidateFusionTestCache(t, db, userID)
	newer := loadFusionTestPass(t, db, userID)
	for _, step := range []struct {
		pass    database.FusionPass
		results []database.FusionPairResult
	}{{newer, compareFusionTestPairs(t, db, userID, newer, newer.Pairs)}, {older, outdated}} {
		if err := db.StoreFusionResults(ctx, userID, step.pass, step.results); err != nil {
			t.Fatal(err)
		}
	}
	changed := fusionPairKey(days[0][0], days[0][1])
	outcome, err := db.ApplyFusionPass(ctx, userID, newer, nil)
	if err != nil || !outcome.Applied || outcome.Complete || !slices.Equal(fusionKeys(outcome.Unsettled), []string{changed}) {
		t.Fatalf("outcome = %+v, %v, want incomplete with %s", outcome, err, changed)
	}
	compared := recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "next job", changed)
	assertFusionCandidatesComplete(t, db, userID, "next job")

	// Once a newer state is computed, the slower pass writes nothing.
	before := storedFusionCandidates(t, db, userID)
	if err := db.StoreFusionResults(ctx, userID, older, outdated); err != nil {
		t.Fatal(err)
	}
	if outcome, err := db.ApplyFusionPass(ctx, userID, older, nil); err != nil || outcome.Applied {
		t.Fatalf("outcome of the slower pass = %+v, %v", outcome, err)
	}
	if after := storedFusionCandidates(t, db, userID); len(after) != len(before) {
		t.Errorf("candidates = %v, was %v", after, before)
	}
	assertFusionCandidatesComplete(t, db, userID, "after the slower pass")
}

func TestFusionQueue_RescanDuringPassIsNotLost(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	days := fusionDays(t, db, userID, 3)
	runFusionJob(t, h, userID)
	keys := fusionKeys(loadFusionTestPass(t, db, userID).Pairs)
	changed := fusionPairKey(days[1][0], days[1][1])
	execFusionTestSQL(t, db, `UPDATE activities SET avg_heart_rate = 120 WHERE id = $1`, days[1][0])
	invalidateFusionTestCache(t, db, userID)

	var compared *[]string
	compared = recordFusionCompares(h, userID, func(_, _ string) error {
		if len(*compared) == 1 {
			return db.RequestFusionRescan(context.Background(), userID)
		}
		return nil
	})
	runFusionJob(t, h, userID)
	if (*compared)[0] != changed {
		t.Fatalf("compared %v first, want %s", (*compared)[0], changed)
	}
	// The comparison at hand when the rescan arrives is as good as a new one.
	assertFusionCompares(t, compared, "rescan during a pass", keys...)
	assertFusionCandidatesComplete(t, db, userID, "rescan during a pass")
}

// A statement that is cancelled every time, or an answer the client cannot
// read, costs only the pair it belongs to.
func TestFusionQueue_ErrorOfOnePairDoesNotBlockTheOthers(t *testing.T) {
	for name, failure := range map[string]error{
		"cancelled statement": &pgconn.PgError{Code: "57014"},
		"unreadable answer":   errors.New("cannot scan"),
	} {
		t.Run(name, func(t *testing.T) {
			h, db, userID := fusionIncrementalSetup(t)
			days := fusionDays(t, db, userID, 3)
			keys := fusionKeys(loadFusionTestPass(t, db, userID).Pairs)
			bad := fusionPairKey(days[0][0], days[0][1])
			compared := recordFusionCompares(h, userID, func(a, b string) error {
				if fusionPairKey(a, b) == bad {
					return failure
				}
				return nil
			})
			jobID := runFusionJob(t, h, userID)
			if status := fusionTestJobStatus(t, db, jobID); status != "completed" || fusionTestCacheStale(t, db, userID) {
				t.Fatalf("status %s, cache stale %v", status, fusionTestCacheStale(t, db, userID))
			}
			want := slices.Concat(keys, slices.Repeat([]string{bad}, maxFusionAttempts-1))
			assertFusionCompares(t, compared, "one bad pair", want...)
			if got := storedFusionCandidates(t, db, userID); len(got) != 2 {
				t.Fatalf("candidates = %v, want those of the two other days", got)
			}
			compared = recordFusionCompares(h, userID, nil)
			invalidateFusionTestCache(t, db, userID)
			runFusionJob(t, h, userID)
			assertFusionCompares(t, compared, "readable again", bad)
			assertFusionCandidatesComplete(t, db, userID, "readable again")
		})
	}
}

// The row of a pair that cannot be compared may be outdated, so it must not
// group the recordings.
func TestFusionQueue_FailedPairIsNotGrouped(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	days := groupedFusionDays(t, db, userID, 1)
	runFusionJob(t, h, userID)
	grouped := func() bool {
		group, err := db.GetRecordingGroupForActivity(ctx, days[0][0])
		if err != nil {
			t.Fatal(err)
		}
		return group != nil
	}
	if !grouped() {
		t.Fatal("matching recordings were not grouped")
	}
	execFusionTestSQL(t, db, `DELETE FROM recording_groups WHERE user_id = $1`, userID)
	execFusionTestSQL(t, db, `UPDATE activities SET avg_heart_rate = 120 WHERE id = $1`, days[0][0])
	invalidateFusionTestCache(t, db, userID)

	fail := true
	recordFusionCompares(h, userID, func(_, _ string) error {
		if fail {
			return &pgconn.PgError{Code: "22003"}
		}
		return nil
	})
	runFusionJob(t, h, userID)
	if got := storedFusionCandidates(t, db, userID); len(got) != 1 {
		t.Fatalf("candidates after a failed comparison = %v, want the old row", got)
	}
	if grouped() {
		t.Fatal("an outdated candidate grouped the recordings")
	}
	fail = false
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	if !grouped() {
		t.Fatal("the current candidate did not group the recordings")
	}
}

func TestFusionQueue_DeletedAccountEndsTheJobQuietly(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	fusionDays(t, db, userID, 2)
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var once sync.Once
	recordFusionCompares(h, userID, func(_, _ string) error {
		once.Do(func() {
			execFusionTestSQL(t, db, `DELETE FROM activities WHERE user_id = $1`, userID)
			execFusionTestSQL(t, db, `DELETE FROM users WHERE id = $1`, userID)
		})
		return nil
	})
	jobID := runFusionJob(t, h, userID)
	if logged.Len() > 0 {
		t.Errorf("logged for a deleted account:\n%s", logged.String())
	}
	if status := fusionTestJobStatus(t, db, jobID); status != "completed" {
		t.Errorf("job status = %s, want completed", status)
	}
	if n := countUserRows(t, db, "notifications", userID); n != 0 {
		t.Errorf("%d notifications for a deleted account", n)
	}
}

// Rows another transaction holds are skipped, not waited for, and compared by a
// later pass.
func TestFusionQueue_LockedRowsAreSkipped(t *testing.T) {
	for _, tc := range []struct {
		name, lock string
		rewritten  bool // the comparison updates existing rows
	}{
		{name: "merge of an activity", lock: `SELECT 1 FROM activities WHERE id = $1 FOR UPDATE`},
		{name: "dismissal", lock: `UPDATE fusion_candidates SET dismissed_at = now() WHERE activity_id_a = $1`, rewritten: true},
		{name: "removed candidate", lock: `DELETE FROM fusion_candidates WHERE activity_id_a = $1`, rewritten: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, db, userID := fusionIncrementalSetup(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			fusionDays(t, db, userID, 2)
			if tc.rewritten {
				runFusionJob(t, h, userID)
				if err := db.RequestFusionRescan(ctx, userID); err != nil {
					t.Fatal(err)
				}
			}
			pass := loadFusionTestPass(t, db, userID)
			results := compareFusionTestPairs(t, db, userID, pass, pass.Pairs)
			held := pass.Pairs[0]

			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck
			if _, err := tx.Exec(ctx, tc.lock, held.ActivityIDA); err != nil {
				t.Fatal(err)
			}
			if err := db.StoreFusionResults(ctx, userID, pass, results); err != nil {
				t.Fatal(err)
			}
			outcome, err := db.ApplyFusionPass(ctx, userID, pass, nil)
			if err != nil || outcome.Complete || !slices.Equal(fusionKeys(outcome.Unsettled), fusionKeys(pass.Pairs[:1])) {
				t.Fatalf("outcome = %+v, %v, want only the locked pair unsettled", outcome, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			compared := recordFusionCompares(h, userID, nil)
			runFusionJob(t, h, userID)
			assertFusionCompares(t, compared, "after the lock", fusionKeys(pass.Pairs[:1])...)
			assertFusionCandidatesComplete(t, db, userID, "after the lock")
			if got := storedFusionCandidates(t, db, userID)[fusionKeys(pass.Pairs)[0]]; got.Dismissed != (tc.name == "dismissal") {
				t.Errorf("dismissed = %v", got.Dismissed)
			}
		})
	}
}

// The row of a match can be younger than the list of the pass that stores it,
// if a parallel pass was faster. It is skipped like any other locked row.
func TestFusionQueue_LockedRowOfParallelPassIsSkipped(t *testing.T) {
	_, db, userID := fusionIncrementalSetup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fusionDays(t, db, userID, 2)
	slow := loadFusionTestPass(t, db, userID)
	results := compareFusionTestPairs(t, db, userID, slow, slow.Pairs)
	if err := db.StoreFusionResults(ctx, userID, slow, results); err != nil { // the faster pass
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(ctx, `UPDATE fusion_candidates SET dismissed_at = now() WHERE activity_id_a = $1`, slow.Pairs[0].ActivityIDA); err != nil {
		t.Fatal(err)
	}
	storeCtx, cancelStore := context.WithTimeout(ctx, 5*time.Second)
	defer cancelStore()
	if err := db.StoreFusionResults(storeCtx, userID, slow, results); err != nil {
		t.Fatalf("storing waited for a dismissal: %v", err)
	}
}

// Jobs next to imports, deletions, dismissals, rescans and saved settings. The
// job may repeat a step, but it neither fails nor makes the others fail.
func TestFusionQueue_ConcurrentWriters(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var mu sync.Mutex
	var ids []string
	insert := func(day int) {
		start := time.Date(2026, 6, 1+day, 9, 0, 0, 0, time.UTC)
		id := insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
		mu.Lock()
		ids = append(ids, id)
		mu.Unlock()
	}
	for i := range 40 {
		insert(i % 10)
	}
	take := func(rng *rand.Rand, remove bool) string {
		mu.Lock()
		defer mu.Unlock()
		i := rng.IntN(len(ids))
		id := ids[i]
		if remove {
			ids = slices.Delete(ids, i, i+1)
		}
		return id
	}
	exec := func(sql string, args ...any) error {
		_, err := db.Pool.Exec(ctx, sql, args...)
		return err
	}
	var writers sync.WaitGroup
	for i, write := range []func(rng *rand.Rand) error{
		func(rng *rand.Rand) error { insert(rng.IntN(10)); return nil },
		func(rng *rand.Rand) error { return exec(`DELETE FROM activities WHERE id = $1`, take(rng, true)) },
		func(rng *rand.Rand) error {
			return exec(`UPDATE fusion_candidates SET dismissed_at = now() WHERE user_id = $1 AND activity_id_a = $2`, userID, take(rng, false))
		},
		func(*rand.Rand) error { return db.RequestFusionRescan(ctx, userID) },
		func(rng *rand.Rand) error {
			settings, err := db.GetImportSettings(ctx, userID)
			if err != nil {
				return err
			}
			settings.GPSDuplicateThreshold = 70 + rng.IntN(10)
			return db.UpdateImportSettings(ctx, userID, settings)
		},
	} {
		writers.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(i), 11))
			for range 12 {
				if err := write(rng); err != nil {
					t.Errorf("writer %d: %v", i, err)
				}
				time.Sleep(time.Duration(rng.IntN(20)) * time.Millisecond)
			}
		})
	}
	finished := make(chan struct{})
	go func() { writers.Wait(); close(finished) }()
	var passes sync.WaitGroup
	for range 2 { // two processes
		passes.Go(func() {
			for {
				select {
				case <-finished:
					return
				default:
				}
				// Not runFusionJob: the job table lets only one run at a time.
				if err := h.runFusionPass(ctx, "00000000-0000-4000-8000-000000000000", userID); err != nil {
					t.Errorf("pass: %v", err)
					return
				}
			}
		})
	}
	passes.Wait()
	<-finished
	execFusionTestSQL(t, db, `UPDATE users SET gps_duplicate_threshold = 75 WHERE id = $1`, userID)
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	assertFusionCandidatesComplete(t, db, userID, "after all writers")
}

func TestRescanFusionQueue(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	rescan := func(userID string) (int, bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-queue/rescan", nil)
		if userID != "" {
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		}
		rr := httptest.NewRecorder()
		h.RescanFusionQueue(rr, req)
		var body struct {
			Computing bool `json:"computing"`
		}
		if rr.Code == http.StatusAccepted {
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
		}
		return rr.Code, body.Computing
	}
	if code, _ := rescan(""); code != http.StatusUnauthorized {
		t.Errorf("without a user = %d, want 401", code)
	}
	if code, computing := rescan(userID); code != http.StatusAccepted || computing {
		t.Errorf("without recordings = %d, computing %v, want 202 and false", code, computing)
	}

	fusionDays(t, db, userID, 2)
	runFusionJob(t, h, userID)
	keys := fusionKeys(loadFusionTestPass(t, db, userID).Pairs)
	execFusionTestSQL(t, db, `UPDATE fusion_candidates SET dismissed_at = now() WHERE user_id = $1`, userID)

	entered, release := make(chan struct{}, 1), make(chan struct{})
	var mu sync.Mutex
	var compared []string
	h.fusionCompare = func(ctx context.Context, a, b string) (*importer.FusionCandidate, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		mu.Lock()
		compared = append(compared, fusionPairKey(a, b))
		mu.Unlock()
		return importer.NewTier2Comparer(db, userID, 75).Compare(ctx, a, b)
	}
	// The job starts at once, whatever the debounce of the imports.
	h.FusionQueueDebounce = time.Hour
	jobs := func() int {
		return countUserRows(t, db, "background_jobs", userID)
	}
	before := jobs()
	for i := range 2 { // the second one meets the running job
		if code, computing := rescan(userID); code != http.StatusAccepted || !computing {
			t.Fatalf("rescan %d = %d, computing %v, want 202 and true", i, code, computing)
		}
		if i == 0 {
			<-entered
		}
	}
	if n := jobs() - before; n != 1 {
		t.Errorf("%d jobs started, want 1", n)
	}
	h.StopPendingTimers()
	close(release)
	waitForFusionJobEnd(t, db, userID)
	mu.Lock()
	defer mu.Unlock()
	for _, key := range keys {
		if !slices.Contains(compared, key) {
			t.Errorf("pair %s was not compared again", key)
		}
	}
	for key, c := range storedFusionCandidates(t, db, userID) {
		if !c.Dismissed {
			t.Errorf("dismissed pair %s came back", key)
		}
	}
}

func TestIsTransientFusionError(t *testing.T) {
	refusal := fmt.Errorf("query: %w", dbaccount.ErrIdentity)
	if isTransientFusionError(refusal) || isFusionPairError(refusal) {
		t.Error("identity refusal scheduled for retry")
	}
	for _, tc := range []struct {
		err             error
		transient, pair bool
	}{
		{errors.New("conn closed"), true, true},
		{fmt.Errorf("load: %w", errors.New("unexpected EOF")), true, true},
		{fmt.Errorf("load: %w", pgx.ErrTxClosed), true, true},
		{fmt.Errorf("load: %w", &pgconn.PgError{Code: "57014"}), true, true},
		{&pgconn.PgError{Code: "57P01"}, true, false},
		{&pgconn.PgError{Code: "40P01"}, true, false},
		{&pgconn.PgError{Code: "40001"}, true, false},
		{&pgconn.PgError{Code: "53300"}, true, false},
		{&pgconn.PgError{Code: "55P03"}, true, false},
		{&pgconn.PgError{Code: "08006"}, true, false},
		{&pgconn.PgError{Code: "22003"}, false, false},
		{&pgconn.PgError{Code: "42P01"}, false, false},
	} {
		if transient, pair := isTransientFusionError(tc.err), isFusionPairError(tc.err); transient != tc.transient || pair != tc.pair {
			t.Errorf("%v: transient %v, of the pair %v, want %v, %v", tc.err, transient, pair, tc.transient, tc.pair)
		}
	}
}

func TestFusionRetryDelay(t *testing.T) {
	var got []time.Duration
	for failed := 1; failed < maxFusionAttempts; failed++ {
		got = append(got, fusionRetryDelay(failed))
	}
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}; !slices.Equal(got, want) {
		t.Errorf("delays = %v, want %v", got, want)
	}
	if d := fusionRetryDelay(20); d != longestFusionRetry {
		t.Errorf("delay after 20 failures = %v, want %v", d, longestFusionRetry)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	h := &Handler{fusionRetryDelay: func(int) time.Duration { cancel(); return time.Hour }}
	err := h.retryFusionStep(ctx, "step", func() error { runs++; return errors.New("conn closed") })
	if !errors.Is(err, context.Canceled) || runs != 1 {
		t.Errorf("cancelled wait: %v after %d runs", err, runs)
	}

	h.fusionRetryDelay = func(int) time.Duration { return 0 }
	for _, tc := range []struct {
		err  error
		runs int
	}{{errors.New("conn closed"), maxFusionAttempts}, {&pgconn.PgError{Code: "42P01"}, 1}, {database.ErrNotFound, 1}} {
		runs = 0
		err := h.retryFusionStep(context.Background(), "step", func() error { runs++; return tc.err })
		if !errors.Is(err, tc.err) || runs != tc.runs {
			t.Errorf("%v: %v after %d runs, want %d", tc.err, err, runs, tc.runs)
		}
	}
}

// fusionTestComparison is a comparison without a database. It records what it
// stored and how often it waited.
type fusionTestComparison struct {
	fusionComparison
	stored []string
	waits  []int
	tries  map[string]int
}

func newFusionTestComparison(compare func(id string, try int) error) *fusionTestComparison {
	c := &fusionTestComparison{tries: map[string]int{}}
	c.h = &Handler{fusionRetryDelay: func(failed int) time.Duration {
		c.waits = append(c.waits, failed)
		return 0
	}}
	c.compare = func(_ context.Context, a, _ string) (*importer.FusionCandidate, error) {
		c.tries[a]++
		return nil, compare(a, c.tries[a])
	}
	c.store = func(ctx context.Context, results []database.FusionPairResult) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, r := range results {
			c.stored = append(c.stored, r.Pair.ActivityIDA)
		}
		return nil
	}
	c.ping = func(context.Context) error { return nil }
	c.progress = func(int) {}
	return c
}

func fusionTestPairs(n int) []database.FusionPair {
	pairs := make([]database.FusionPair, n)
	for i := range pairs {
		pairs[i] = database.FusionPair{ActivityIDA: fmt.Sprintf("%03d", i), ActivityIDB: "x"}
	}
	return pairs
}

func TestFusionComparison_Errors(t *testing.T) {
	closed, deadlock := errors.New("conn closed"), &pgconn.PgError{Code: "40P01"}
	ctx := context.Background()

	t.Run("outage", func(t *testing.T) {
		c := newFusionTestComparison(func(id string, _ int) error {
			if id < "060" {
				return nil
			}
			return closed
		})
		c.ping = func(context.Context) error { return closed }
		failed, err := c.run(ctx, fusionTestPairs(100))
		if !errors.Is(err, closed) || len(failed) != 0 || len(c.stored) != 60 {
			t.Errorf("err %v, failed %d, stored %d, want the 60 before the outage", err, len(failed), len(c.stored))
		}
		if !slices.Equal(c.waits, []int{1, 2, 3, 4}) {
			t.Errorf("waits = %v", c.waits)
		}
		tries := 0
		for _, n := range c.tries {
			tries += n
		}
		if tries != 60+maxFusionAttempts*fusionOutageErrors {
			t.Errorf("%d comparisons, want no run through all pairs during an outage", tries)
		}
	})
	t.Run("short outage", func(t *testing.T) {
		c := newFusionTestComparison(func(id string, try int) error {
			if id >= "010" && id < "013" && try < 3 {
				return closed
			}
			return nil
		})
		failed, err := c.run(ctx, fusionTestPairs(100))
		if err != nil || len(failed) != 0 || len(c.stored) != 100 {
			t.Errorf("err %v, failed %d, stored %d, want all 100", err, len(failed), len(c.stored))
		}
	})
	t.Run("every pair fails once", func(t *testing.T) {
		c := newFusionTestComparison(func(_ string, try int) error {
			if try == 1 {
				return closed
			}
			return nil
		})
		failed, err := c.run(ctx, fusionTestPairs(60))
		if err != nil || len(failed) != 0 || len(c.stored) != 60 || !slices.Equal(c.waits, []int{1}) {
			t.Errorf("err %v, failed %d, stored %d, waits %v, want all 60 after one wait", err, len(failed), len(c.stored), c.waits)
		}
	})
	t.Run("failures of an outage do not count", func(t *testing.T) {
		c := newFusionTestComparison(func(_ string, try int) error {
			if try < maxFusionAttempts+2 {
				return closed
			}
			return nil
		})
		pings := 0
		c.ping = func(context.Context) error {
			if pings++; pings < maxFusionAttempts {
				return closed
			}
			return nil
		}
		failed, err := c.run(ctx, fusionTestPairs(2))
		if err != nil || len(failed) != 0 || len(c.stored) != 2 {
			t.Errorf("err %v, failed %d, stored %d, want both pairs", err, len(failed), len(c.stored))
		}
	})
	t.Run("bad pairs", func(t *testing.T) {
		c := newFusionTestComparison(func(id string, _ int) error {
			if id < "007" || id == "050" {
				return &pgconn.PgError{Code: "57014"}
			}
			return nil
		})
		done := 0
		c.progress = func(n int) { done = n }
		failed, err := c.run(ctx, fusionTestPairs(100))
		if err != nil || len(failed) != 8 || len(c.stored) != 92 || done != 100 {
			t.Errorf("err %v, failed %d, stored %d, done %d, want 8 bad pairs of 100", err, len(failed), len(c.stored), done)
		}
		for _, p := range failed {
			if n := c.tries[p.ActivityIDA]; n != maxFusionAttempts {
				t.Errorf("pair %s given up after %d attempts", p.ActivityIDA, n)
			}
		}
	})
	t.Run("lasting transient error", func(t *testing.T) {
		c := newFusionTestComparison(func(id string, _ int) error {
			if id == "001" {
				return deadlock
			}
			return nil
		})
		_, err := c.run(ctx, fusionTestPairs(10))
		if !errors.Is(err, deadlock) || len(c.stored) != 9 {
			t.Errorf("err %v, stored %d, want 9", err, len(c.stored))
		}
	})
	t.Run("batches", func(t *testing.T) {
		c := newFusionTestComparison(func(string, int) error { return nil })
		var batches []int
		c.store = func(_ context.Context, results []database.FusionPairResult) error {
			batches = append(batches, len(results))
			return nil
		}
		if _, err := c.run(ctx, fusionTestPairs(120)); err != nil || !slices.Equal(batches, []int{50, 50, 20}) {
			t.Errorf("batches = %v, %v", batches, err)
		}
	})
	t.Run("store fails", func(t *testing.T) {
		c := newFusionTestComparison(func(string, int) error { return nil })
		calls := 0
		c.store = func(context.Context, []database.FusionPairResult) error { calls++; return closed }
		if _, err := c.run(ctx, fusionTestPairs(120)); !errors.Is(err, closed) || calls != 1 {
			t.Errorf("err %v after %d calls", err, calls)
		}
	})
	t.Run("cancelled while waiting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(ctx)
		c := newFusionTestComparison(func(id string, _ int) error {
			if id == "001" {
				return deadlock
			}
			return nil
		})
		c.h.fusionRetryDelay = func(int) time.Duration { cancel(); return time.Hour }
		if _, err := c.run(ctx, fusionTestPairs(10)); !errors.Is(err, context.Canceled) || len(c.stored) != 9 {
			t.Errorf("err %v, stored %d, want 9", err, len(c.stored))
		}
	})
}

// A negative result leaves the old candidate for the pruning step. A key
// share lock prevents its deletion but would still let grouping read it.
func TestFusionQueue_LockedStaleCandidateCannotGroup(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	groupedFusionDays(t, db, userID, 2)
	pass := loadFusionTestPass(t, db, userID)
	if len(pass.Pairs) != 2 {
		t.Fatalf("want two independent pairs, got %v", pass.Pairs)
	}
	stale, valid := pass.Pairs[0], pass.Pairs[1]
	insertPrimaryChoiceCandidate(t, db.Pool, userID, stale.ActivityIDA, stale.ActivityIDB, 100, 3, 3)
	if err := db.StoreFusionResults(ctx, userID, pass, []database.FusionPairResult{{Pair: stale}}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if err := tx.QueryRow(ctx, `SELECT overlap_percent FROM fusion_candidates WHERE user_id = $1 FOR KEY SHARE`, userID).Scan(new(float64)); err != nil {
		t.Fatal(err)
	}
	if err := h.runFusionPass(ctx, "00000000-0000-4000-8000-000000000000", userID); err != nil {
		t.Fatal(err)
	}
	if !fusionTestCacheStale(t, db, userID) {
		t.Fatal("expected pruning to be deferred")
	}
	if g, err := db.GetRecordingGroupForActivity(ctx, valid.ActivityIDA); err != nil || g == nil {
		t.Fatalf("unrelated match should group before notifications: %v, %v", g, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	runFusionJob(t, h, userID)
	if _, ok := storedFusionCandidates(t, db, userID)[fusionPairKey(stale.ActivityIDA, stale.ActivityIDB)]; ok {
		t.Fatal("the next pass did not remove the stale candidate")
	}
	if g, err := db.GetRecordingGroupForActivity(ctx, stale.ActivityIDA); err != nil || g != nil {
		t.Fatalf("stale candidate grouped the recordings: %v, %v", g, err)
	}
}
