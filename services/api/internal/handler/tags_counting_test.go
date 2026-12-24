package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Every answer with a tag counts the activities of testdb.SeedRecordingGroups
// that have it, however many recordings they consist of.
func TestTagResponsesCountOutings(t *testing.T) {
	pool := testdb.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	seed := testdb.SeedRecordingGroups(t, pool)
	call := func(handler http.HandlerFunc, method, id, user, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/tags", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		route := chi.NewRouteContext()
		route.URLParams.Add("id", id)
		req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), user, false), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		handler(w, req)
		return w
	}
	decode := func(w *httptest.ResponseRecorder, status int, into any) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	type counted struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Count *int   `json:"activity_count"`
	}
	check := func(step string, got counted, name string, want int) {
		t.Helper()
		if got.Name != name || got.Count == nil || *got.Count != want {
			t.Errorf("%s: %s with %v activities, want %s with %d", step, got.Name, got.Count, name, want)
		}
	}
	list := func(user string) map[string]counted {
		t.Helper()
		var tags []counted
		decode(call(h.ListTags, http.MethodGet, "", user, ""), http.StatusOK, &tags)
		byName := map[string]counted{}
		for _, tag := range tags {
			byName[tag.Name] = tag
		}
		return byName
	}

	tags := list(seed.UserID)
	for name, want := range map[string]int{"both": 2, "second": 2, "brick": 1, "lone": 1, "dropped": 0} {
		check("list", tags[name], name, want)
	}
	check("list of the other account", list(seed.OtherID)["both"], "both", 1)

	both := seed.Tags["both"]
	var tag counted
	decode(call(h.CreateTag, http.MethodPost, "", seed.UserID, `{"name":"new"}`), http.StatusCreated, &tag)
	check("created", tag, "new", 0)
	decode(call(h.UpdateTag, http.MethodPatch, both, seed.UserID, `{"description":"Two devices"}`), http.StatusOK, &tag)
	check("changed", tag, "both", 2)
	decode(call(h.UploadTagCoverImage, http.MethodPost, both, seed.UserID, `{}`), http.StatusOK, &tag)
	check("cover", tag, "both", 2)
	decode(call(h.ClearTagCoverImage, http.MethodDelete, both, seed.UserID, ""), http.StatusOK, &tag)
	check("cover removed", tag, "both", 2)

	var route string
	if err := pool.QueryRow(t.Context(), `INSERT INTO planned_routes (user_id, name, geometry, waypoints, segments)
		VALUES ($1, 'Example loop', 'SRID=4326;LINESTRING(0 0, 0.01 0.01)', '[]', '[]') RETURNING id::text`, seed.UserID).Scan(&route); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM planned_routes WHERE id = $1`, route); err != nil {
			t.Error(err)
		}
	})
	var routeTags []counted
	decode(call(h.SetRouteTags, http.MethodPut, route, seed.UserID, `{"tag_ids":["`+both+`","`+seed.Tags["dropped"]+`"]}`), http.StatusOK, &routeTags)
	if len(routeTags) != 2 {
		t.Fatalf("%d tags of the route, want 2", len(routeTags))
	}
	check("tag of a route", routeTags[0], "both", 2)
	check("tag of a route", routeTags[1], "dropped", 0)

	type tagged struct {
		ID     string   `json:"id"`
		Tagged []string `json:"tagged_activity_ids"`
	}
	var activities []tagged
	decode(call(h.GetTagActivities, http.MethodGet, both, seed.UserID, ""), http.StatusOK, &activities)
	id := seed.Activities
	if len(activities) != 2 || activities[0].ID != id["repeat"] || !slices.Equal(activities[0].Tagged, []string{id["repeat"]}) ||
		activities[1].ID != id["pair"] || !slices.Equal(activities[1].Tagged, []string{id["pair"], id["pair second"]}) {
		t.Errorf("activities = %+v", activities)
	}
	if w := call(h.GetTagActivities, http.MethodGet, seed.Tags["dropped"], seed.UserID, ""); w.Code != http.StatusOK || string(bytes.TrimSpace(w.Body.Bytes())) != "[]" {
		t.Errorf("no activities: %d %s, want an empty list", w.Code, w.Body)
	}

	// With the ids of the list, the tag leaves all recordings of an activity.
	body, err := json.Marshal(map[string][]string{"activity_ids": activities[1].Tagged})
	if err != nil {
		t.Fatal(err)
	}
	if w := call(h.UnassignActivitiesFromTag, http.MethodDelete, both, seed.UserID, string(body)); w.Code >= 300 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	check("removed", list(seed.UserID)["both"], "both", 1)

	// "second" is at pair, triathlon and an activity that does not count.
	decode(call(h.MergeTag, http.MethodPost, both, seed.UserID, `{"source_tag_id":"`+seed.Tags["second"]+`"}`), http.StatusOK, &tag)
	check("merged", tag, "both", 3)
}

// Both devices of a ride recorded it indoors. The tag of the system leaves both,
// and with it the property it stands for.
func TestSystemTagLeavesAllRecordings(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	recordings := []string{insertHandlerSyncActivity(t, db, userID, "cycling"), insertHandlerSyncActivity(t, db, userID, "cycling")}
	if _, err := db.CreateRecordingGroup(t.Context(), userID, recordings, recordings[0], "cycling"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET is_indoor = true WHERE id = ANY($1)`, recordings); err != nil {
		t.Fatal(err)
	}
	var tagID string
	if err := db.Pool.QueryRow(t.Context(), `SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'is_indoor'`, userID).Scan(&tagID); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		tag, err := db.GetTagByID(t.Context(), tagID, userID)
		if err != nil {
			t.Fatal(err)
		}
		counted, err := db.WithActivityCounts(t.Context(), userID, []model.Tag{*tag})
		if err != nil {
			t.Fatal(err)
		}
		return counted[0].ActivityCount
	}
	if got := count(); got != 1 {
		t.Fatalf("%d activities, want 1 with two recordings", got)
	}
	activities, err := db.GetTagActivities(t.Context(), tagID, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(activities) != 1 || len(activities[0].TaggedActivityIDs) != 2 {
		t.Fatalf("activities = %+v, want one with both recordings", activities)
	}
	body, err := json.Marshal(map[string][]string{"activity_ids": activities[0].TaggedActivityIDs})
	if err != nil {
		t.Fatal(err)
	}
	route := chi.NewRouteContext()
	route.URLParams.Add("id", tagID)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/tags", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.UnassignActivitiesFromTag(w, req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), userID, false), chi.RouteCtxKey, route)))
	if w.Code >= 300 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	var indoor int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activities WHERE id = ANY($1) AND is_indoor`, recordings).Scan(&indoor); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 0 || indoor != 0 {
		t.Errorf("%d activities, %d recordings indoors, want none", got, indoor)
	}
}

// A client compares the two lists to see whether anything was added.
func TestSeedDefaultTagsAnswersLikeListTags(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	first, second := insertHandlerSyncActivity(t, db, userID, "cycling"), insertHandlerSyncActivity(t, db, userID, "running")
	// Equal counts, with and without a tag entry.
	for _, name := range []string{"Evening", "evening", "Club"} {
		tag, err := db.CreateTag(t.Context(), userID, name, "#112233", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.AssignActivitiesToTag(t.Context(), tag.ID, userID, []string{first, second}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET tags = tags || '{loose,Loose,another}' WHERE id IN ($1, $2)`, first, second); err != nil {
		t.Fatal(err)
	}
	call := func(handler http.HandlerFunc, method string) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/tags", nil)
		w := httptest.NewRecorder()
		handler(w, req.WithContext(withUserAndAdmin(req.Context(), userID, false)))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	call(h.SeedDefaultTags, http.MethodPost)
	before := call(h.ListTags, http.MethodGet)
	for _, want := range []string{`"name":"loose"`, `"name":"Loose"`, `"name":"another"`, `"name":"Club"`} {
		if !bytes.Contains([]byte(before), []byte(want)) {
			t.Fatalf("no %s in %s", want, before)
		}
	}
	if seeded := call(h.SeedDefaultTags, http.MethodPost); seeded != before {
		t.Errorf("nothing was created, but the lists differ:\n%s\n%s", seeded, before)
	}

	// A missing default tag comes back, and the answer shows it.
	if _, err := db.Pool.Exec(t.Context(), `WITH removed AS (UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1 AND system_code = 'weather_rain' RETURNING id)
		SELECT count(*) FROM removed`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `DELETE FROM tags WHERE user_id = $1 AND NOT is_system AND name NOT IN ('Evening', 'evening', 'Club')`, userID); err != nil {
		t.Fatal(err)
	}
	before = call(h.ListTags, http.MethodGet)
	if seeded := call(h.SeedDefaultTags, http.MethodPost); seeded == before || seeded != call(h.ListTags, http.MethodGet) {
		t.Error("a tag was created, but the answer is not the new list")
	}
}
