package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func segmentStateForTest(t *testing.T, h *Handler, id, user string) string {
	t.Helper()
	return segmentStateForActorTest(t, h, id, user, false)
}

func segmentStateForActorTest(t *testing.T, h *Handler, id, user string, isAdmin bool) string {
	t.Helper()
	r := chi.NewRouter()
	r.Get("/segments/{id}", h.GetSegment)
	req := httptest.NewRequest(http.MethodGet, "/segments/"+id, nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), user, isAdmin))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var segment struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &segment); err != nil || rec.Code != http.StatusOK || segment.State == "" {
		t.Fatalf("get segment: %v, %d %s", err, rec.Code, rec.Body)
	}
	return segment.State
}

func withSegmentStateJSON(t *testing.T, h *Handler, id, user string, isAdmin bool, body string) string {
	t.Helper()
	state := segmentStateForActorTest(t, h, id, user, isAdmin)
	trimmed := strings.TrimSpace(body)
	if trimmed == "{}" {
		return `{"state":"` + state + `"}`
	}
	return strings.TrimSuffix(trimmed, "}") + `,"state":"` + state + `"}`
}

func changedSinceJSON(daysAgo int, comparable bool) string {
	day := time.Now().UTC().AddDate(0, 0, -daysAgo).Format(time.DateOnly)
	comp := "false"
	if comparable {
		comp = "true"
	}
	return `{"kind":"changed_since","valid_from_day":"` + day + `","time_zone":"UTC","comparable":` + comp + `}`
}

func reverseBody(t *testing.T, h *Handler, id, user string) string {
	t.Helper()
	return `{"state":"` + segmentStateForTest(t, h, id, user) + `"}`
}

// Queue both writers behind a row lock before letting either proceed. This
// makes their transaction timestamps older than either new version.
func TestReverseSegmentWriters_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	owner := insertTestUser(t, pool)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)
	r := chi.NewRouter()
	r.Post("/segments/{id}/reverse", h.ReverseSegment)
	r.Put("/segments/{id}", h.UpdateSegment)
	for _, tc := range []struct {
		name, first, second                 string
		secondStatus, versions, firstOneWay int
	}{
		{"same state twice", "reverse", "reverse", 409, 2, 3},
		{"settings first", "settings", "reverse", 409, 2, 2},
		{"reverse first", "reverse", "settings", 409, 2, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := insertTestSegment(t, pool, owner, TestSegmentOpts{})
			state := segmentStateForTest(t, h, id, owner)
			body := `{"state":"` + state + `"}`
			settingsBody := `{"state":"` + state + `","bidirectional":false,"version_change":` + changedSinceJSON(0, true) + `}`
			path := "/segments/" + id
			send := func(step string) *httptest.ResponseRecorder {
				if step == "settings" {
					return performSegmentRequest(t, r, http.MethodPut, path, settingsBody, owner)
				}
				return performSegmentRequest(t, r, http.MethodPost, path+"/reverse", body, owner)
			}
			holder, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background()) //nolint:errcheck
			if _, err := holder.Exec(t.Context(), `SELECT 1 FROM segments WHERE id=$1 FOR UPDATE`, id); err != nil {
				t.Fatal(err)
			}
			first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
			go func() { first <- send(tc.first) }()
			pid := waitForBlocked(t, pool, holder.Conn().PgConn().PID())
			go func() { second <- send(tc.second) }()
			waitForBlocked(t, pool, pid)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			a, b := <-first, <-second
			if a.Code != 200 || b.Code != tc.secondStatus || (b.Code == 409 && !strings.Contains(b.Body.String(), "segment_changed")) {
				t.Errorf("writers returned %d and %d, want 200 and %d", a.Code, b.Code, tc.secondStatus)
			}
			if retry := send("reverse"); retry.Code != 409 || !strings.Contains(retry.Body.String(), "segment_changed") {
				t.Errorf("replay returned %d, want 409 segment_changed", retry.Code)
			}
			var n int
			var contiguous, rules, reversed bool
			if err := pool.QueryRow(t.Context(), `
				SELECT count(*), bool_and(CASE WHEN version_number=1 THEN valid_from_at IS NULL
				      ELSE valid_from_at IS NOT NULL AND valid_from_at = previous_end END
				      AND (valid_until_at IS NULL) = (version_number=$2)),
				      bool_and(eligibility_bidirectional = (version_number < $3)),
				      bool_or(reversed)
				FROM (SELECT *, lag(valid_until_at) OVER (ORDER BY version_number) previous_end
				      FROM segment_versions WHERE segment_id=$1) v`, id, tc.versions, tc.firstOneWay).Scan(&n, &contiguous, &rules, &reversed); err != nil {
				t.Fatal(err)
			}
			if n != tc.versions || !contiguous || !rules || reversed != (tc.first == "reverse") {
				t.Errorf("versions=%d contiguous=%t rules=%t reversed=%t", n, contiguous, rules, reversed)
			}
		})
	}
}

func TestReverseSegmentStateAndAccess_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	owner, guest, other := insertTestUser(t, pool), insertTestUser(t, pool), insertTestUser(t, pool)
	id := insertTestSegment(t, pool, owner, TestSegmentOpts{})
	path := "/segments/" + id
	r := chi.NewRouter()
	r.Get("/segments/{id}", h.GetSegment)
	r.Get("/segments/{id}/versions", h.GetSegmentVersions)
	r.Post("/segments/{id}/reverse", h.ReverseSegment)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(user, body string, want int, code string) {
		t.Helper()
		rec := performSegmentRequest(t, r, http.MethodPost, path+"/reverse", body, user)
		if rec.Code != want || !strings.Contains(rec.Body.String(), code) {
			t.Fatalf("reverse returned %d %s, want %d %s", rec.Code, rec.Body, want, code)
		}
	}
	visibleState := func(user string, admin bool, want string, readOnly bool) {
		t.Helper()
		for _, suffix := range []string{"", "/versions"} {
			req := httptest.NewRequest(http.MethodGet, path+suffix, nil)
			if user != "" {
				req = req.WithContext(withUserAndAdmin(req.Context(), user, admin))
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			var got map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
				t.Fatalf("get %s: %v %d %s", suffix, err, rec.Code, rec.Body)
			}
			flag, present := got["versions_read_only"]
			wantFlag := readOnly && want != "" && suffix == ""
			if present != wantFlag || present && flag != true {
				t.Errorf("%s versions_read_only=%v, want present and true only for read-only editor details", suffix, flag)
			}
			state, ok := got["state"]
			if ok != (want != "") || ok && state != want {
				t.Errorf("%s state=%v, want %q", suffix, state, want)
			}
		}
	}
	check(owner, "", 422, "")
	check(owner, "{}", 422, "")
	visibleState("", false, "", false)
	visibleState(guest, false, "", false)
	exec(`UPDATE segments SET segment_type_meta='{"surface":"gravel","mtb_scale":"1"}',allowed_predicates='[{"sport":"cycling"},{"sport":"running"}]' WHERE id=$1`, id)
	state := segmentStateForTest(t, h, id, owner)
	visibleState(owner, false, state, false)
	visibleState(other, true, state, false)
	exec(`UPDATE segments SET name='Renamed',description='Test', segment_type_meta='{"mtb_scale":"1","surface":"gravel"}',allowed_predicates='[{"sport":"running"},{"sport":"cycling"}]' WHERE id=$1`, id)
	insertTestEffort(t, pool, id, guest, true)
	visibleState(owner, false, state, false)
	changed := func() {
		t.Helper()
		next := segmentStateForTest(t, h, id, owner)
		if next == state {
			t.Fatal("edit state did not change")
		}
		check(owner, `{"state":"`+state+`"}`, 409, "segment_changed")
		state = next
	}
	exec(`UPDATE segment_versions SET change_note='Resurfaced' WHERE segment_id=$1`, id)
	changed()
	exec(`UPDATE segment_versions SET valid_from_at=NOW()-interval '1 day' WHERE segment_id=$1`, id)
	changed()
	exec(`UPDATE segments SET bidirectional=false WHERE id=$1`, id)
	changed()
	exec(`UPDATE segments SET segment_type_meta='{"surface":"asphalt"}' WHERE id=$1`, id)
	changed()
	scope, err := h.DB.CreateObjectAccessScope(t.Context(), routeObjectAccessScopeInput(owner, guest))
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE segments SET visibility='shared', access_scope_id=$2 WHERE id=$1`, id, scope.ID)
	changed()
	visibleState(guest, false, "", false)
	check(guest, "", 403, "")
	check(other, "", 404, "")
	exec(`UPDATE segment_versions SET valid_until_at=NOW()-interval '1 hour' WHERE segment_id=$1`, id)
	changed()
	check(owner, reverseBody(t, h, id, owner), 422, "segment_versions_read_only")
	visibleState(guest, false, "", true)
	exec(`UPDATE segments SET visibility='public', access_scope_id=NULL WHERE id=$1`, id)
	changed()
	visibleState(owner, false, state, true)
	visibleState(other, true, state, true)
	visibleState(other, false, "", true)
	visibleState("", false, "", true)
}
