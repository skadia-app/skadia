package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Boxes of the synthetic test areas (no real places).
var (
	recomputeBoxP = [4]float64{10, 10, 11, 11}
	recomputeBoxQ = [4]float64{20, 20, 21, 21}
)

// recomputeActivitySeq gives every test activity its own start time.
var recomputeActivitySeq atomic.Int64

type recomputeFixture struct {
	pool *pgxpool.Pool
	h    *Handler
}

func newRecomputeFixture(t *testing.T) recomputeFixture {
	t.Helper()
	pool := fusionTestPool(t)
	return recomputeFixture{pool: pool, h: newTestHandler(t, pool)}
}

// user inserts a user; its schedules and jobs are removed before the user.
func (f recomputeFixture) user(t *testing.T) string {
	t.Helper()
	userID := insertTestUser(t, f.pool)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = f.pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = f.pool.Exec(ctx, `DELETE FROM task_schedules WHERE user_id = $1::uuid`, userID)
	})
	return userID
}

// activity inserts an activity without an original file; at is its start
// point (lon, lat), nil for none.
func (f recomputeFixture) activity(t *testing.T, userID string, at *[2]float64) string {
	t.Helper()
	ctx := context.Background()
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Duration(recomputeActivitySeq.Add(1)) * time.Hour)
	a, err := f.h.DB.InsertActivity(ctx, userID, &model.ActivityData{
		SportType: "cycling",
		StartedAt: start,
		EndedAt:   start.Add(30 * time.Minute),
		FileHash:  uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}
	if at != nil {
		if _, err := f.pool.Exec(ctx,
			`UPDATE activities SET start_location = ST_SetSRID(ST_MakePoint($2, $3), 4326) WHERE id = $1`,
			a.ID, at[0], at[1]); err != nil {
			t.Fatalf("set start: %v", err)
		}
	}
	return a.ID
}

// insertMapDataArea inserts an area whose map data is imported.
func insertMapDataArea(t *testing.T, pool *pgxpool.Pool, box [4]float64) string {
	t.Helper()
	id := geodata.RectangleIDPrefix + uuid.NewString()[:8]
	if err := geodata.InsertAreaRow(context.Background(), pool, geodata.Area{
		ID: id, Kind: geodata.AreaKindBBox, Label: id, OSMGeneration: 1, EnrichedGeneration: 1,
		BBox:     geodata.BBox{MinLon: box[0], MinLat: box[1], MaxLon: box[2], MaxLat: box[3]},
		Features: []geodata.Feature{geodata.FeatureOSMData},
	}); err != nil {
		t.Fatalf("insert area: %v", err)
	}
	t.Cleanup(func() { deleteArea(t, pool, id) })
	return id
}

func deleteArea(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `DELETE FROM geo_areas WHERE id = $1`, id); err != nil {
		t.Errorf("delete area: %v", err)
	}
}

func (f recomputeFixture) run(t *testing.T, userID, params, event string) (*recordingReporter, error) {
	t.Helper()
	rep := &recordingReporter{}
	err := f.h.runRecomputeTask(context.Background(), tasks.RunContext{
		JobID: uuid.NewString(), UserID: userID,
		Params: json.RawMessage(params), Event: json.RawMessage(event), Reporter: rep,
	})
	return rep, err
}

func boxJSON(boxes ...[4]float64) string {
	b, _ := json.Marshal(boxes)
	return string(b)
}

func pointIn(b [4]float64) *[2]float64 { return &[2]float64{(b[0] + b[2]) / 2, (b[1] + b[3]) / 2} }

func wantCounts(t *testing.T, rep *recordingReporter, code string, processed, failed, total float64) {
	t.Helper()
	gotCode, params := rep.message(t)
	if gotCode != code || params["processed"] != processed || params["failed"] != failed || params["total"] != total {
		t.Fatalf("message = %q %v, want %q {processed:%v failed:%v total:%v}", gotCode, params, code, processed, failed, total)
	}
	if rep.total != int64(total) || rep.progress != int64(processed+failed) {
		t.Fatalf("reported total/progress = %d/%d, want %v/%v", rep.total, rep.progress, total, processed+failed)
	}
}

// A run recomputes the activities of its filter and ends with
// {processed, failed, total}.
func TestRecomputeTaskDB_RunSucceeds(t *testing.T) {
	f := newRecomputeFixture(t)
	user, other := f.user(t), f.user(t)
	for range 3 {
		f.activity(t, user, nil)
	}
	f.activity(t, other, nil)

	rep, err := f.run(t, user, `{"scope":["auto_title"]}`, "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	wantCounts(t, rep, recomputeMsgDone, 3, 0, 3)
}

// More than 10 % failed activities fail the run without a retry.
func TestRecomputeTaskDB_TooManyFailuresIsPermanent(t *testing.T) {
	f := newRecomputeFixture(t)
	user := f.user(t)
	for range 3 {
		f.activity(t, user, nil)
	}
	// Activities without an original file cannot be re-parsed.
	rep, err := f.run(t, user, `{"scope":["streams"]}`, "")
	if err == nil || !tasks.IsPermanent(err) || !strings.Contains(err.Error(), "3 of 3 activities failed") {
		t.Fatalf("err = %v, want permanent failure", err)
	}
	wantCounts(t, rep, recomputeMsgTooManyFailures, 0, 3, 3)
}

// A filter without matching activities completes with zero counts.
func TestRecomputeTaskDB_NoActivities(t *testing.T) {
	f := newRecomputeFixture(t)
	user := f.user(t)
	rep, err := f.run(t, user, `{"scope":["auto_title"]}`, "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	wantCounts(t, rep, recomputeMsgDone, 0, 0, 0)
}

// The box restriction also holds when ids are given.
func TestRecomputeTaskDB_BBoxWithIDs(t *testing.T) {
	f := newRecomputeFixture(t)
	user := f.user(t)
	inP := f.activity(t, user, pointIn(recomputeBoxP))
	inQ := f.activity(t, user, pointIn(recomputeBoxQ))
	f.activity(t, user, pointIn(recomputeBoxP)) // in P, but not among the ids

	rep, err := f.run(t, user, `{"scope":["auto_title"],"ids":["`+inP+`","`+inQ+`"],"bbox":`+boxJSON(recomputeBoxP)+`}`, "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	wantCounts(t, rep, recomputeMsgDone, 1, 0, 1)

	rep, err = f.run(t, user, `{"scope":["auto_title"],"bbox":`+boxJSON(recomputeBoxP)+`}`, "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	wantCounts(t, rep, recomputeMsgDone, 2, 0, 2)
}

// An event run recomputes only the activities in the changed areas, and
// with its own boxes only those in both lists.
func TestRecomputeTaskDB_EventRestrictsToChangedAreas(t *testing.T) {
	f := newRecomputeFixture(t)
	user := f.user(t)
	f.activity(t, user, pointIn(recomputeBoxP))
	f.activity(t, user, pointIn(recomputeBoxP))
	f.activity(t, user, pointIn(recomputeBoxQ))
	f.activity(t, user, nil)
	f.activity(t, f.user(t), pointIn(recomputeBoxP)) // another user's
	insertMapDataArea(t, f.pool, recomputeBoxP)
	insertMapDataArea(t, f.pool, recomputeBoxQ)

	// "lifts" is a map-data scope that needs no optional feature; without
	// originals every selected activity fails, and the total tells which
	// were selected.
	rep, err := f.run(t, user, `{"scope":["lifts"]}`, `{"bboxes":`+boxJSON(recomputeBoxP)+`}`)
	if err == nil || !tasks.IsPermanent(err) {
		t.Fatalf("err = %v, want the failure of the two selected activities", err)
	}
	wantCounts(t, rep, recomputeMsgTooManyFailures, 0, 2, 2)

	rep, err = f.run(t, user, `{"scope":["lifts"]}`, `{"bboxes":`+boxJSON(recomputeBoxP, recomputeBoxQ)+`}`)
	if err == nil {
		t.Fatal("run over P and Q succeeded, want failures")
	}
	wantCounts(t, rep, recomputeMsgTooManyFailures, 0, 3, 3)

	// Own box Q and changed area P: no activity lies in both.
	_, err = f.run(t, user, `{"scope":["lifts"],"bbox":`+boxJSON(recomputeBoxQ)+`}`, `{"bboxes":`+boxJSON(recomputeBoxP)+`}`)
	wantFinalSkip(t, err, recomputeSkipNoMatchingActivities)

	// Own boxes P and Q and changed area Q: only the activity in Q.
	rep, err = f.run(t, user, `{"scope":["lifts"],"bbox":`+boxJSON(recomputeBoxP, recomputeBoxQ)+`}`, `{"bboxes":`+boxJSON(recomputeBoxQ)+`}`)
	if err == nil {
		t.Fatal("run succeeded, want a failure")
	}
	wantCounts(t, rep, recomputeMsgTooManyFailures, 0, 1, 1)
}

// An event in an area without the user's activities is skipped for good;
// so is one for a schedule without map-data scopes.
func TestRecomputeTaskDB_EventSkips(t *testing.T) {
	f := newRecomputeFixture(t)
	user := f.user(t)
	f.activity(t, user, pointIn(recomputeBoxQ))
	insertMapDataArea(t, f.pool, recomputeBoxP)

	_, err := f.run(t, user, `{"scope":["lifts"]}`, `{"bboxes":`+boxJSON(recomputeBoxP)+`}`)
	wantFinalSkip(t, err, recomputeSkipNoMatchingActivities)
	_, err = f.run(t, user, `{"scope":["streams"]}`, `{"bboxes":`+boxJSON(recomputeBoxQ)+`}`)
	wantFinalSkip(t, err, recomputeSkipNoMatchingScope)
}

// An event waits, and its area loses the map data before the run starts: a
// recompute would replace good results with empty ones. Another area of the
// event that still has its data is recomputed, also where it overlaps the
// removed one.
func TestRecomputeTaskDB_EventIgnoresAreasWithoutMapData(t *testing.T) {
	overlapping := [4]float64{10.5, 10.5, 11.5, 11.5}
	for name, remove := range map[string]func(recomputeFixture, *testing.T, string){
		"deleted": func(f recomputeFixture, t *testing.T, id string) { deleteArea(t, f.pool, id) },
		"removal pending": func(f recomputeFixture, t *testing.T, id string) {
			if _, err := f.pool.Exec(t.Context(), `UPDATE geo_areas SET requested_ops = '{remove_osm}', desired_rev = applied_rev + 1 WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecomputeFixture(t)
			user := f.user(t)
			f.activity(t, user, &[2]float64{10.2, 10.2}) // only in P
			f.activity(t, user, &[2]float64{10.7, 10.7}) // in both
			area := insertMapDataArea(t, f.pool, recomputeBoxP)
			remove(f, t, area)

			_, err := f.run(t, user, `{"scope":["lifts"]}`, `{"bboxes":`+boxJSON(recomputeBoxP)+`}`)
			wantFinalSkip(t, err, recomputeSkipNoMatchingActivities)

			insertMapDataArea(t, f.pool, overlapping)
			rep, err := f.run(t, user, `{"scope":["lifts"]}`, `{"bboxes":`+boxJSON(recomputeBoxP, overlapping)+`}`)
			if err == nil {
				t.Fatal("run succeeded, want the failure of the selected activity without an original")
			}
			wantCounts(t, rep, recomputeMsgTooManyFailures, 0, 1, 1)
		})
	}
}

// A cancelled run stops and returns the cause, so that the scheduler does
// not count it as a success.
func TestRecomputeTaskDB_CancelReturnsCause(t *testing.T) {
	f := newRecomputeFixture(t)
	user := f.user(t)
	f.activity(t, user, nil)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(tasks.ErrCauseShutdown)
	// The listing fails on the cancelled context or the run stops before
	// dispatching; either way it reports an error.
	_, _, err := f.h.runBulkRecompute(ctx, user, database.ReprocessFilter{Scope: []string{"auto_title"}}, planForTest(t, f.h, map[string]bool{"auto_title": true}), &recordingReporter{})
	if err == nil {
		t.Fatal("cancelled run returned nil")
	}
}

// startRecomputeEngine installs a scheduler engine whose catalogue holds
// the bulk recompute of f.h; its loops do not run, so started runs wait.
func startRecomputeEngine(t *testing.T, f recomputeFixture) *tasks.Engine {
	t.Helper()
	cat := tasks.NewCatalog()
	cat.Register(f.h.RecomputeTaskDefinition())
	return startTestEngine(t, f.pool, cat, tasks.Hooks{})
}

func decodeBody(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

// The start goes through the scheduler; a second start while the first
// waits is refused; the status endpoint reports per user.
func TestRecomputeTaskDB_StartAndStatus(t *testing.T) {
	f := newRecomputeFixture(t)
	startRecomputeEngine(t, f)
	u1, u2 := f.user(t), f.user(t)
	const startPath, statusPath = "/api/v1/activities/recompute-all", "/api/v1/activities/recompute-status"

	rec := recomputeRequest(t, f.h, http.MethodGet, statusPath, "", u1)
	if rec.Code != http.StatusOK || decodeBody(t, rec.Body.String())["status"] != "idle" {
		t.Fatalf("status before start = %d %s", rec.Code, rec.Body.String())
	}

	rec = recomputeRequest(t, f.h, http.MethodPost, startPath, `{"scope":["auto_title"],"sport_types":["cycling"]}`, u1)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s, want 202", rec.Code, rec.Body.String())
	}
	started := decodeBody(t, rec.Body.String())
	scheduleID, _ := started["schedule_id"].(string)
	if started["status"] != "requested" || scheduleID == "" || started["job_id"] != nil {
		t.Fatalf("start body = %v", started)
	}
	var params []byte
	var interactive bool
	if err := f.pool.QueryRow(context.Background(),
		`SELECT params, interactive FROM task_schedules WHERE id = $1::uuid AND user_id = $2::uuid AND task_key = $3`,
		scheduleID, u1, RecomputeTaskKey).Scan(&params, &interactive); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if !interactive || !strings.Contains(string(params), `"auto_title"`) || !strings.Contains(string(params), `"cycling"`) {
		t.Fatalf("schedule params = %s interactive = %v", params, interactive)
	}

	rec = recomputeRequest(t, f.h, http.MethodPost, startPath, `{"scope":["auto_title"]}`, u1)
	again := decodeBody(t, rec.Body.String())
	if rec.Code != http.StatusOK || again["status"] != "already_running" || again["schedule_id"] != scheduleID {
		t.Fatalf("second start = %d %v", rec.Code, again)
	}

	for _, target := range []string{statusPath, statusPath + "?schedule_id=" + scheduleID} {
		rec = recomputeRequest(t, f.h, http.MethodGet, target, "", u1)
		body := decodeBody(t, rec.Body.String())
		if rec.Code != http.StatusOK || body["status"] != "waiting" || body["schedule_id"] != scheduleID {
			t.Fatalf("%s = %d %v, want waiting", target, rec.Code, body)
		}
	}
	// Another user neither sees the run nor the schedule.
	rec = recomputeRequest(t, f.h, http.MethodGet, statusPath+"?schedule_id="+scheduleID, "", u2)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign schedule = %d %s, want 404", rec.Code, rec.Body.String())
	}
	rec = recomputeRequest(t, f.h, http.MethodGet, statusPath, "", u2)
	if decodeBody(t, rec.Body.String())["status"] != "idle" {
		t.Fatalf("other user status = %s, want idle", rec.Body.String())
	}

	// The run exists: the status reads it from background_jobs.
	jobID, err := f.h.DB.InsertBackgroundJob(context.Background(), u1, recomputeAllJobType, nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `
		UPDATE background_jobs
		   SET task_key = $2, schedule_id = $3::uuid, progress_current = 7,
		       metadata = jsonb_build_object('message_code', $4::text, 'params', '{"processed":5,"failed":2,"total":10}'::jsonb)
		 WHERE id = $1::uuid`, jobID, RecomputeTaskKey, scheduleID, recomputeMsgDone); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE task_schedules SET last_run_at = now(), enabled = false WHERE id = $1::uuid`, scheduleID); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{statusPath, statusPath + "?schedule_id=" + scheduleID} {
		rec = recomputeRequest(t, f.h, http.MethodGet, target, "", u1)
		body := decodeBody(t, rec.Body.String())
		if body["status"] != "running" || body["job_id"] != jobID || body["schedule_id"] != scheduleID ||
			body["processed"] != 5.0 || body["errors"] != 2.0 || body["total"] != 10.0 || body["message_code"] != recomputeMsgDone {
			t.Fatalf("%s = %v, want the running run", target, body)
		}
	}
	rec = recomputeRequest(t, f.h, http.MethodGet, statusPath, "", u2)
	if decodeBody(t, rec.Body.String())["status"] != "idle" {
		t.Fatalf("other user status = %s, want idle", rec.Body.String())
	}

	// A start while the run runs answers with the run.
	rec = recomputeRequest(t, f.h, http.MethodPost, startPath, `{"scope":["auto_title"]}`, u1)
	again = decodeBody(t, rec.Body.String())
	if rec.Code != http.StatusOK || again["status"] != "already_running" || again["job_id"] != jobID {
		t.Fatalf("start during run = %d %v", rec.Code, again)
	}

	// The run was cancelled: failed, with the scheduler's code as message.
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE background_jobs SET status = 'failed', error = 'cancelled', finished_at = now() WHERE id = $1::uuid`, jobID); err != nil {
		t.Fatal(err)
	}
	rec = recomputeRequest(t, f.h, http.MethodGet, statusPath, "", u1)
	body := decodeBody(t, rec.Body.String())
	if body["status"] != "failed" || body["message_code"] != tasks.CodeCancelled || body["finished_at"] == nil {
		t.Fatalf("status after cancel = %v", body)
	}
}

// A single-activity recompute writes its own job type, so it runs while the
// same user's bulk recompute is active.
func TestRecomputeTaskDB_SingleRecomputeDuringBulk(t *testing.T) {
	f := newRecomputeFixture(t)
	user := f.user(t)
	activityID := f.activity(t, user, nil)
	bulkID, err := f.h.DB.InsertBackgroundJob(context.Background(), user, recomputeAllJobType, nil, nil, 100)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+activityID+"/recompute?scope=streams", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", activityID)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
	ctx = context.WithValue(ctx, middleware.UserIDKey, user)
	rec := httptest.NewRecorder()
	f.h.RecomputeActivity(rec, req.WithContext(ctx))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("recompute = %d %s", rec.Code, rec.Body.String())
	}
	jobID, _ := decodeBody(t, rec.Body.String())["job_id"].(string)

	var jobType, entity string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT job_type, entity_id::text FROM background_jobs WHERE id = $1::uuid AND user_id = $2`, jobID, user).Scan(&jobType, &entity); err != nil {
		t.Fatalf("single recompute has no job row while the bulk run %s runs: %v", bulkID, err)
	}
	if jobType != "activity_recompute" || entity != activityID {
		t.Fatalf("job = %s/%s", jobType, entity)
	}
	// Wait for the background work (it fails: no original file) so that it
	// does not outlive the test's pool.
	deadline := time.Now().Add(30 * time.Second)
	for {
		var status string
		if err := f.pool.QueryRow(context.Background(), `SELECT status FROM background_jobs WHERE id = $1::uuid`, jobID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("single recompute did not finish")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The switch "after map updates" of the Werkstatt creates the event schedule
// with empty params: the recompute task offers the event, accepts {} and
// reads it as every scope without a filter.
func TestRecomputeTaskDB_EventScheduleWithEmptyParams(t *testing.T) {
	f := newRecomputeFixture(t)
	e := startRecomputeEngine(t, f)
	userID := f.user(t)
	h := tasksUserTestRouter(&TasksUserHandler{Service: e}, userID)

	rec := doTasksUser(t, h, http.MethodGet, "/api/v1/tasks", "")
	var infos []tasks.UserTaskInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &infos); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("tasks: %d %s", rec.Code, rec.Body.String())
	}
	var offered bool
	for _, ti := range infos {
		if ti.Key == RecomputeTaskKey {
			offered = len(ti.EventKeys) == 1 && ti.EventKeys[0] == RecomputeEventKey
		}
	}
	if !offered {
		t.Fatalf("recompute task does not offer %s: %s", RecomputeEventKey, rec.Body.String())
	}

	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"activities.recompute","params":{},"timing":{"kind":"event","event_key":"geodata.changed"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create event schedule: %d %s", rec.Code, rec.Body.String())
	}
	var s tasks.Schedule
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Timing.Kind != tasks.KindEvent || s.Timing.EventKey != RecomputeEventKey || !s.Enabled || s.NextRunAt != nil {
		t.Fatalf("event schedule = %s", rec.Body.String())
	}
	var stored []byte
	if err := f.pool.QueryRow(context.Background(), `SELECT params FROM task_schedules WHERE id = $1::uuid`, s.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	filter, err := parseRecomputeParams(stored)
	if err != nil {
		t.Fatalf("stored params %s: %v", stored, err)
	}
	if filter.SportTypes != nil || filter.Format != "" || filter.Before != nil || filter.After != nil ||
		filter.IDs != nil || filter.Scope != nil || filter.BBox != nil {
		t.Fatalf("stored params %s = filter %+v, want no filter", stored, filter)
	}
	if scope, err := parseRecomputeScopeValues(filter.Scope); err != nil || scope != nil {
		t.Fatalf("scope of %s = %v, %v; want all scopes", stored, scope, err)
	}
}

// A process that does not read routing tiles must not claim the bulk
// recompute while the installation has routing tiles: the processes that
// read them would compute another result. Without installed tiles it needs
// no tile volume; a process that reads tiles needs the tile volume.
func TestRecomputeTaskDB_VolumesFollowInstalledTiles(t *testing.T) {
	f := newRecomputeFixture(t)
	ctx := context.Background()
	h := &Handler{DB: f.h.DB, Config: &HandlerConfig{StorageBackend: "s3"}}
	def := h.RecomputeTaskDefinition()
	if _, err := f.pool.Exec(ctx, `DELETE FROM geo_artifacts WHERE kind = 'routing_tile' AND cell = '-89_-179'`); err != nil {
		t.Fatal(err)
	}
	var others bool
	if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM geo_artifacts WHERE kind = 'routing_tile' AND state = 'present')`).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if others {
		t.Skip("the test database records routing tiles of its own")
	}
	if vols, err := def.VolumesFn(ctx, nil); err != nil || len(vols) != 0 {
		t.Fatalf("without installed tiles = %v %v", vols, err)
	}

	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM geo_artifacts WHERE kind = 'routing_tile' AND cell = '-89_-179'`)
	})
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO geo_artifacts (kind, cell, state, origin) VALUES ('routing_tile', '-89_-179', 'present', 'build')`); err != nil {
		t.Fatal(err)
	}
	vols, err := def.VolumesFn(ctx, nil)
	if !errors.Is(err, tasks.ErrNotThisWorker) || vols != nil {
		t.Fatalf("installed tiles, none read here = %v %v, want ErrNotThisWorker", vols, err)
	}
	h.GraphManager = activeGraph(t)
	if vols, err := def.VolumesFn(ctx, nil); err != nil || !slices.Equal(vols, []string{tasks.VolumeRouting}) {
		t.Fatalf("installed tiles read here = %v %v", vols, err)
	}
	// A failed tile entry is no installed tile.
	h.GraphManager = nil
	if _, err := f.pool.Exec(ctx, `UPDATE geo_artifacts SET state = 'failed' WHERE kind = 'routing_tile' AND cell = '-89_-179'`); err != nil {
		t.Fatal(err)
	}
	if vols, err := def.VolumesFn(ctx, nil); err != nil || len(vols) != 0 {
		t.Fatalf("failed tile entry = %v %v", vols, err)
	}
}

// endedRecomputeRun inserts an ended bulk recompute run of schedule
// scheduleID (status, error, metadata as given) that started at started.
func (f recomputeFixture) endedRecomputeRun(t *testing.T, userID, scheduleID, status string, errText *string, meta string, started time.Time) string {
	t.Helper()
	jobID, err := f.h.DB.InsertBackgroundJob(context.Background(), userID, recomputeAllJobType, nil, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `
		UPDATE background_jobs
		   SET task_key = $2, schedule_id = $3::uuid, status = $4, error = $5, metadata = $6::jsonb,
		       started_at = $7::timestamptz, finished_at = $7::timestamptz + interval '1 minute'
		 WHERE id = $1::uuid`, jobID, RecomputeTaskKey, scheduleID, status, errText, meta, started); err != nil {
		t.Fatal(err)
	}
	return jobID
}

// The status reports waiting while the scheduler starts a run again by
// itself (after a shutdown, during the retry wait), for a direct start and
// for a planned schedule, and reports a run that ended without work as
// skipped with its reason.
func TestRecomputeTaskDB_StatusOfRestartsAndSkips(t *testing.T) {
	f := newRecomputeFixture(t)
	e := startRecomputeEngine(t, f)
	ctx := context.Background()
	u := f.user(t)
	const startPath, statusPath = "/api/v1/activities/recompute-all", "/api/v1/activities/recompute-status"
	status := func(target string) map[string]any {
		t.Helper()
		rec := recomputeRequest(t, f.h, http.MethodGet, target, "", u)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", target, rec.Code, rec.Body.String())
		}
		return decodeBody(t, rec.Body.String())
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	rec := recomputeRequest(t, f.h, http.MethodPost, startPath, `{"scope":["auto_title"]}`, u)
	scheduleID, _ := decodeBody(t, rec.Body.String())["schedule_id"].(string)
	if rec.Code != http.StatusAccepted || scheduleID == "" {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	byID := statusPath + "?schedule_id=" + scheduleID
	for _, target := range []string{statusPath, byID} {
		if body := status(target); body["status"] != "waiting" || body["schedule_id"] != scheduleID ||
			body["wait_reason"] != "queued" || body["due_at"] == nil {
			t.Fatalf("%s before the run = %v", target, body)
		}
	}

	// The run was stopped by a server shutdown; the scheduler starts it
	// again (the completion made the direct start due again, manual).
	shutdown := tasks.CodeShutdown
	f.endedRecomputeRun(t, u, scheduleID, "failed", &shutdown, `{}`, time.Now().Add(-time.Hour))
	exec(`UPDATE task_schedules SET last_run_at = now() - interval '1 hour', next_run_at = now(), next_trigger = 'manual'
	       WHERE id = $1::uuid`, scheduleID)
	for _, target := range []string{statusPath, byID} {
		if body := status(target); body["status"] != "waiting" || body["schedule_id"] != scheduleID || body["wait_reason"] != "queued" {
			t.Fatalf("%s after a shutdown = %v", target, body)
		}
	}

	// The run failed and waits an hour for its retry.
	boom := "boom"
	f.endedRecomputeRun(t, u, scheduleID, "failed", &boom, `{}`, time.Now().Add(-30*time.Minute))
	exec(`UPDATE task_schedules SET next_run_at = now() + interval '1 hour', next_trigger = 'retry', retry_attempt = 1,
	       last_status = 'failed' WHERE id = $1::uuid`, scheduleID)
	for _, target := range []string{statusPath, byID} {
		body := status(target)
		due, _ := time.Parse(time.RFC3339Nano, body["due_at"].(string))
		if body["status"] != "waiting" || body["wait_reason"] != "retry" || time.Until(due) < 50*time.Minute {
			t.Fatalf("%s during the retry wait = %v", target, body)
		}
	}

	// The retry failed for good: the direct start is disabled; the failure shows.
	f.endedRecomputeRun(t, u, scheduleID, "failed", &boom, `{}`, time.Now().Add(-20*time.Minute))
	exec(`UPDATE task_schedules SET enabled = false, next_run_at = NULL, next_trigger = NULL, retry_attempt = 0
	       WHERE id = $1::uuid`, scheduleID)
	for _, target := range []string{statusPath, byID} {
		if body := status(target); body["status"] != "failed" || body["schedule_id"] != scheduleID {
			t.Fatalf("%s after the final failure = %v", target, body)
		}
	}

	// A planned schedule whose run waits for its retry: the latest status
	// is waiting with that schedule.
	planned, err := e.CreateUserSchedule(ctx, u, tasks.CreateScheduleInput{
		TaskKey: RecomputeTaskKey, Params: json.RawMessage(`{"scope":["auto_title"]}`),
		Timing: tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqMonthly, Day: 1, Time: "03:00"},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.endedRecomputeRun(t, u, planned.ID, "failed", &boom, `{}`, time.Now().Add(-10*time.Minute))
	exec(`UPDATE task_schedules SET last_run_at = now() - interval '10 minutes', next_run_at = now() + interval '50 minutes',
	       next_trigger = 'retry', retry_attempt = 1 WHERE id = $1::uuid`, planned.ID)
	if body := status(statusPath); body["status"] != "waiting" || body["schedule_id"] != planned.ID || body["wait_reason"] != "retry" {
		t.Fatalf("latest during a planned retry = %v", body)
	}
	// Its regular next time is no wait: the latest run shows.
	exec(`UPDATE task_schedules SET next_trigger = NULL, retry_attempt = 0 WHERE id = $1::uuid`, planned.ID)
	if body := status(statusPath + "?schedule_id=" + planned.ID); body["status"] != "failed" {
		t.Fatalf("planned schedule after its final failure = %v", body)
	}

	// A run that ended without work.
	skipped := f.endedRecomputeRun(t, u, planned.ID, "completed", nil,
		`{"skipped": true, "skip_reason": "no_matching_activities"}`, time.Now().Add(-time.Minute))
	for _, target := range []string{statusPath, statusPath + "?schedule_id=" + planned.ID} {
		if body := status(target); body["status"] != "skipped" || body["job_id"] != skipped ||
			body["message_code"] != "no_matching_activities" || body["schedule_id"] != planned.ID {
			t.Fatalf("%s after a skipped run = %v", target, body)
		}
	}
	exec(`UPDATE task_schedules SET enabled=false, next_run_at=NULL, disabled_run_requested_at=now() WHERE id=$1::uuid`, planned.ID)
	if body := status(statusPath + "?schedule_id=" + planned.ID); body["status"] != "waiting" || body["wait_reason"] != "queued" || body["due_at"] == nil {
		t.Fatalf("disabled pending schedule = %v", body)
	}

}
