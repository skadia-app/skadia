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
	processed, failed, err := f.h.runBulkRecompute(ctx, f.userID, filter, map[string]bool{"metrics": true, "streams": true}, r)
	if err != nil || processed != 1 || failed != 0 {
		t.Fatalf("processed=%d failed=%d err=%v", processed, failed, err)
	}
	_, params := r.message(t)
	skipped, _ := params["skipped_stages"].(map[string]any)
	if params["partial"] != 1.0 || skipped["streams"] != 1.0 || len(skipped) != 1 {
		t.Fatalf("partial processing not recorded: %v", params)
	}
	assertWindow(t, "stored", f.windowState(t, id), editWindowBase, editWindowBase.Add(30*time.Minute))
	processed, failed, err = f.h.runBulkRecompute(ctx, f.userID, filter, nil, r)
	_, params = r.message(t)
	skipped, _ = params["skipped_stages"].(map[string]any)
	if err != nil || processed != 1 || failed != 0 || params["partial"] != 1.0 || skipped["streams"] != 1.0 || skipped["metrics"] != nil || skipped["best_efforts"] != nil {
		t.Fatalf("default replay counts=%v: %v", params, err)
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
	h.runMultisportRecompute(job, parent, user, children, map[string]bool{"metrics": true, "streams": true})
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
