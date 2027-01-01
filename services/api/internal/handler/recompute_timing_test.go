package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func (f sportFlowFixture) checkTimer(t *testing.T, id string, want int) {
	t.Helper()
	var got int
	if err := f.pool.QueryRow(t.Context(), "SELECT COALESCE(timer_time_s,-1) FROM activities WHERE id=$1", id).Scan(&got); err != nil || got != want {
		t.Fatalf("timer=%d (missing=-1), want %d: %v", got, want, err)
	}
}

func (f sportFlowFixture) splitAt(t *testing.T, id string, at time.Time) string {
	t.Helper()
	var resp struct {
		ID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(f.postEdit(t, "split", id, map[string]string{"split_at": at.Format(time.RFC3339Nano)}), &resp); err != nil || resp.ID == "" {
		t.Fatalf("missing second part: %v", err)
	}
	return resp.ID
}

func TestRecomputeTimingLegacySplit(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	raw := bytes.Replace(buildEditWindowTCX(), []byte(">1500<"), []byte(">1800<"), 1)
	id := f.importedFile(t, "tcx", raw)
	to := editWindowBase.Add(25 * time.Minute)
	f.postEdit(t, "trim", id, map[string]string{"trim_end": to.Format(time.RFC3339)})
	if _, err := f.pool.Exec(ctx, "UPDATE activities SET original_file_format=NULL,timer_time_s=NULL WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	cut := editWindowBase.Add(15*time.Minute + 5*time.Second)
	second := f.splitAt(t, id, cut)
	assertWindow(t, "first", f.windowState(t, id), editWindowBase, cut)
	assertWindow(t, "second", f.windowState(t, second), cut, to)
	f.checkTimer(t, id, 905)
	f.checkTimer(t, second, 595)
	if _, err := f.pool.Exec(ctx, "UPDATE activities SET timer_time_s=NULL WHERE id=$1", second); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.reprocess(t, id, "metrics")
		f.reprocess(t, second, "metrics")
		f.checkTimer(t, id, 905)
		f.checkTimer(t, second, 595)
		assertWindow(t, "second replay", f.windowState(t, second), cut, to)
	}
	third := f.splitAt(t, second, editWindowBase.Add(20*time.Minute))
	f.reprocess(t, third, "metrics")
	f.checkTimer(t, third, 300)
}

func TestRecomputeTimingUnsampledTail(t *testing.T) {
	f := newEditWindowFixture(t)
	raw := bytes.Replace(buildEditWindowTCX(), []byte("</Activity>"), []byte(`<Lap StartTime="2021-06-13T09:30:00Z"><TotalTimeSeconds>600</TotalTimeSeconds></Lap></Activity>`), 1)
	id := f.importedFile(t, "tcx", raw)
	to := editWindowBase.Add(30 * time.Minute)
	f.postEdit(t, "trim", id, map[string]string{"trim_end": to.Format(time.RFC3339)})
	for range 2 {
		assertWindow(t, "trim", f.windowState(t, id), editWindowBase, to)
		f.checkTimer(t, id, 1500)
		f.reprocess(t, id, "metrics")
		assertWindow(t, "replay", f.windowState(t, id), editWindowBase, to)
	}
}

func TestRecomputeTimingRepairsTransitionsAndLap(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	id := f.importedFile(t, "tcx", buildEditWindowTCX())
	f.reprocess(t, id, "details")
	var lapID string
	if err := f.pool.QueryRow(ctx, "UPDATE activity_laps SET total_timer_time_s=44 WHERE activity_id=$1 RETURNING id", id).Scan(&lapID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO activity_events(activity_id,timestamp,event,event_type)
		VALUES($1,$2,0,4),($1,$2,7,0)`, id, editWindowBase.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Force the activity UPDATE to fail after repairing the lap and events.
	original, err := f.h.loadRecomputeOriginal(ctx, id, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	original.data.SportType = "invalid\x00sport"
	run := activityRecompute{h: f.h, userID: f.userID, activityID: id, scope: recomputeScopeFlags{doMetrics: true}}
	if err := run.updateMetrics(ctx, original, false); err == nil {
		t.Fatal("expected invalid text in the parser metrics to abort the write")
	}
	var rolledBack bool
	if err := f.pool.QueryRow(ctx, `SELECT total_timer_time_s=44 AND EXISTS (
		SELECT FROM activity_events WHERE activity_id=$2 AND event=0
	) FROM activity_laps WHERE id=$1`, lapID, id).Scan(&rolledBack); err != nil || !rolledBack {
		t.Fatalf("timing evidence changed despite failed metrics: %v", err)
	}
	for range 2 {
		f.reprocess(t, id, "metrics")
		var timer float64
		if err := f.pool.QueryRow(ctx, "SELECT total_timer_time_s FROM activity_laps WHERE id=$1", lapID).Scan(&timer); err != nil || timer != 1500 {
			t.Fatalf("retained lap timer=%v, err=%v", timer, err)
		}
		events, err := f.h.DB.GetOwnedActivityEvents(ctx, f.userID, id, 10, 0)
		if err != nil || len(events) != 1 || events[0].Event != 7 {
			t.Fatalf("events=%v err=%v", events, err)
		}
	}
}

func TestRecomputeTimingStoredPartial(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	id := f.importedActivity(t)
	if _, err := f.pool.Exec(ctx, "UPDATE activities SET file_id=NULL,elapsed_time_s=12 WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	r := &recordingReporter{}
	filter := database.ReprocessFilter{IDs: []string{id}}
	processed, failed, err := f.h.runBulkRecompute(ctx, f.userID, filter, planForTest(t, f.h, map[string]bool{"metrics": true, "streams": true}), r)
	if err != nil || processed != 1 || failed != 0 {
		t.Fatalf("processed=%d failed=%d err=%v", processed, failed, err)
	}
	_, params := r.message(t)
	skipped, _ := params["skipped_stages"].(map[string]any)
	if params["partial"] != 1.0 || skipped["streams"] != 1.0 || len(skipped) != 1 {
		t.Fatalf("partial processing not recorded: %v", params)
	}
	assertWindow(t, "stored", f.windowState(t, id), editWindowBase, editWindowBase.Add(30*time.Minute))
	processed, failed, err = f.h.runBulkRecompute(ctx, f.userID, filter, planForTest(t, f.h, nil), r)
	_, params = r.message(t)
	skipped, _ = params["skipped_stages"].(map[string]any)
	if err != nil || processed != 1 || failed != 0 || params["partial"] != 1.0 || skipped["streams"] != 1.0 || skipped["metrics"] != nil || skipped["best_efforts"] != nil {
		t.Fatalf("default replay counts=%v: %v", params, err)
	}
}

func TestRecomputeTimingWithoutIndependentEndPreservesAmbiguousWindow(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	for _, detached := range []bool{false, true} {
		id := f.importedActivity(t)
		if _, err := f.pool.Exec(ctx, "UPDATE activities SET file_id=NULL, ended_at=NULL, elapsed_time_s=1800 WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
		if detached {
			if _, err := f.pool.Exec(ctx, `INSERT INTO activity_streams(activity_id,time)
				VALUES ($1,$2)`, id, editWindowBase.Add(48*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		info, err := f.h.DB.GetActivityReprocessInfo(ctx, id)
		if err != nil || info == nil {
			t.Fatalf("read fixture timing: %v", err)
		}
		updated, err := f.h.DB.ReprocessStoredTimes(ctx, f.userID, id, info.ReprocessOriginal, nil)
		if err != nil || updated == detached {
			t.Fatalf("detached=%v, updated=%v, err=%v", detached, updated, err)
		}
		var end *time.Time
		var elapsed int
		if err := f.pool.QueryRow(ctx, "SELECT ended_at,elapsed_time_s FROM activities WHERE id=$1", id).Scan(&end, &elapsed); err != nil {
			t.Fatal(err)
		}
		if elapsed != 1800 || detached && end != nil ||
			!detached && (end == nil || !end.Equal(editWindowBase.Add(30*time.Minute))) {
			t.Fatalf("detached=%v, ended_at=%v, elapsed=%d", detached, end, elapsed)
		}
	}
}

func TestRecomputeTimingSplitStop(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	ctx := t.Context()
	if _, err := f.pool.Exec(ctx, "UPDATE activities SET file_id=NULL WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO activity_events(activity_id,timestamp,event,event_type)
		SELECT $1,$2::timestamptz+n*interval '1 minute',0,kind FROM (VALUES(3,4),(5,0),(12,4),(24,0)) e(n,kind)`, id, editWindowBase); err != nil {
		t.Fatal(err)
	}
	cut := editWindowBase.Add(20 * time.Minute)
	second := f.splitAt(t, id, cut)
	for _, part := range []string{id, second} {
		events, err := f.h.DB.GetOwnedActivityEvents(ctx, f.userID, part, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		if part == id && len(events) != 3 || part == second && (len(events) != 2 || !events[0].Timestamp.Equal(cut) || events[0].EventType != 4) {
			t.Fatalf("unexpected split events: %+v", events)
		}
		f.checkTimer(t, part, -1)
	}
}

func TestRecomputeTimingMetricsRefreshLongestDuration(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	f.h.BestEfforts = &bestefforts.Service{Store: f.h.DB}
	for range 2 {
		if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET elapsed_time_s=44 WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(t.Context(), `UPDATE best_efforts SET value_numeric=44 WHERE activity_id=$1 AND category='sup_longest_duration'`, id); err != nil {
			t.Fatal(err)
		}
		f.reprocess(t, id, "metrics")
		var duration float64
		if err := f.pool.QueryRow(t.Context(), `SELECT value_numeric FROM best_efforts WHERE activity_id=$1 AND category='sup_longest_duration'`, id).Scan(&duration); err != nil || duration != 1800 {
			t.Fatalf("longest duration=%v, err=%v", duration, err)
		}
	}
}

func TestRecomputeTimingAmbiguousDeviceTimer(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedFile(t, "tcx", buildEditWindowTCX())
	f.checkTimer(t, id, 1500)
	second := f.splitAt(t, id, editWindowBase.Add(10*time.Minute))
	for _, part := range []string{id, second} {
		f.checkTimer(t, part, -1)
		f.reprocess(t, part, "metrics")
		f.checkTimer(t, part, -1)
	}
}

func TestRecomputeTimingSplitRetainsSourceIdentity(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	id := f.importedFile(t, "tcx", bytes.Replace(buildEditWindowTCX(), []byte(">1500<"), []byte(">1800<"), 1))
	info, err := f.h.DB.GetActivityReprocessInfo(ctx, id)
	if err != nil || info == nil {
		t.Fatalf("source: %v", err)
	}
	f.fs.mu.Lock()
	raw := f.fs.blobs[info.FileID]
	delete(f.fs.blobs, info.FileID)
	f.fs.mu.Unlock()
	if _, err := f.pool.Exec(ctx, "UPDATE activities SET timer_time_s=NULL WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	second := f.splitAt(t, id, editWindowBase.Add(10*time.Minute))
	f.checkTimer(t, second, -1)
	f.fs.mu.Lock()
	f.fs.blobs[info.FileID] = raw
	f.fs.mu.Unlock()
	f.reprocess(t, second, "metrics")
	f.checkTimer(t, second, 1200)
	// A replacement GPX at the same timestamps has no device timer.
	// It must never become the split's new source.
	replacement := f.importedActivity(t)
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id=(SELECT file_id FROM activities WHERE id=$2)
		WHERE id=$1`, id, replacement); err != nil {
		t.Fatal(err)
	}
	f.reprocess(t, second, "metrics")
	f.checkTimer(t, second, 1200)
	if _, err := f.pool.Exec(ctx, "DELETE FROM activities WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	f.reprocess(t, second, "metrics")
	f.checkTimer(t, second, 1200)
}

func TestRecomputeTimingDiscardSecondTrim(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedFile(t, "tcx", bytes.Replace(buildEditWindowTCX(), []byte(">1500<"), []byte(">1800<"), 1))
	cut := editWindowBase.Add(10 * time.Minute)
	second := f.splitAt(t, id, cut)
	whole := f.windowState(t, second)
	f.postEdit(t, "trim", second, map[string]string{"trim_end": cut.Add(5 * time.Minute).Format(time.RFC3339)})
	f.reprocess(t, second, "metrics")
	f.checkTimer(t, second, 300)
	f.discardEdits(t, second)
	f.checkTimer(t, second, 1200)
	if got := f.windowState(t, second); !sameWindowState(whole, got) {
		t.Fatalf("discard did not restore the second part: got %+v, want %+v", got, whole)
	}
}

func TestRecomputeTimingSplitExcludesDetachedRecords(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedFile(t, "tcx", buildEditWindowTCX())
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO activity_streams(activity_id,time,heart_rate) VALUES ($1,$2,119),($1,$3,120)`, id, editWindowBase.Add(-time.Hour), editWindowBase.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), "UPDATE activities SET stream_time_min=$2,stream_time_max=$3 WHERE id=$1", id, editWindowBase.Add(-time.Hour), editWindowBase.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	cut := editWindowBase.Add(10 * time.Minute)
	second := f.splitAt(t, id, cut)
	assertWindow(t, "first", f.windowState(t, id), editWindowBase, cut)
	assertWindow(t, "second", f.windowState(t, second), cut, editWindowBase.Add(30*time.Minute))
	f.reprocess(t, second, "metrics")
	var outside int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM activity_streams WHERE activity_id=$1 AND time>$2", second, editWindowBase.Add(30*time.Minute)).Scan(&outside); err != nil || outside != 0 {
		t.Fatalf("detached points=%d: %v", outside, err)
	}
}

func TestRecomputeTimingFilelessSplitDiscard(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	if _, err := f.pool.Exec(t.Context(), "UPDATE activities SET file_id=NULL WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	cut := editWindowBase.Add(10 * time.Minute)
	second := f.splitAt(t, id, cut)
	f.postEdit(t, "trim", second, map[string]string{"trim_end": cut.Add(5 * time.Minute).Format(time.RFC3339)})
	f.discardEdits(t, second)
	assertWindow(t, "second", f.windowState(t, second), cut, editWindowBase.Add(30*time.Minute))
}

func TestRecomputeTimingMultisportPartial(t *testing.T) {
	h, user, parent, _ := newRecorderMultisport(t)
	ctx := t.Context()
	if _, err := h.DB.Pool.Exec(ctx, "UPDATE activities SET file_id=NULL,file_hash=NULL,elapsed_time_s=900,ended_at=started_at + interval '15 minutes' WHERE id=$1 OR parent_id=$1", parent); err != nil {
		t.Fatal(err)
	}
	children, err := h.DB.GetChildActivities(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	job, err := h.DB.InsertBackgroundJob(ctx, user, "recompute_multisport", &parent, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	h.runMultisportRecompute(t.Context(), job, parent, user, children, planForTest(t, h, map[string]bool{"metrics": true, "streams": true}))
	var partial int
	if err := h.DB.Pool.QueryRow(ctx, `SELECT (metadata->'params'->'skipped_stages'->>'streams')::int FROM background_jobs WHERE id=$1`, job).Scan(&partial); err != nil || partial != 2 {
		t.Fatalf("missing partial stages %d: %v", partial, err)
	}
}

// The job of a single activity reports skipped stages under the keys that
// multisport and bulk runs use.
func TestRecomputeTimingSinglePartial(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	id := f.importedActivity(t)
	if _, err := f.pool.Exec(ctx, "UPDATE activities SET file_id=NULL WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+id+"/recompute?scope=metrics&scope=streams", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	f.h.RecomputeActivity(w, req)
	var started struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &started); err != nil || w.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var status, params string
	for deadline := time.Now().Add(30 * time.Second); status != "completed" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := f.pool.QueryRow(ctx, `SELECT status, COALESCE(metadata->>'params', '') FROM background_jobs WHERE id=$1`, started.JobID).Scan(&status, &params); err != nil {
			t.Fatal(err)
		}
	}
	if status != "completed" || params != `{"partial": 1, "skipped_stages": {"streams": 1}}` {
		t.Fatalf("job %s with params %s", status, params)
	}
}

func TestRecomputeTimingDetectsChangedSplitBytes(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	raw := buildEditWindowTCX()
	id := f.importedFile(t, "tcx", raw)
	var file string
	if err := f.pool.QueryRow(ctx, "UPDATE activities SET file_hash=$2 WHERE id=$1 RETURNING file_id", id, fmt.Sprintf("%x", sha256.Sum256(raw))).Scan(&file); err != nil {
		t.Fatal(err)
	}
	second := f.splitAt(t, id, editWindowBase.Add(10*time.Minute))
	f.fs.mu.Lock()
	f.fs.blobs[file] = bytes.Replace(raw, []byte(">1500<"), []byte(">1800<"), 1)
	f.fs.mu.Unlock()
	if err := f.h.reprocessActivity(ctx, second, f.userID, map[string]bool{"metrics": true}, 0, false, nil); err == nil {
		t.Error("accepted replacement bytes under the original identity")
	}
	f.checkTimer(t, second, -1)
}

// recordedValues reads every value a trim rewrites.
func (f sportFlowFixture) recordedValues(t *testing.T, id string) string {
	t.Helper()
	var got string
	if err := f.pool.QueryRow(t.Context(), `SELECT json_build_array(started_at, ended_at, elapsed_time_s, timer_time_s,
		moving_time_s, distance_m, elevation_gain_m, elevation_loss_m, avg_speed_ms, max_speed_ms,
		avg_heart_rate, max_heart_rate, avg_power_w, avg_cadence, avg_temperature_c,
		ST_AsText(start_location), ST_AsText(end_location))::text FROM activities WHERE id=$1`, id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// The values of an activity without a file cannot be read again, so they
// need not match what its points would give.
func (f sportFlowFixture) filelessActivity(t *testing.T) string {
	t.Helper()
	id := f.importedActivity(t)
	if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET file_id=NULL, started_at=started_at - interval '1 minute',
		elapsed_time_s=1860, timer_time_s=1700, moving_time_s=1650, distance_m=12345, elevation_gain_m=77,
		avg_speed_ms=7.5, max_speed_ms=15, avg_heart_rate=NULL, max_heart_rate=181 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), "DELETE FROM activity_value_decisions WHERE activity_id=$1", id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDiscardTrimRestoresFilelessValues(t *testing.T) {
	at := func(minute int) string {
		return editWindowBase.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339)
	}
	f := newEditWindowFixture(t)
	id := f.filelessActivity(t)
	want := f.recordedValues(t, id)
	f.postEdit(t, "trim", id, map[string]string{"trim_end": at(20)})
	f.postEdit(t, "trim", id, map[string]string{"trim_start": at(5)})
	assertWindow(t, "trimmed", f.windowState(t, id), editWindowBase.Add(5*time.Minute), editWindowBase.Add(20*time.Minute))
	f.discardEdits(t, id)
	if got := f.recordedValues(t, id); got != want {
		t.Fatalf("after discard:\n got %s\nwant %s", got, want)
	}

	// Replacing the trim keeps what the first one saw.
	bound := func(minute int) *time.Time { return new(editWindowBase.Add(time.Duration(minute) * time.Minute)) }
	for _, bounds := range [][2]*time.Time{{bound(3), bound(12)}, {bound(8), nil}, {nil, nil}} {
		if _, err := f.h.recordTrim(t.Context(), id, f.userID, bounds[0], bounds[1], activityedit.TrimReplace); err != nil {
			t.Fatal(err)
		}
		if bounds[0] != nil && bounds[1] == nil {
			assertWindow(t, "open end", f.windowState(t, id), *bounds[0], editWindowBase.Add(30*time.Minute))
		}
	}
	if got := f.recordedValues(t, id); got != want {
		t.Fatalf("after removing the draft trim:\n got %s\nwant %s", got, want)
	}
}

func TestDiscardTrimKeepsLaterSplit(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.filelessActivity(t)
	start := f.windowState(t, id).startedAt
	f.postEdit(t, "trim", id, map[string]string{"trim_start": editWindowBase.Add(5 * time.Minute).Format(time.RFC3339)})
	cut := editWindowBase.Add(15 * time.Minute)
	f.splitAt(t, id, cut)
	// A trim recorded after the split still carries the first original.
	if _, err := f.h.recordTrim(t.Context(), id, f.userID, new(editWindowBase.Add(7*time.Minute)), nil, activityedit.TrimReplace); err != nil {
		t.Fatal(err)
	}
	f.discardEdits(t, id)
	got := f.windowState(t, id)
	assertWindow(t, "first part", got, start, cut)
	if got.distance <= 0 || got.distance >= 12345 {
		t.Fatalf("distance of the first part = %v", got.distance)
	}
	f.checkTimer(t, id, -1)
}

// Trims recorded before their original values were stored fall back to the
// retained points.
func TestDiscardLegacyTrimUsesRetainedPoints(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	want := f.windowState(t, id)
	if _, err := f.pool.Exec(t.Context(), "UPDATE activities SET file_id=NULL WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	f.postEdit(t, "trim", id, map[string]string{"trim_end": editWindowBase.Add(10 * time.Minute).Format(time.RFC3339)})
	if _, err := f.pool.Exec(t.Context(), "UPDATE activity_edits SET edit_data=edit_data-'original' WHERE activity_id=$1", id); err != nil {
		t.Fatal(err)
	}
	f.discardEdits(t, id)
	assertWindow(t, "legacy", f.windowState(t, id), want.startedAt, want.endedAt)
}

func TestRecomputeManualMultisportKeepsValues(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	var id string
	if err := f.pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,ended_at,elapsed_time_s,moving_time_s,distance_m,elevation_gain_m,total_calories,is_manual_entry)
		VALUES($1,'multisport',$2,$3,7200,6600,51500,320,1900,true) RETURNING id`, f.userID, editWindowBase, editWindowBase.Add(2*time.Hour)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	want := f.recordedValues(t, id)
	processed, failed, err := f.h.runBulkRecompute(ctx, f.userID, database.ReprocessFilter{IDs: []string{id}}, planForTest(t, f.h, map[string]bool{"metrics": true}), &recordingReporter{})
	if err != nil || processed != 1 || failed != 0 {
		t.Fatalf("bulk: processed=%d failed=%d err=%v", processed, failed, err)
	}
	if got := f.recordedValues(t, id); got != want {
		t.Fatalf("bulk:\n got %s\nwant %s", got, want)
	}
	job, err := f.h.DB.InsertBackgroundJob(ctx, f.userID, "recompute_multisport", &id, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.h.runMultisportRecompute(t.Context(), job, id, f.userID, nil, planForTest(t, f.h, map[string]bool{"metrics": true}))
	var status string
	if err := f.pool.QueryRow(ctx, "SELECT status FROM background_jobs WHERE id=$1", job).Scan(&status); err != nil || status != "completed" {
		t.Fatalf("single: status=%s err=%v", status, err)
	}
	if got := f.recordedValues(t, id); got != want {
		t.Fatalf("single:\n got %s\nwant %s", got, want)
	}
}

func TestRecomputeManualMultisportReportsSkippedStages(t *testing.T) {
	for _, withTitle := range []bool{false, true} {
		t.Run(fmt.Sprintf("auto_title=%t", withTitle), func(t *testing.T) {
			f := newEditWindowFixture(t)
			ctx := t.Context()
			var id string
			if err := f.pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,ended_at,elapsed_time_s,moving_time_s,distance_m,is_manual_entry)
				VALUES($1,'multisport',$2,$3,7200,6600,51500,true) RETURNING id`, f.userID, editWindowBase, editWindowBase.Add(2*time.Hour)).Scan(&id); err != nil {
				t.Fatal(err)
			}
			want := f.recordedValues(t, id)
			scope := map[string]bool{"metrics": true, "streams": true}
			if withTitle {
				scope["auto_title"] = true
			}
			reporter := &recordingReporter{}
			processed, failed, err := f.h.runBulkRecompute(ctx, f.userID, database.ReprocessFilter{IDs: []string{id}}, planForTest(t, f.h, scope), reporter)
			if err != nil || processed != 1 || failed != 0 {
				t.Fatalf("bulk: processed=%d failed=%d err=%v", processed, failed, err)
			}
			_, bulkParams := reporter.message(t)
			job, err := f.h.DB.InsertBackgroundJob(ctx, f.userID, "recompute_multisport", &id, nil, 1)
			if err != nil {
				t.Fatal(err)
			}
			f.h.runMultisportRecompute(t.Context(), job, id, f.userID, nil, planForTest(t, f.h, scope))
			var status string
			var rawParams []byte
			if err := f.pool.QueryRow(ctx, `SELECT status, metadata->'params' FROM background_jobs WHERE id=$1`, job).Scan(&status, &rawParams); err != nil || status != "completed" {
				t.Fatalf("single: status=%s err=%v", status, err)
			}
			var singleParams map[string]any
			if err := json.Unmarshal(rawParams, &singleParams); err != nil {
				t.Fatal(err)
			}
			for mode, params := range map[string]map[string]any{"single": singleParams, "bulk": bulkParams} {
				skipped, _ := params["skipped_stages"].(map[string]any)
				if params["partial"] != 1.0 || skipped["streams"] != 1.0 || len(skipped) != 1 {
					t.Errorf("%s: expected only streams to be skipped, got %v", mode, params)
				}
			}
			if got := f.recordedValues(t, id); got != want {
				t.Fatalf("manual values changed:\n got %s\nwant %s", got, want)
			}
		})
	}
}
