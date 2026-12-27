package handler

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func runFusionJob(t *testing.T, h *Handler, userID string) string {
	t.Helper()
	ctx := context.Background()
	jobID, created, err := h.DB.InsertBackgroundJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil || !created {
		t.Fatalf("InsertBackgroundJobGuarded: created=%v err=%v", created, err)
	}
	h.runFusionQueueCompute(ctx, jobID, userID)
	return jobID
}

func fusionPairKey(a, b string) string { return min(a, b) + ":" + max(a, b) }

// recordFusionCompares runs the real comparison and records every compared
// pair. before runs ahead of each comparison and may be nil.
func recordFusionCompares(h *Handler, userID string, before func(a, b string) error) *[]string {
	var compared []string
	h.fusionCompare = func(ctx context.Context, a, b string) (*importer.FusionCandidate, error) {
		compared = append(compared, fusionPairKey(a, b))
		if before != nil {
			if err := before(a, b); err != nil {
				return nil, err
			}
		}
		// A new one per pair: it keeps a route, and these span several jobs.
		return importer.NewTier2Comparer(h.DB, userID, model.DefaultGPSDuplicateThreshold).Compare(ctx, a, b)
	}
	return &compared
}

type storedFusionCandidate struct {
	Values     string
	Dismissed  bool
	ComputedAt time.Time
}

func fusionValues(overlap float64, richA, richB int, diff float64) string {
	return fmt.Sprintf("%.6f %d %d %.3f", overlap, richA, richB, diff)
}

func storedFusionCandidates(t *testing.T, db *database.DB, userID string) map[string]storedFusionCandidate {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `
		SELECT activity_id_a::text, activity_id_b::text, overlap_percent, field_richness_a, field_richness_b,
		       time_diff_sec, dismissed_at IS NOT NULL, computed_at
		FROM fusion_candidates WHERE user_id = $1`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	stored := map[string]storedFusionCandidate{}
	for rows.Next() {
		var a, b string
		var overlap, diff float64
		var richA, richB int
		var c storedFusionCandidate
		if err := rows.Scan(&a, &b, &overlap, &richA, &richB, &diff, &c.Dismissed, &c.ComputedAt); err != nil {
			t.Fatal(err)
		}
		c.Values = fusionValues(overlap, richA, richB, diff)
		stored[a+":"+b] = c
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return stored
}

// scanFusionCandidates checks every eligible activity on its own, without any
// stored result: the definition the incremental passes are measured against.
func scanFusionCandidates(t *testing.T, db *database.DB, userID string) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Pool.Query(ctx, `
		SELECT id::text FROM activities a
		WHERE user_id = $1 AND has_gps
		  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE a.id IN (source_id, merged_id))`, userID)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, id := range ids {
		matches, err := importer.CheckTier2(ctx, db, userID, id, model.DefaultGPSDuplicateThreshold, model.DefaultFusionTimeWindowMin)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range matches {
			richA, richB := m.FieldRichnessA, m.FieldRichnessB
			if m.ActivityIDA > m.ActivityIDB {
				richA, richB = richB, richA
			}
			want[fusionPairKey(m.ActivityIDA, m.ActivityIDB)] = fusionValues(m.OverlapPercent, richA, richB, m.TimeDiffSec)
		}
	}
	return want
}

func assertFusionCandidatesComplete(t *testing.T, db *database.DB, userID, when string) {
	t.Helper()
	want, got := scanFusionCandidates(t, db, userID), storedFusionCandidates(t, db, userID)
	for key, values := range want {
		if got[key].Values != values {
			t.Errorf("%s: pair %s stored %q, want %q", when, key, got[key].Values, values)
		}
	}
	for key, c := range got {
		if _, ok := want[key]; !ok && !c.Dismissed {
			t.Errorf("%s: stale pair %s (%s)", when, key, c.Values)
		}
	}
	state, err := db.GetFusionCacheState(context.Background(), userID)
	if err != nil || state.Stale {
		t.Errorf("%s: stale=%v err=%v, want a computed cache", when, state.Stale, err)
	}
	if t.Failed() {
		t.FailNow()
	}
}

func execFusionTestSQL(t *testing.T, db *database.DB, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%.80s: %v", sql, err)
	}
}

func fusionTestTrack(start time.Time, lat, lng float64) []model.StreamPoint {
	points := make([]model.StreamPoint, 20)
	for i := range points {
		la, ln := lat+float64(i)*0.0005, lng+float64(i)*0.0005
		points[i] = model.StreamPoint{Time: start.Add(time.Duration(i*10) * time.Second), Lat: &la, Lng: &ln}
	}
	return points
}

func fusionIncrementalSetup(t *testing.T) (*Handler, *database.DB, string) {
	t.Helper()
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)
	h := &Handler{DB: db, FusionQueueDebounce: -1}
	h.fusionRetryDelay = func(int) time.Duration { return 0 }
	t.Cleanup(h.StopPendingTimers)
	return h, db, userID
}

func loadFusionTestPass(t *testing.T, db *database.DB, userID string) database.FusionPass {
	t.Helper()
	pass, err := db.LoadFusionPass(context.Background(), userID, importer.Tier2CompareVersion)
	if err != nil {
		t.Fatal(err)
	}
	return pass
}

func invalidateFusionTestCache(t *testing.T, db *database.DB, userID string) {
	t.Helper()
	if err := db.InvalidateFusionCache(context.Background(), userID); err != nil {
		t.Fatal(err)
	}
}

// fusionAnnouncements returns the counts of the candidate notifications.
func fusionAnnouncements(t *testing.T, db *database.DB, userID string) []string {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(),
		`SELECT data->'params'->>'count' FROM notifications WHERE user_id = $1 AND category = 'fusion' ORDER BY created_at`, userID)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

// Random changes to a crowded afternoon: more recordings overlap than the
// search lists per activity, so a change also moves pairs of other activities
// in and out of the list. After every job the candidates equal a scan of all
// activities.
func TestFusionQueue_IncrementalPassEqualsFullScan(t *testing.T) {
	const steps = 14
	for seed := range uint64(2) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			h, db, userID := fusionIncrementalSetup(t)
			ctx := context.Background()
			rng := rand.New(rand.NewPCG(seed, 293))
			day := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
			var ids []string
			fused := map[string]bool{} // members of a fusion
			randomWindow := func() (time.Time, time.Time) {
				start := day.Add(time.Duration(rng.IntN(120)) * time.Minute)
				return start, start.Add(time.Duration(20+rng.IntN(120)) * time.Minute)
			}
			insert := func() {
				start, end := randomWindow()
				ids = append(ids, insertGPSActivityWithTrack(t, db, userID, start, end, 47+float64(rng.IntN(3)), 11))
			}
			for range 16 {
				insert()
			}
			compared := recordFusionCompares(h, userID, nil)
			runFusionJob(t, h, userID)
			assertFusionCandidatesComplete(t, db, userID, "first scan")
			first := len(*compared)

			listed := 0
			for step := range steps {
				var done []string
				for range 1 + rng.IntN(3) {
					id := ids[rng.IntN(len(ids))]
					op := rng.IntN(12)
					switch op {
					case 0, 1:
						insert()
					case 2:
						execFusionTestSQL(t, db, `DELETE FROM activities WHERE id = $1`, id)
						ids = slices.DeleteFunc(ids, func(other string) bool { return other == id })
					case 3:
						start, end := randomWindow()
						execFusionTestSQL(t, db, `UPDATE activities SET started_at = $2, ended_at = $3 WHERE id = $1`, id, start, end)
					case 4:
						execFusionTestSQL(t, db, `UPDATE activities SET ended_at = NULL WHERE id = $1`, id)
					case 5:
						execFusionTestSQL(t, db, `UPDATE activities SET has_gps = NOT has_gps WHERE id = $1`, id)
					case 6, 7:
						source := ids[rng.IntN(len(ids))]
						if source == id || fused[source] || fused[id] {
							continue
						}
						fused[source], fused[id] = true, true
						execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
							VALUES ($1, $2, 'gps', $3)`, id, source, userID)
					case 8:
						clear(fused)
						execFusionTestSQL(t, db, `DELETE FROM activity_fusion_memberships WHERE user_id = $1`, userID)
					case 9: // no invalidation of its own
						if err := db.ReplaceStreams(ctx, id, fusionTestTrack(day, 47+float64(rng.IntN(3)), 11)); err != nil {
							t.Fatal(err)
						}
					case 10: // no invalidation of its own
						execFusionTestSQL(t, db, `UPDATE activities SET avg_heart_rate = $2, elapsed_time_s = $3 WHERE id = $1`,
							id, 100+rng.IntN(60), rng.IntN(7200))
					case 11:
						execFusionTestSQL(t, db, `UPDATE fusion_candidates SET dismissed_at = now()
							WHERE user_id = $1 AND (activity_id_a = $2 OR activity_id_b = $2)`, userID, id)
					}
					done = append(done, fmt.Sprintf("%d:%.8s", op, id))
				}
				invalidateFusionTestCache(t, db, userID)
				runFusionJob(t, h, userID)
				when := fmt.Sprintf("step %d (%s)", step, strings.Join(done, ", "))
				assertFusionCandidatesComplete(t, db, userID, when)
				pass := loadFusionTestPass(t, db, userID)
				if pending := pass.Pending(); len(pending) != 0 {
					t.Fatalf("%s: %d pairs are still pending", when, len(pending))
				}
				listed += len(pass.Pairs)
			}
			if incremental := len(*compared) - first; incremental >= listed*3/4 {
				t.Errorf("compared %d of %d listed pairs, want only the changed ones", incremental, listed)
			}

			// A rescan reaches the same rows, dismissed ones included.
			before := storedFusionCandidates(t, db, userID)
			if err := db.RequestFusionRescan(ctx, userID); err != nil {
				t.Fatal(err)
			}
			*compared = nil
			runFusionJob(t, h, userID)
			if pass := loadFusionTestPass(t, db, userID); len(*compared) != len(pass.Pairs) {
				t.Fatalf("rescan compared %d of %d pairs", len(*compared), len(pass.Pairs))
			}
			same := func(a, b storedFusionCandidate) bool { return a.Values == b.Values && a.Dismissed == b.Dismissed }
			if after := storedFusionCandidates(t, db, userID); !maps.EqualFunc(before, after, same) {
				t.Errorf("rescan changed the candidates:\n%v\n%v", before, after)
			}
		})
	}
}

type insertRecording func(t *testing.T, db *database.DB, userID string, startedAt, endedAt time.Time, latBase, lngBase float64) string

// fusionDays stores a full and a partial recording of the same ride on each day
// and returns their ids. They are candidates and stay ungrouped.
func fusionDays(t *testing.T, db *database.DB, userID string, days int) [][2]string {
	t.Helper()
	return fusionDaysWith(t, db, userID, days, insertPartialRecording)
}

// groupedFusionDays stores two full recordings, which the job groups.
func groupedFusionDays(t *testing.T, db *database.DB, userID string, days int) [][2]string {
	t.Helper()
	return fusionDaysWith(t, db, userID, days, insertGPSActivityWithTrack)
}

func fusionDaysWith(t *testing.T, db *database.DB, userID string, days int, second insertRecording) [][2]string {
	t.Helper()
	pairs := make([][2]string, days)
	for i := range pairs {
		start := time.Date(2026, 5, 1+i, 9, 0, 0, 0, time.UTC)
		pairs[i][0] = insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
		pairs[i][1] = second(t, db, userID, start.Add(time.Minute), start.Add(time.Hour), 47, 11)
	}
	return pairs
}

func assertFusionCompares(t *testing.T, compared *[]string, when string, want ...string) {
	t.Helper()
	got := slices.Sorted(slices.Values(*compared))
	want = slices.Sorted(slices.Values(want)) // a copy: callers pass their own slice
	if !slices.Equal(got, want) {
		t.Fatalf("%s: compared %v, want %v", when, got, want)
	}
	*compared = nil
}

func TestFusionQueue_UntouchedPairsKeepTheirRows(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	pairs := fusionDays(t, db, userID, 3)
	keys := make([]string, len(pairs))
	for i, p := range pairs {
		keys[i] = fusionPairKey(p[0], p[1])
	}
	compared := recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "first run", keys...)
	execFusionTestSQL(t, db, `UPDATE fusion_candidates SET dismissed_at = now() WHERE user_id = $1 AND $2 IN (activity_id_a, activity_id_b)`, userID, pairs[1][0])
	before := storedFusionCandidates(t, db, userID)

	// A third device on the first day.
	start := time.Date(2026, 5, 1, 9, 2, 0, 0, time.UTC)
	third := insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
	runFusionJob(t, h, userID)
	newKeys := []string{fusionPairKey(third, pairs[0][0]), fusionPairKey(third, pairs[0][1])}
	assertFusionCompares(t, compared, "third device", newKeys...)
	after := storedFusionCandidates(t, db, userID)
	for _, key := range keys {
		if before[key] != after[key] {
			t.Errorf("untouched pair %s was rewritten: %+v, was %+v", key, after[key], before[key])
		}
	}
	if len(after) != 5 {
		t.Fatalf("candidates = %d, want 5", len(after))
	}

	// Only pairs that are new count for the notification: 3, then the one of
	// the partial recording. The other new pair was grouped.
	counts := fusionAnnouncements(t, db, userID)
	if !slices.Equal(counts, []string{"3", "1"}) {
		t.Errorf("announced candidates = %v, want [3 1]", counts)
	}

	// Deleting a recording drops its pairs without any comparison.
	execFusionTestSQL(t, db, `DELETE FROM activities WHERE id = $1`, third)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "deletion")
	assertFusionCandidatesComplete(t, db, userID, "deletion")

	// A row removed elsewhere, as after a merge, is found again.
	if err := db.DeleteFusionCandidatesForActivity(context.Background(), pairs[2][0]); err != nil {
		t.Fatal(err)
	}
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "removed row", keys[2])
	assertFusionCandidatesComplete(t, db, userID, "removed row")
}

// Joining a fusion removes the pairs of the source, leaving it brings them
// back. A recording group changes neither rows nor comparisons, only what the
// queue shows.
func TestFusionQueue_MembershipChangesNeedNoRescan(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	pairs := groupedFusionDays(t, db, userID, 2)
	key0, key1 := fusionPairKey(pairs[0][0], pairs[0][1]), fusionPairKey(pairs[1][0], pairs[1][1])
	compared := recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "first run", key0, key1)

	execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3)`, pairs[1][0], pairs[0][0], userID)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "joined a fusion")
	if got := storedFusionCandidates(t, db, userID); len(got) != 1 || got[key1].Values == "" {
		t.Fatalf("candidates after joining a fusion = %v, want only %s", got, key1)
	}

	execFusionTestSQL(t, db, `DELETE FROM activity_fusion_memberships WHERE user_id = $1`, userID)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "left the fusion", key0)
	assertFusionCandidatesComplete(t, db, userID, "left the fusion")

	// The job grouped both pairs, so the queue is empty.
	queue, err := db.GetCachedFusionCandidates(ctx, userID, 10)
	if err != nil || len(queue) != 0 {
		t.Fatalf("queue with grouped pairs = %d, %v, want 0", len(queue), err)
	}
	group, err := db.GetRecordingGroupForActivity(ctx, pairs[0][0])
	if err != nil || group == nil {
		t.Fatalf("recording group: %v, %v", group, err)
	}
	if err := db.RemoveRecordingGroupMember(ctx, group.ID, pairs[0][0]); err != nil {
		t.Fatal(err)
	}
	queue, err = db.GetCachedFusionCandidates(ctx, userID, 10)
	if err != nil || len(queue) != 1 || fusionPairKey(queue[0].ActivityIDA, queue[0].ActivityIDB) != key0 {
		t.Fatalf("queue after leaving the group = %+v, %v, want %s", queue, err, key0)
	}
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "left the recording group")
}

func TestFusionQueue_ChangeDuringPassIsCaughtUp(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	pairs := fusionDays(t, db, userID, 4)
	var third, rerouted string
	var phases []string
	var compared *[]string
	compared = recordFusionCompares(h, userID, func(a, b string) error {
		var phase *string
		var current, total int
		if err := db.Pool.QueryRow(context.Background(),
			`SELECT phase, progress_current, progress_total FROM background_jobs WHERE user_id = $1 AND status = 'running' AND job_type = 'fusion_queue_compute'`,
			userID).Scan(&phase, &current, &total); err != nil {
			return err
		}
		if phase == nil {
			phase = new(string)
		}
		phases = append(phases, fmt.Sprintf("%s %d/%d", *phase, current, total))
		if len(*compared) != 3 {
			return nil
		}
		// During the third of four comparisons: a new recording on the first
		// day, a removed one on the second and a new route for one of the pair
		// at hand, which this comparison already reads.
		start := time.Date(2026, 5, 1, 9, 2, 0, 0, time.UTC)
		third = insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
		rerouted = fusionPairKey(a, b)
		if err := db.ReplaceStreams(context.Background(), b, fusionTestTrack(time.Date(2026, 5, 9, 9, 0, 0, 0, time.UTC), 48, 11)); err != nil {
			return err
		}
		// Last, because it may be b.
		execFusionTestSQL(t, db, `DELETE FROM activities WHERE id = $1`, pairs[1][0])
		return nil
	})
	runFusionJob(t, h, userID)

	if len(*compared) < 5 {
		t.Fatalf("compared %v, want a catch-up pass", *compared)
	}
	catchUp := (*compared)[4:]
	want := []string{fusionPairKey(third, pairs[0][0]), fusionPairKey(third, pairs[0][1])}
	if rerouted != fusionPairKey(pairs[1][0], pairs[1][1]) {
		want = append(want, rerouted)
	}
	assertFusionCompares(t, &catchUp, "catch-up", want...)
	assertFusionCandidatesComplete(t, db, userID, "after the catch-up")

	// The catch-up starts its own progress under a phase of its own.
	wantPhases := []string{"fusion_full_check 0/4", "fusion_full_check 1/4", "fusion_full_check 2/4", "fusion_full_check 3/4"}
	for i := range want {
		wantPhases = append(wantPhases, fmt.Sprintf("fusion_change_check %d/%d", i, len(want)))
	}
	if !slices.Equal(phases, wantPhases) {
		t.Errorf("job progress = %q, want %q", phases, wantPhases)
	}
}

func TestFusionQueue_FailedComparisonIsNotDone(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	pairs := fusionDays(t, db, userID, 3)
	keys := make([]string, len(pairs))
	for i, p := range pairs {
		keys[i] = fusionPairKey(p[0], p[1])
	}
	failures, failure := 1, error(&pgconn.PgError{Code: "40P01"})
	failing := func(a, b string) error {
		if fusionPairKey(a, b) != keys[1] || failures == 0 {
			return nil
		}
		failures--
		return failure
	}

	// One transient error: only that pair is tried again, in the same job.
	compared := recordFusionCompares(h, userID, failing)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "one transient error", keys[0], keys[1], keys[1], keys[2])
	assertFusionCandidatesComplete(t, db, userID, "one transient error")

	// A lasting transient error fails the job and keeps the cache stale. The
	// next job compares only what is missing.
	if err := db.RequestFusionRescan(ctx, userID); err != nil {
		t.Fatal(err)
	}
	failures = 100
	before := storedFusionCandidates(t, db, userID)
	jobID := runFusionJob(t, h, userID)
	var status string
	if err := db.Pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("job status = %q, %v, want failed", status, err)
	}
	if state, err := db.GetFusionCacheState(ctx, userID); err != nil || !state.Stale {
		t.Fatalf("stale = %v, %v after a failed job, want true", state.Stale, err)
	}
	after := storedFusionCandidates(t, db, userID)
	if len(after) != 3 || after[keys[1]] != before[keys[1]] {
		t.Fatalf("candidates after a failed job = %v, was %v", after, before)
	}

	// A permanent error does not hold up the others. The pair keeps its row
	// and is compared again by the next job.
	failure = &pgconn.PgError{Code: "22003"}
	*compared = nil
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "permanent error", keys[1])
	if state, err := db.GetFusionCacheState(ctx, userID); err != nil || state.Stale {
		t.Fatalf("stale = %v, %v after a permanent error, want false", state.Stale, err)
	}
	if after := storedFusionCandidates(t, db, userID); after[keys[1]] != before[keys[1]] || len(after) != 3 {
		t.Fatalf("candidates after a permanent error = %v, was %v", after, before)
	}
	failures = 0
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "after the permanent error", keys[1])
}

// Saving the import settings compares only what the change concerns.
func TestFusionQueue_SavedSettings(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	pairs := fusionDays(t, db, userID, 2)
	keys := []string{fusionPairKey(pairs[0][0], pairs[0][1]), fusionPairKey(pairs[1][0], pairs[1][1])}
	compared := recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "first run", keys...)
	execFusionTestSQL(t, db, `UPDATE fusion_candidates SET dismissed_at = now() WHERE user_id = $1`, userID)

	save := func(threshold, window int) {
		body := fmt.Sprintf(`{"conflict_strategy":"skip","gps_duplicate_threshold":%d,"fusion_time_window_min":%d}`, threshold, window)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/import", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.UpdateImportSettings(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("PUT import settings = %d: %s", rr.Code, rr.Body.String())
		}
	}
	save(90, 30)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "threshold 90", keys...)
	save(90, 30)
	if state, err := db.GetFusionCacheState(context.Background(), userID); err != nil || state.Stale {
		t.Errorf("stale = %v, %v after saving the same settings, want false", state.Stale, err)
	}
	for key, c := range storedFusionCandidates(t, db, userID) {
		if !c.Dismissed {
			t.Errorf("dismissed pair %s came back", key)
		}
	}

	// A larger time window lists more pairs.
	start := time.Date(2026, 5, 20, 9, 0, 0, 0, time.UTC)
	early := insertGPSActivityWithTrack(t, db, userID, start, start, 47, 11)
	late := insertGPSActivityWithTrack(t, db, userID, start.Add(40*time.Minute), start.Add(40*time.Minute), 47, 11)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "window of 30 minutes")
	save(90, 60)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "window of 60 minutes", fusionPairKey(early, late))
	keys = append(keys, fusionPairKey(early, late))

	// The threshold is part of the fingerprint: a pass notices a change that
	// did not go through the settings page.
	execFusionTestSQL(t, db, `UPDATE users SET gps_duplicate_threshold = 80 WHERE id = $1`, userID)
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "threshold changed directly", keys...)
}

// Every value the comparison stores is part of the fingerprint, including the
// legs of a multisport recording.
func TestFusionQueue_FingerprintCoversStoredValues(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	start := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	parent := insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
	leg := insertGPSActivityWithTrack(t, db, userID, start, start.Add(time.Hour), 47, 11)
	other := insertGPSActivityWithTrack(t, db, userID, start.Add(time.Minute), start.Add(time.Hour), 47, 11)
	execFusionTestSQL(t, db, `UPDATE activities SET sport_type = 'multisport' WHERE id = $1`, parent)
	execFusionTestSQL(t, db, `UPDATE activities SET parent_id = $2 WHERE id = $1`, leg, parent)
	compared := recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	pair := fusionPairKey(parent, other)
	assertFusionCompares(t, compared, "first run", pair, fusionPairKey(leg, other))

	// Whether a value is set counts, not the value: 0, 12, 40.
	for _, column := range []string{"avg_heart_rate", "max_heart_rate", "avg_power_w", "max_power_w", "avg_cadence", "avg_temperature_c", "elevation_gain_m", "distance_m"} {
		execFusionTestSQL(t, db, `UPDATE activities SET `+column+` = 0 WHERE id = $1`, parent)
		invalidateFusionTestCache(t, db, userID)
		runFusionJob(t, h, userID)
		*compared = nil
		execFusionTestSQL(t, db, `UPDATE activities SET `+column+` = 12 WHERE id = $1`, parent)
		invalidateFusionTestCache(t, db, userID)
		runFusionJob(t, h, userID)
		assertFusionCompares(t, compared, column+" set", pair)
		execFusionTestSQL(t, db, `UPDATE activities SET `+column+` = 40 WHERE id = $1`, parent)
		invalidateFusionTestCache(t, db, userID)
		runFusionJob(t, h, userID)
		assertFusionCompares(t, compared, column+" changed")
		assertFusionCandidatesComplete(t, db, userID, column)
	}
	if err := db.ReplaceStreams(ctx, leg, fusionTestTrack(start, 48, 11)); err != nil {
		t.Fatal(err)
	}
	invalidateFusionTestCache(t, db, userID)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "stream of a leg", pair, fusionPairKey(leg, other))
	assertFusionCandidatesComplete(t, db, userID, "stream of a leg")
}

func TestFusionQueue_PassStaysWithinTheAccount(t *testing.T) {
	h, db, userID := fusionIncrementalSetup(t)
	ctx := context.Background()
	otherUser := insertTestUser(t, db.Pool)
	cleanupUserJobsAndNotifs(t, db, otherUser)
	own := fusionDays(t, db, userID, 1)
	foreign := fusionDays(t, db, otherUser, 1)
	runFusionJob(t, h, otherUser)
	before := storedFusionCandidates(t, db, otherUser)
	if len(before) != 1 {
		t.Fatalf("candidates of the other account = %d, want 1", len(before))
	}

	compared := recordFusionCompares(h, userID, nil)
	runFusionJob(t, h, userID)
	assertFusionCompares(t, compared, "own pairs only", fusionPairKey(own[0][0], own[0][1]))

	// Results that name activities of another account are not stored.
	invalidateFusionTestCache(t, db, userID)
	pass := loadFusionTestPass(t, db, userID)
	a, b := min(own[0][0], foreign[0][0]), max(own[0][0], foreign[0][0])
	pair := database.FusionPair{ActivityIDA: a, ActivityIDB: b, Fingerprint: "x"}
	pass.Pairs = append(pass.Pairs, pair)
	if err := db.StoreFusionResults(ctx, userID, pass, []database.FusionPairResult{{Pair: pair, Candidate: &database.FusionCandidateInsert{ActivityIDA: a, ActivityIDB: b, OverlapPercent: 99}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyFusionPass(ctx, userID, pass, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.RequestFusionRescan(ctx, userID); err != nil {
		t.Fatal(err)
	}
	var mixed, foreignChecks int
	if err := db.Pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM fusion_candidates WHERE $1 IN (activity_id_a, activity_id_b) AND $2 IN (activity_id_a, activity_id_b)),
		       (SELECT count(*) FROM fusion_pair_checks WHERE user_id = $3)`,
		uuid.MustParse(a), uuid.MustParse(b), otherUser).Scan(&mixed, &foreignChecks); err != nil {
		t.Fatal(err)
	}
	if after := storedFusionCandidates(t, db, otherUser); mixed != 0 || foreignChecks != 1 || !maps.Equal(before, after) {
		t.Errorf("mixed=%d foreign checks=%d candidates %v, was %v", mixed, foreignChecks, after, before)
	}
}
