package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The answers with a single activity have the tags of its other recordings, also
// that of a change: the app replaces the activity with it. In the list the field
// is missing, which is not the same as none.
func TestActivityResponsesHaveGroupTags(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db, BestEfforts: &bestefforts.Service{Store: db}, Config: &HandlerConfig{}}
	seed := testdb.SeedRecordingGroups(t, pool)
	id := seed.Activities
	call := func(handler http.HandlerFunc, method, activity, body string) map[string]json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/activities/"+activity, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		route := chi.NewRouteContext()
		route.URLParams.Add("id", activity)
		req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), seed.UserID, false), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", method, w.Code, w.Body)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	for activity, want := range map[string]string{
		"pair":           `[{"tag_id":"` + seed.Tags["second"] + `","name":"second","activity_id":"` + id["pair second"] + `","source":"recording"}]`,
		"pair second":    `[]`,
		"triathlon run":  `[]`,
		"fused source 1": `[]`,
	} {
		if got := string(call(h.GetActivity, http.MethodGet, id[activity], "")["group_tags"]); got != want {
			t.Errorf("GET %s: group_tags = %s, want %s", activity, got, want)
		}
		if got := string(call(h.UpdateActivity, http.MethodPatch, id[activity], `{}`)["group_tags"]); got != want {
			t.Errorf("PATCH %s: group_tags = %s, want %s", activity, got, want)
		}
	}
	var activities []map[string]json.RawMessage
	if err := json.Unmarshal(call(h.ListActivities, http.MethodGet, "", "")["activities"], &activities); err != nil {
		t.Fatal(err)
	}
	if len(activities) == 0 {
		t.Fatal("empty list")
	}
	for _, activity := range activities {
		if tags, ok := activity["group_tags"]; ok {
			t.Errorf("the list has group_tags %s", tags)
		}
	}
}
