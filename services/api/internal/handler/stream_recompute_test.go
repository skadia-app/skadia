package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Stream-only recompute job tests on the synthetic hike of
// recompute_value_totals_test.go and on bare synthetic activities.

const srTTL = time.Minute

// srSetHook installs the job's fault hook for the test.
func srSetHook(t *testing.T, fn func(stage, activityID string) error) {
	t.Helper()
	streamRecomputeFaultHook = fn
	t.Cleanup(func() { streamRecomputeFaultHook = nil })
}

func (e *rvtEnv) srCleanupJobs() {
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(e.ctx, `DELETE FROM background_jobs WHERE user_id = $1`, e.userID)
	})
}

// srClaim claims the user's stream_recompute job (nil when none is
// claimable).
func (e *rvtEnv) srClaim(worker string) *database.LeaseJob {
	e.t.Helper()
	j, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, []string{database.JobTypeStreamRecompute}, srTTL)
	if err != nil {
		e.t.Fatalf("claim: %v", err)
	}
	return j
}

// srRun claims the user's job and runs it to its end; it returns the job id.
func (e *rvtEnv) srRun() string {
	e.t.Helper()
	worker := "test-worker/" + uuid.NewString()
	job := e.srClaim(worker)
	if job == nil {
		e.t.Fatal("no stream_recompute job to claim")
	}
	if err := e.h.runStreamRecomputeJob(e.ctx, job, worker, srTTL); err != nil {
		e.t.Fatalf("runStreamRecomputeJob: %v", err)
	}
	return job.ID
}

// srDrain runs jobs until none is left.
func (e *rvtEnv) srDrain() {
	e.t.Helper()
	for range 10 {
		if e.srRunningJobs() == 0 {
			return
		}
		e.srRun()
	}
	e.t.Fatal("stream_recompute jobs keep coming")
}

func (e *rvtEnv) srCount(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func (e *rvtEnv) srQueued() int {
	return e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)
}

func (e *rvtEnv) srRunningJobs() int {
	return e.srCount(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2 AND status = 'running'`,
		e.userID, database.JobTypeStreamRecompute)
}

func (e *rvtEnv) srNotifications() int {
	return e.srCount(`SELECT count(*) FROM notifications WHERE user_id = $1`, e.userID)
}

func (e *rvtEnv) srJob(id string) (status string, failed, processed int) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `
		SELECT status, COALESCE((metadata->'stream_recompute'->>'failed')::int, 0),
		       COALESCE((metadata->'stream_recompute'->>'processed')::int, 0)
		FROM background_jobs WHERE id = $1`, id).Scan(&status, &failed, &processed); err != nil {
		e.t.Fatalf("load job: %v", err)
	}
	return status, failed, processed
}

// srRows returns the rows of a query as strings.
func (e *rvtEnv) srRows(sql string, args ...any) []string {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, sql, args...)
	if err != nil {
		e.t.Fatalf("query %q: %v", sql, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			e.t.Fatal(err)
		}
		parts := make([]string, len(v))
		for i, x := range v {
			switch y := x.(type) {
			case time.Time:
				parts[i] = y.UTC().Format(time.RFC3339Nano)
			case [16]byte:
				parts[i] = uuid.UUID(y).String()
			default:
				parts[i] = fmt.Sprint(y)
			}
		}
		out = append(out, strings.Join(parts, "|"))
	}
	if rows.Err() != nil {
		e.t.Fatal(rows.Err())
	}
	return out
}

// srSnapshot is the derived state of an activity the recompute owns.
type srSnapshot struct {
	BestEfforts, Efforts, Stops, Climbs, Laps []string
	TSS, Intervals                            []string
}

func (e *rvtEnv) srSnapshot(id string) srSnapshot {
	e.t.Helper()
	return srSnapshot{
		BestEfforts: e.srRows(`SELECT category, sport_group, elapsed_time_s FROM best_efforts WHERE activity_id = $1 ORDER BY 1, 2`, id),
		Efforts: e.srRows(`SELECT segment_id, avg_speed_ms, elapsed_time_s FROM segment_efforts
			WHERE activity_id = $1 AND superseded_at IS NULL ORDER BY 1, 3`, id),
		Stops:  e.srRows(`SELECT started_at, ended_at FROM activity_stops WHERE activity_id = $1 ORDER BY 1`, id),
		Climbs: e.srRows(`SELECT start_distance_m, end_distance_m FROM activity_climbs WHERE activity_id = $1 ORDER BY 1`, id),
		Laps:   e.srRows(`SELECT lap_number, start_time, end_time FROM activity_detected_laps WHERE activity_id = $1 ORDER BY 1`, id),
		TSS:    e.srRows(`SELECT computed_tss, tss_method FROM activities WHERE id = $1`, id),
		Intervals: e.srRows(`SELECT segment_num, start_time, end_time, duration_s, avg_speed_ms, intensity
			FROM activity_intervals WHERE activity_id = $1 ORDER BY 1`, id),
	}
}

// srPoison overwrites every derived result, so a step the job skips shows
// up against the direct computation.
func (e *rvtEnv) srPoison(id string) {
	e.t.Helper()
	e.exec(`UPDATE activities SET computed_tss = -1 WHERE id = $1`, id)
	e.exec(`UPDATE best_efforts SET elapsed_time_s = elapsed_time_s + 999 WHERE activity_id = $1`, id)
	e.exec(`UPDATE segment_efforts SET avg_speed_ms = -1 WHERE activity_id = $1 AND superseded_at IS NULL`, id)
	e.exec(`DELETE FROM activity_stops WHERE activity_id = $1`, id)
	e.exec(`DELETE FROM activity_climbs WHERE activity_id = $1`, id)
	e.exec(`DELETE FROM activity_intervals WHERE activity_id = $1`, id)
	if err := e.h.DB.DeleteDetectedLaps(e.ctx, id); err != nil {
		e.t.Fatal(err)
	}
	stale := []model.DetectedLap{{LapNumber: 1, StartTime: rvtStart, EndTime: rvtStart.Add(time.Minute), ElapsedTimeS: 60}}
	if err := e.h.DB.InsertDetectedLaps(e.ctx, id, stale); err != nil {
		e.t.Fatal(err)
	}
}

// srDirect computes the derived results directly on the effective loaders.
func (e *rvtEnv) srDirect(id string) {
	e.t.Helper()
	if err := enrichment.RunStreamEnrichment(e.ctx, e.h.DB, e.userID, id, enrichment.StreamEnrichmentSettings{
		EnableStopDetection: true, EnableAscentDetection: true, EnableIntervalDetection: true,
	}); err != nil {
		e.t.Fatalf("RunStreamEnrichment: %v", err)
	}
	if err := MatchActivitySegments(e.ctx, e.h.DB, id, e.userID, "running", "", nil, rvtStart); err != nil {
		e.t.Fatalf("match segments: %v", err)
	}
	if err := DetectAndStoreLaps(e.ctx, e.h.DB, id, e.userID); err != nil {
		e.t.Fatal(err)
	}
	if err := e.h.recomputeBestEffortsAndRunningForm(e.ctx, e.userID, id, "running", true, true); err != nil {
		e.t.Fatal(err)
	}
	if err := e.h.PMC.ComputeStoredTSS(e.ctx, e.userID, id); err != nil {
		e.t.Fatal(err)
	}
}

// srDrainAndCompare runs the queued job and compares its results with the
// direct computation; it returns the job's snapshot.
func (e *rvtEnv) srDrainAndCompare(id string, derives bool, what string) srSnapshot {
	e.t.Helper()
	if n := e.srQueued(); n != 1 {
		e.t.Fatalf("%s: %d queue rows, want 1", what, n)
	}
	if n := e.srRunningJobs(); n != 1 {
		e.t.Fatalf("%s: %d running jobs, want 1", what, n)
	}
	_, meta, err := e.h.DB.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil || meta.Sources.Derives() != derives {
		e.t.Fatalf("%s: effective sources %+v (err %v), derives want %v", what, meta.Sources, err, derives)
	}
	e.srPoison(id)
	notes := e.srNotifications()
	jobID := e.srRun()
	if status, failed, processed := e.srJob(jobID); status != "completed" || failed != 0 || processed != 1 {
		e.t.Fatalf("%s: job %s failed %d processed %d, want completed 0 1", what, status, failed, processed)
	}
	if n := e.srQueued(); n != 0 {
		e.t.Fatalf("%s: %d queue rows after the job", what, n)
	}
	if n := e.srRunningJobs(); n != 0 {
		e.t.Fatalf("%s: %d running jobs after the job", what, n)
	}
	if n := e.srNotifications(); n != notes {
		e.t.Fatalf("%s: notifications %d -> %d, want none", what, notes, n)
	}
	got := e.srSnapshot(id)
	if len(got.BestEfforts) == 0 || len(got.Efforts) == 0 || len(got.Stops) != 1 || len(got.Climbs) == 0 || len(got.TSS) != 1 {
		e.t.Fatalf("%s: thin fixture: %+v", what, got)
	}
	for _, l := range got.Laps {
		if strings.HasPrefix(l, "1|"+rvtStart.UTC().Format(time.RFC3339Nano)+"|") {
			e.t.Fatalf("%s: the stale detected lap survived: %v", what, got.Laps)
		}
	}
	e.srDirect(id)
	if want := e.srSnapshot(id); fmt.Sprint(got) != fmt.Sprint(want) {
		e.t.Fatalf("%s: job results differ from the direct computation\njob:    %+v\ndirect: %+v", what, got, want)
	}
	return got
}

// A decision change through the API queues the activity; the job
// recomputes every derived result as the effective loaders give it, for
// the gps decision and after switching back to the file value.
func TestStreamRecompute_DecisionChangeRecomputesDerived(t *testing.T) {
	e, _ := newVCEnv(t)
	e.srCleanupJobs()
	e.setSwitch(true)
	e.exec(`UPDATE user_enrichment_settings SET enable_stop_detection = true, enable_ascent_detection = true,
		enable_lap_detection = true, enable_lift_detection = true WHERE user_id = $1`, e.userID)
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	e.h.BestEfforts = &bestefforts.Service{Store: e.h.DB}

	_, total := rvtTrack()
	id, _ := e.activity(rvtFITScaled(t, rvtRound(total*0.5), 0.5))
	if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "auto" {
		t.Fatalf("after import: %s/%s, want auto gps", rvtStr(r.Origin), rvtStr(r.Source))
	}
	e.ecMakeRunner()
	e.ecShelterAt(rvtStopFrom + rvtStopS/2)
	e.ecSegment(300, 1200)
	if err := e.h.DB.EnsureActivityTrack(e.ctx, id); err != nil {
		t.Fatalf("EnsureActivityTrack: %v", err)
	}
	e.srDrain()

	rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "file"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT file: %d %s", rec.Code, rec.Body.String())
	}
	e.srDrainAndCompare(id, false, "file")

	v := decodeValueCheck(t, rec).Distance.Version
	rec = e.deleteDecision(id, valuecheck.MetricDistance, quoted(v))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", rec.Code, rec.Body.String())
	}
	if d := decodeValueCheck(t, rec).Distance; d.Decision == nil || d.Decision.Origin != valuecheck.OriginAuto || d.EffectiveSource != valuecheck.SourceGPS {
		t.Fatalf("after DELETE: %+v, want auto gps", d)
	}
	gps := e.srDrainAndCompare(id, true, "auto gps")

	rec = e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "file"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT file again: %d %s", rec.Code, rec.Body.String())
	}
	file := e.srDrainAndCompare(id, false, "back to file")
	if slices.Equal(gps.BestEfforts, file.BestEfforts) || slices.Equal(gps.Climbs, file.Climbs) || slices.Equal(gps.TSS, file.TSS) {
		t.Fatalf("gps and file results agree; the fixture does not tell them apart\ngps:  %+v\nfile: %+v", gps, file)
	}
}

// The recompute loads no file: an activity without a stored original is
// recomputed like any other.
func TestStreamRecompute_WithoutStoredOriginal(t *testing.T) {
	e, _ := newVCEnv(t)
	e.srCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, fileID := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	e.srDrain()

	e.exec(`UPDATE activities SET file_id = NULL WHERE id = $1`, id)
	e.fs.mu.Lock()
	delete(e.fs.blobs, fileID)
	e.fs.mu.Unlock()

	rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "gps"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT gps: %d %s", rec.Code, rec.Body.String())
	}
	if n := e.srQueued(); n != 1 {
		t.Fatalf("%d queue rows, want 1", n)
	}
	e.exec(`DELETE FROM best_efforts WHERE activity_id = $1`, id)
	jobID := e.srRun()
	if status, failed, processed := e.srJob(jobID); status != "completed" || failed != 0 || processed != 1 {
		t.Fatalf("job %s failed %d processed %d, want completed 0 1", status, failed, processed)
	}
	if n := e.srQueued(); n != 0 {
		t.Fatalf("%d queue rows after the job", n)
	}
}

// srBare inserts activities without streams and queues them (non-bulk or
// bulk), then inserts the user's job.
func (e *rvtEnv) srBare(n int, bulk bool) []string {
	e.t.Helper()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = uuid.NewString()
		e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', $3)`,
			ids[i], e.userID, rvtStart.Add(time.Duration(i)*time.Hour))
		e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, bulk) VALUES ($1, $2, $3)`, ids[i], e.userID, bulk)
	}
	if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.userID); err != nil {
		e.t.Fatal(err)
	}
	return ids
}

// srCalls counts the recompute steps per activity.
type srCalls struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *srCalls) add(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n[id]++
	return c.n[id]
}

func (c *srCalls) get(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[id]
}

// A lost lease stops the job before its next write; the worker that takes
// the job over finishes the remaining rows; two workers never run one
// user's rows at the same time.
func TestStreamRecompute_LeaseLostAndResume(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	ids := e.srBare(3, false)
	calls := &srCalls{n: map[string]int{}}
	var jobID string
	steal := true
	srSetHook(t, func(stage, activityID string) error {
		if calls.add(activityID) == 1 && steal {
			steal = false
			e.exec(`UPDATE background_jobs SET locked_by = 'another-worker' WHERE id = $1`, jobID)
		}
		return nil
	})

	worker := "test-worker/" + uuid.NewString()
	job := e.srClaim(worker)
	if job == nil {
		t.Fatal("no job")
	}
	jobID = job.ID
	if err := e.h.runStreamRecomputeJob(e.ctx, job, worker, srTTL); !errors.Is(err, database.ErrLeaseLost) {
		t.Fatalf("run after the lease was taken: %v, want ErrLeaseLost", err)
	}
	total := 0
	for _, id := range ids {
		total += calls.get(id)
	}
	if total != 1 {
		t.Fatalf("%d steps ran, want only the one during which the lease was lost", total)
	}
	if n := e.srQueued(); n != 3 {
		t.Fatalf("%d queue rows after the lost lease, want all 3 kept", n)
	}
	var lockedBy string
	if err := e.pool.QueryRow(e.ctx, `SELECT locked_by FROM background_jobs WHERE id = $1`, jobID).Scan(&lockedBy); err != nil || lockedBy != "another-worker" {
		t.Fatalf("locked_by %q (err %v): the stopped worker wrote to the job", lockedBy, err)
	}

	// The other worker's lease ends; a new claim resumes.
	e.exec(`UPDATE background_jobs SET locked_by = NULL, lease_until = NULL WHERE id = $1`, jobID)
	if id := e.srRun(); id != jobID {
		t.Fatalf("resumed job %s, want %s", id, jobID)
	}
	if status, failed, processed := e.srJob(jobID); status != "completed" || failed != 0 || processed != 3 {
		t.Fatalf("job %s failed %d processed %d, want completed 0 3", status, failed, processed)
	}
	if n := e.srQueued(); n != 0 {
		t.Fatalf("%d queue rows after the resumed run", n)
	}
	for _, id := range ids {
		if calls.get(id) < 1 || calls.get(id) > 2 {
			t.Fatalf("activity ran %d times", calls.get(id))
		}
	}

	// Two workers at once: one holds the job, the other gets nothing.
	ids = e.srBare(3, false)
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := 0
	for range 2 {
		wg.Go(func() {
			w := "test-worker/" + uuid.NewString()
			j, err := e.h.DB.ClaimUserLeaseJob(e.ctx, w, e.userID, []string{database.JobTypeStreamRecompute}, srTTL)
			if err != nil || j == nil {
				return
			}
			mu.Lock()
			claimed++
			mu.Unlock()
			if err := e.h.runStreamRecomputeJob(e.ctx, j, w, srTTL); err != nil {
				t.Errorf("run: %v", err)
			}
		})
	}
	wg.Wait()
	if claimed != 1 {
		t.Fatalf("%d workers claimed the user's job, want 1", claimed)
	}
	for _, id := range ids {
		if n := calls.get(id); n != 1 {
			t.Fatalf("activity ran %d times with two workers, want 1", n)
		}
	}
	if n := e.srQueued(); n != 0 {
		t.Fatalf("%d queue rows left", n)
	}
}

// A failing step counts an attempt and keeps the row for the next run; the
// third failure drops it and fails the job, with a notification only when
// a single change had queued the row.
func TestStreamRecompute_FailingStep(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprintf("bulk=%v", bulk), func(t *testing.T) {
			e := newRVTEnv(t)
			e.srCleanupJobs()
			ids := e.srBare(2, bulk)
			bad, good := ids[0], ids[1]
			calls := &srCalls{n: map[string]int{}}
			srSetHook(t, func(stage, activityID string) error {
				calls.add(activityID)
				if activityID == bad {
					return errors.New("synthetic step failure")
				}
				return nil
			})
			notes := e.srNotifications()
			for attempt := 1; attempt <= 3; attempt++ {
				jobID := e.srRun()
				if n := calls.get(bad); n != attempt {
					t.Fatalf("run %d: failing activity ran %d times, want %d (once per run)", attempt, n, attempt)
				}
				status, failed, _ := e.srJob(jobID)
				var attempts int
				err := e.pool.QueryRow(e.ctx, `SELECT attempts FROM activity_derived_recompute_queue WHERE activity_id = $1`, bad).Scan(&attempts)
				if attempt < 3 {
					if status != "completed" || failed != 1 || err != nil || attempts != attempt {
						t.Fatalf("run %d: job %s failed %d, row attempts %d (err %v)", attempt, status, failed, attempts, err)
					}
					if e.srRunningJobs() != 1 {
						t.Fatalf("run %d: no job for the kept row", attempt)
					}
					continue
				}
				if status != "failed" || err == nil {
					t.Fatalf("run 3: job %s, row err %v; want failed and the row dropped", status, err)
				}
			}
			if calls.get(good) != 1 {
				t.Fatalf("succeeding activity ran %d times, want 1", calls.get(good))
			}
			if e.srRunningJobs() != 0 || e.srQueued() != 0 {
				t.Fatalf("jobs %d, queue %d after the drop", e.srRunningJobs(), e.srQueued())
			}
			want := notes + 1
			if bulk {
				want = notes
			}
			if n := e.srNotifications(); n != want {
				t.Fatalf("notifications %d, want %d", n, want)
			}
		})
	}
}

// A busy training load curve is no fault of the activity: the row must outlast
// any number of such runs, and the job pauses instead of trying again at once.
func TestStreamRecompute_BusyCurveKeepsRow(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.srBare(2, true)
	busy, calls := true, 0
	srSetHook(t, func(string, string) error {
		calls++
		if busy {
			return fmt.Errorf("recalculate PMC: %w", pmc.ErrRecalcLockTimeout)
		}
		return nil
	})
	for run := range 5 {
		e.srRun()
		if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id = $1 AND attempts = 0`, e.userID); n != 2 {
			t.Fatalf("run %d: row lost or counted as a failed attempt", run)
		}
		if calls != run+1 {
			t.Fatalf("run %d: %d activities waited for the lock, want one per run", run, calls)
		}
		if e.srRunningJobs() != 1 {
			t.Fatalf("run %d: no job for the kept rows", run)
		}
		if e.srClaim("test-worker/early") != nil {
			t.Fatalf("run %d: the job can be claimed without a pause", run)
		}
		e.exec(`UPDATE background_jobs SET lease_until = NOW() - interval '1 second' WHERE user_id = $1`, e.userID)
	}
	busy = false
	e.srDrain()
	if n := e.srQueued(); n != 0 {
		t.Fatalf("%d rows left", n)
	}
}

// The recompute never re-evaluates the governed totals (lift detection is
// off), so it cannot queue the activity again: stale totals stay stale.
func TestStreamRecompute_NoFeedbackLoop(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	id, _ := e.staleAutoGPS()
	e.exec(`UPDATE user_enrichment_settings SET enable_lift_detection = true WHERE user_id = $1`, e.userID)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)
	e.exec(`DELETE FROM background_jobs WHERE user_id = $1`, e.userID)
	e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)`, id, e.userID)
	if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.userID); err != nil {
		t.Fatal(err)
	}
	e.srRun()
	e.assertStillStale(id, "stream recompute")
	if e.srQueued() != 0 || e.srRunningJobs() != 0 {
		t.Fatalf("queue %d, jobs %d after the recompute; it queued itself again", e.srQueued(), e.srRunningJobs())
	}
}

// A running job of a deleted account ends without a notification and starts no
// new one. The rows stay, and the sweep continues with them after a restore.
func TestStreamRecompute_WaitsForDeletedAccount(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.srBare(2, false)
	e.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, e.userID)
	status, failed, processed := e.srJob(e.srRun())
	if status != "completed" || failed != 0 || processed != 0 || e.srNotifications() != 0 {
		t.Fatalf("job %s, %d failed, %d processed, %d notifications; want completed without any", status, failed, processed, e.srNotifications())
	}
	if _, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.srQueued() != 2 || e.srRunningJobs() != 0 {
		t.Fatalf("queue %d, jobs %d while the account is deleted; want 2 and 0", e.srQueued(), e.srRunningJobs())
	}

	e.exec(`UPDATE users SET deleted_at = NULL WHERE id = $1`, e.userID)
	if _, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.srDrain()
	if e.srQueued() != 0 {
		t.Fatalf("queue %d after the restore, want 0", e.srQueued())
	}
}

// A full reprocess that cannot compute the training load finishes, and the
// queue computes the load as soon as the values can be read again.
func TestReprocessQueuesFailedTrainingLoad(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	working := &pmc.Service{DB: e.h.DB}
	e.h.PMC = working
	id, _ := e.activity(rvtFIT(t, 5000))
	published := func() int {
		return e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND computed_tss > 0 AND NOT 'load' = ANY(rule_unavailable_sources)`, id)
	}

	e.h.PMC = &pmc.Service{DB: &database.DB{Pool: testdb.OpenFailing(t, "FROM training_zones")}}
	e.exec(`UPDATE activities SET fit_sport_id = 17, avg_heart_rate = 140, rule_unavailable_sources = '{load}' WHERE id = $1`, id)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)
	run := activityRecompute{h: e.h, activityID: id, userID: e.userID, scope: recomputeScopeFlags{allScope: true}}
	if err := run.enrichActivity(e.ctx, &model.ActivityData{}, 0); err != nil {
		t.Fatal(err)
	}
	if n := published(); n != 0 {
		t.Fatal("a load was stored without its thresholds")
	}
	if n := e.srQueued(); n != 1 {
		t.Fatalf("%d activities queued, want 1", n)
	}
	e.h.PMC = working
	if _, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.srRun()
	if n := published(); n != 1 || e.srQueued() != 0 {
		t.Fatalf("published loads %d, queued %d; want 1 and 0", n, e.srQueued())
	}
}

// A full reprocess marks the load as unavailable first. When it stops before the
// load is calculated, the queue does that.
func TestReprocessQueuesLoadWhenItStops(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	id, _ := e.activity(rvtFIT(t, 5000))
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)
	working := e.h.DB
	e.h.PMC = &pmc.Service{DB: working}
	e.h.DB = &database.DB{Pool: testdb.OpenFailing(t, "INSERT INTO user_enrichment_settings")}
	t.Cleanup(func() { e.h.DB = working })
	run := activityRecompute{h: e.h, activityID: id, userID: e.userID, scope: recomputeScopeFlags{allScope: true, doStreamEnrichment: true}}
	if err := run.enrichActivity(e.ctx, &model.ActivityData{HasGPS: true}, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want that of the failed read", err)
	}
	if n := e.srQueued(); n != 1 {
		t.Fatalf("%d activities queued, want 1", n)
	}
}

// The load that is there goes on counting while the queue tries to renew it,
// also after the last attempt.
func TestStreamRecompute_KeepsLoadWhenItFails(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	id := e.srBare(1, true)[0]
	e.exec(`UPDATE activities SET computed_tss = 42 WHERE id = $1`, id)
	e.h.PMC = &pmc.Service{DB: &database.DB{Pool: testdb.OpenFailing(t, "FROM training_zones")}}
	for range 3 {
		e.srRun()
	}
	if n := e.srQueued(); n != 0 {
		t.Fatalf("%d rows left after the last attempt", n)
	}
	if ok, err := e.h.DB.HasTrainingLoad(e.ctx, e.userID, id); err != nil || !ok {
		t.Errorf("the stored load no longer counts (%v)", err)
	}
}

// A multisport parent without values and time zone gets those of its legs.
func TestStreamRecompute_MultisportParentValues(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	ids := e.srBare(3, true)
	parent, legs := ids[0], ids[1:]
	e.exec(`UPDATE activities SET sport_type = 'multisport' WHERE id = $1`, parent)
	e.exec(`UPDATE activities SET parent_id = $2, timezone = 'Asia/Tokyo', distance_m = 5000, moving_time_s = 1500,
		elapsed_time_s = 1800, ended_at = started_at + interval '30 minutes' WHERE id = ANY($1)`, legs, parent)
	if _, err := e.h.recomputeStreamDerived(e.ctx, database.DerivedRecomputeItem{ActivityID: parent}, e.userID); err != nil {
		t.Fatal(err)
	}
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND timezone = 'Asia/Tokyo'
		AND distance_m = 10000 AND moving_time_s = 3000 AND elapsed_time_s = 5400`, parent); n != 1 {
		t.Error("the parent did not get the values of its legs")
	}
}

// A multisport parent has no streams. The queue renews the load it has, but
// gives none to a parent whose parts alone carry the load.
func TestStreamRecompute_MultisportParentLoad(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	e.exec(`UPDATE users SET ftp_w = 300 WHERE id = $1`, e.userID)
	ids := e.srBare(4, true)
	loaded, bare := ids[0], ids[2]
	for i, parent := range []string{loaded, bare} {
		e.exec(`UPDATE activities SET sport_type = 'multisport', fit_sport_id = 2, moving_time_s = 3600, avg_power_w = 240 WHERE id = $1`, parent)
		e.exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, ids[2*i+1], parent)
	}
	e.exec(`UPDATE activities SET computed_tss = 1 WHERE id = $1`, loaded)
	// The curve counts the legs, so only they make it due.
	for id, curve := range map[string]bool{loaded: false, bare: false, ids[1]: true} {
		if res, err := e.h.recomputeStreamDerived(e.ctx, database.DerivedRecomputeItem{ActivityID: id}, e.userID); err != nil || res.Curve != curve {
			t.Fatalf("curve due = %v, %v; want %v", res.Curve, err, curve)
		}
	}
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND computed_tss BETWEEN 63 AND 65`, loaded); n != 1 {
		t.Error("the stored load of the parent was not renewed")
	}
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND computed_tss IS NULL`, bare); n != 1 {
		t.Error("a parent without a load got one")
	}
}
