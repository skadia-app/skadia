package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// withFetches lets fetches be requested. Nothing runs them.
func (f garminFixture) withFetches() {
	f.Helper()
	def := f.h.GarminFetchTaskDefinition()
	def.VolumesFn = nil
	cat := tasks.NewCatalog()
	cat.Register(def)
	startTestEngine(f.T, f.h.DB.Pool, cat, tasks.Hooks{})
}

// wantFetch tells whether a fetch was requested since the last call.
func (f garminFixture) wantFetch(step string, want bool) {
	f.Helper()
	tag, err := f.h.DB.Pool.Exec(f.Context(), `DELETE FROM task_schedules WHERE user_id = $1 AND task_key = $2 AND next_run_at <= now()`, f.user, GarminFetchTaskKey)
	if err != nil || tag.RowsAffected() > 1 || (tag.RowsAffected() == 1) != want {
		f.Errorf("%s: %d fetches requested, %v, want one: %v", step, tag.RowsAffected(), err, want)
	}
}

func (f garminFixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.h.DB.Pool.Exec(f.Context(), sql, append([]any{f.user}, args...)...); err != nil {
		f.Fatal(err)
	}
}

func (f garminFixture) failures() (failures []garminFailureResponse) {
	f.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	f.h.GetGarminConnection(rec, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, f.user)))
	answer := struct {
		Failures *[]garminFailureResponse `json:"failures"`
	}{&failures}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || failures == nil {
		f.Fatalf("no list of failures: %v, %s", err, rec.Body)
	}
	return failures
}

// Every action of the account that leaves something to fetch starts it.
func TestGarminActionsStartFetch(t *testing.T) {
	f := newGarminFixture(t)
	f.withFetches()
	f.garmin.Set(garminKey, garminRide(1, 5, "2026-05-01"))
	f.call(f.h.FetchGarmin, "", http.StatusNotFound, "garmin_not_connected")
	f.call(f.h.RetryGarminFailures, "", http.StatusNotFound, "garmin_not_connected")
	c := f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`","since":"2026-05-01"}`, http.StatusCreated, "").Connection
	f.call(f.h.FetchGarmin, "", http.StatusOK, "")
	if f.wantFetch("not confirmed", false); c.NextFetchAt != nil || c.Counts != nil || len(f.failures()) != 0 {
		t.Errorf("connected: %+v", c)
	}
	if found := f.call(f.h.CompareGarmin, "", http.StatusOK, ""); found.Connection.Counts == nil || found.Connection.Counts.Missing != 1 {
		t.Errorf("compared: %+v", found.Connection.Counts)
	}
	c = f.call(f.h.SelectGarminActivities, `{"connection_id":"`+c.ID+`","since":"2026-05-01"}`, http.StatusOK, "").Connection
	if f.wantFetch("selected", true); c.NextFetchAt == nil || time.Since(*c.NextFetchAt).Abs() > time.Minute {
		t.Errorf("selected: next fetch at %v", c.NextFetchAt)
	}
	for step, serve := range map[string]http.HandlerFunc{"fetch now": f.h.FetchGarmin, "try again": f.h.RetryGarminFailures} {
		f.call(serve, "", http.StatusOK, "")
		f.wantFetch(step, true)
	}
	f.call(f.h.ReplaceGarminKey, `{"api_key":"`+garminKey+`"}`, http.StatusOK, "")
	f.wantFetch("another key", true)
	f.call(f.h.PatchGarminConnection, `{"interval_minutes":0}`, http.StatusOK, "")
	f.wantFetch("another interval", true)
	if c = f.call(f.h.PatchGarminConnection, `{"paused":true}`, http.StatusOK, "").Connection; c.NextFetchAt != nil {
		t.Errorf("paused: next fetch at %v", c.NextFetchAt)
	}
	f.call(f.h.FetchGarmin, "", http.StatusOK, "")
	f.wantFetch("paused", false)
	f.call(f.h.PatchGarminConnection, `{"paused":false}`, http.StatusOK, "")
	f.wantFetch("continued", true)

	if err := f.h.StartDueGarminFetches(t.Context()); err != nil {
		t.Error(err)
	}
	f.wantFetch("due", true)
	f.exec(`UPDATE garmin_connections SET next_fetch_at = now() + interval '1 hour' WHERE user_id = $1`)
	if err := f.h.StartDueGarminFetches(t.Context()); err != nil {
		t.Error(err)
	}
	f.call(f.h.CompareGarmin, "", http.StatusOK, "")
	f.wantFetch("not due", false)
	f.exec(`UPDATE garmin_connections SET next_fetch_at = NULL, key_rejections = 2 WHERE user_id = $1`)
	f.call(f.h.CompareGarmin, "", http.StatusOK, "")
	f.wantFetch("key accepted again", true)
}

func TestGarminFailures(t *testing.T) {
	f := newGarminFixture(t)
	f.garmin.Set(garminKey, garminRide(1, 5, "2026-05-01"), garminRide(2, 5, "2026-05-02"), garmintest.Activity(3, 5, "running", "2026-05-03 10:00:00", "2026-05-03 08:00:00", 60))
	c := f.call(f.h.ConnectGarmin, `{"api_key":"`+garminKey+`","since":"2026-05-01"}`, http.StatusCreated, "").Connection
	f.call(f.h.SelectGarminActivities, `{"connection_id":"`+c.ID+`","since":"2026-05-01"}`, http.StatusOK, "")
	f.exec(`INSERT INTO garmin_entries (user_id, garmin_activity_id, attempts, next_attempt_at, failure, start_day) VALUES
		($1, 1, 4, NULL, 'no_file', '2026-05-01'), ($1, 2, 1, now() + interval '1 hour', 'unavailable', '2026-05-02'), ($1, 9, 4, NULL, 'no_file', '2026-04-01')`)
	failures := f.failures()
	if len(failures) != 2 || failures[0].GarminActivityID != 2 || failures[0].NextAttemptAt == nil || failures[1].StartDay != "2026-05-01" ||
		failures[1].Reason != "no_file" || failures[1].Attempts != 4 || failures[1].NextAttemptAt != nil {
		t.Errorf("failures: %+v", failures)
	}
	ids := func(entries []garminEntryResponse) (ids []int64) {
		for _, e := range entries {
			ids = append(ids, e.GarminActivityID)
		}
		return ids
	}
	found := f.call(f.h.CompareGarmin, "", http.StatusOK, "")
	if !slices.Equal(ids(found.Failed), []int64{2, 1}) || !slices.Equal(ids(found.Missing), []int64{3}) || found.Connection.Counts == nil || *found.Connection.Counts != (garminCountsResponse{Missing: 1, Failed: 2}) {
		t.Errorf("compared: %+v", found)
	}
	f.exec(`UPDATE garmin_connections SET problem = 'unavailable', key_rejections = 2 WHERE user_id = $1`)
	if c := f.call(f.h.GetGarminConnection, "", http.StatusOK, "").Connection; c.Problem == nil || *c.Problem != "unavailable" || !c.KeyNeeded || c.NextFetchAt != nil {
		t.Errorf("another key needed: %+v", c)
	}
	c = f.call(f.h.RetryGarminFailures, "", http.StatusOK, "").Connection
	if c.Problem != nil || *c.Counts != (garminCountsResponse{Missing: 3}) || len(f.failures()) != 0 {
		t.Errorf("tried again: %+v", c)
	}
}
