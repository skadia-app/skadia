package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// userDataFixture edits and recomputes activities through the routes on
// connections that require an account, and seeds them as the owner.
type userDataFixture struct{ sportFlowFixture }

func newUserDataFixture(t *testing.T) userDataFixture {
	t.Helper()
	f := userDataFixture{newSportFlowFixture(t)}
	pool, accounts := strict.Open(t)
	f.h.DB = &database.DB{Pool: pool, Accounts: accounts}
	return f
}

func (f userDataFixture) request(t *testing.T, serve http.HandlerFunc, method, path, id, body string) map[string]any {
	t.Helper()
	ctx := context.WithValue(dbaccount.As(t.Context(), f.userID), middleware.UserIDKey, f.userID)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	req := httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx), method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	serve(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code >= 300 {
		t.Fatalf("%s %s: status %d: %s", method, path, w.Code, w.Body)
	}
	return out
}

func (f userDataFixture) edit(t *testing.T, id, body string) {
	t.Helper()
	f.request(t, f.h.UpdateActivity, http.MethodPatch, "/api/v1/activities/"+id, id, body)
}

func (f userDataFixture) recompute(t *testing.T, id string, scope ...string) {
	t.Helper()
	path := "/api/v1/activities/" + id + "/recompute?scope=" + strings.Join(scope, "&scope=")
	job, _ := f.request(t, f.h.RecomputeActivity, http.MethodPost, path, id, "")["job_id"].(string)
	if status := waitForJobEnd(t, f.pool, job); status != "completed" {
		t.Fatalf("recompute job: %s", status)
	}
}

// sessionFIT returns a ten minute ride. set changes its session, extra
// messages come before the records.
func sessionFIT(t *testing.T, set func(*mesgdef.Session), extra ...proto.Message) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = editWindowBase
	messages := append([]proto.Message{fileID.ToMesg(nil)}, extra...)
	for off := time.Duration(0); off <= 10*time.Minute; off += 10 * time.Second {
		record := mesgdef.NewRecord(nil)
		record.Timestamp = editWindowBase.Add(off)
		record.HeartRate = 120
		messages = append(messages, record.ToMesg(nil))
	}
	session := mesgdef.NewSession(nil)
	session.StartTime, session.Timestamp = editWindowBase, editWindowBase.Add(10*time.Minute)
	session.Sport = typedef.SportCycling
	session.TotalElapsedTime, session.TotalTimerTime = 600_000, 600_000
	if set != nil {
		set(session)
	}
	messages = append(messages, session.ToMesg(nil))
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (f userDataFixture) rating(t *testing.T, id string) (feel, rpe int) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(workout_feel, -1), COALESCE(workout_rpe, -1)
		FROM activities WHERE id = $1`, id).Scan(&feel, &rpe); err != nil {
		t.Fatal(err)
	}
	return feel, rpe
}

// The feel and effort that the user entered are not in the file, or differ
// from it. A recompute only adds what the activity does not have.
func TestRecomputeKeepsFeelAndEffort(t *testing.T) {
	rated := func(s *mesgdef.Session) { s.WorkoutFeel, s.WorkoutRpe = 1, 9 }
	for _, tc := range []struct {
		name      string
		file      func(*mesgdef.Session)
		entered   string
		feel, rpe int
	}{
		{"file without values", nil, `{"workout_feel": 3, "workout_rpe": 7}`, 3, 7},
		{"file with other values", rated, `{"workout_feel": 3, "workout_rpe": 7}`, 3, 7},
		{"worst feel", rated, `{"workout_feel": 0}`, 0, 9},
		{"nothing entered", rated, "", 1, 9},
		{"no value at all", nil, "", -1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUserDataFixture(t)
			id := f.storedFile(t, "fit", sessionFIT(t, tc.file))
			if tc.entered != "" {
				f.edit(t, id, tc.entered)
			}
			for _, scope := range [][]string{{"streams", "metrics"}, {"metrics", "sport_type"}} {
				f.recompute(t, id, scope...)
				if feel, rpe := f.rating(t, id); feel != tc.feel || rpe != tc.rpe {
					t.Errorf("%v: feel %d, effort %d; want %d, %d", scope, feel, rpe, tc.feel, tc.rpe)
				}
			}
		})
	}
}

// 0 is the lowest feel, not a missing one.
func TestManualActivityKeepsLowestFeel(t *testing.T) {
	f := newUserDataFixture(t)
	dir := t.TempDir()
	f.h.ShadowFS = shadowfs.NewUnifiedShadowFS(f.h.DB.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")
	for body, want := range map[string]int{`, "workout_feel": 0`: 0, `, "workout_feel": 4`: 4, "": -1} {
		created := f.request(t, f.h.CreateManualActivity, http.MethodPost, "/api/v1/activities/manual", "",
			`{"sport_type": "cycling", "started_at": "2026-05-01T10:00:00Z", "elapsed_time_s": 3600`+body+`}`)
		id, _ := created["id"].(string)
		if feel, _ := f.rating(t, id); feel != want {
			t.Errorf("manual activity with %q: feel %d, want %d", body, feel, want)
		}
	}
}

// intervalFIT is a ride with the workout "Intervals": one step at a target
// power, which can change without the name or the number of steps.
func intervalFIT(t *testing.T, power uint32) []byte {
	t.Helper()
	workout := mesgdef.NewWorkout(nil)
	workout.WktName, workout.Sport, workout.NumValidSteps = "Intervals", typedef.SportCycling, 1
	step := mesgdef.NewWorkoutStep(nil)
	step.MessageIndex, step.WktStepName = 0, "Effort"
	step.DurationType, step.DurationValue = typedef.WktStepDurationTime, 300_000
	step.TargetType, step.TargetValue = typedef.WktStepTargetPower, power
	return sessionFIT(t, nil, workout.ToMesg(nil), step.ToMesg(nil))
}

// workout returns the workout of an activity and the target of its only step.
func (f userDataFixture) workout(t *testing.T, activityID string) (id string, target int32) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(workout_id::text, '') FROM activities WHERE id = $1`, activityID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id == "" {
		return "", 0
	}
	_, steps, _, err := f.h.DB.GetWorkout(dbaccount.As(t.Context(), f.userID), id, f.userID)
	if err != nil || len(steps) != 1 || steps[0].TargetValue == nil {
		t.Fatalf("workout of %s: steps %v, %v", activityID, steps, err)
	}
	return id, *steps[0].TargetValue
}

// A changed target gives the later ride a workout of its own. The earlier one
// keeps the targets it was ridden with.
func TestChangedWorkoutLeavesEarlierActivities(t *testing.T) {
	f := newUserDataFixture(t)
	first := f.storedFile(t, "fit", intervalFIT(t, 200))
	f.recompute(t, first, "metrics", "details")
	changed := f.storedFile(t, "fit", intervalFIT(t, 250))
	f.recompute(t, changed, "metrics", "details")
	repeated := f.storedFile(t, "fit", intervalFIT(t, 200))
	f.recompute(t, repeated, "metrics", "details")

	firstID, firstTarget := f.workout(t, first)
	changedID, changedTarget := f.workout(t, changed)
	if firstTarget != 200 || changedTarget != 250 {
		t.Errorf("targets %d and %d, want 200 and 250", firstTarget, changedTarget)
	}
	if repeatedID, _ := f.workout(t, repeated); repeatedID != firstID || firstID == changedID {
		t.Errorf("workouts %s, %s, %s: want the first and the last to be the same", firstID, changedID, repeatedID)
	}
}

// Metrics alone do not read the workout, so they must not remove it.
func TestRecomputeOfMetricsKeepsTheWorkout(t *testing.T) {
	f := newUserDataFixture(t)
	id := f.storedFile(t, "fit", intervalFIT(t, 200))
	f.recompute(t, id, "metrics", "details")
	want, _ := f.workout(t, id)
	f.recompute(t, id, "streams", "metrics")
	if got, _ := f.workout(t, id); want == "" || got != want {
		t.Errorf("workout %q after the metrics, want %q", got, want)
	}
}
