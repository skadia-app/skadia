package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func requestRecordingGroup(t *testing.T, serve http.HandlerFunc, userID, groupID string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", groupID)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/recording-groups", bytes.NewReader(raw))
	req = req.WithContext(context.WithValue(
		context.WithValue(req.Context(), middleware.UserIDKey, userID),
		chi.RouteCtxKey, rctx,
	))
	rr := httptest.NewRecorder()
	serve(rr, req)
	return rr
}

// No change of a recording group waits for another fusion operation of the
// user: it is refused with the same code while that runs, and works after it.
func TestRecordingGroupChangesDuringFusion(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)
	first, second, joiner := insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)
	group, err := db.CreateRecordingGroup(t.Context(), userID, []string{first, second}, first, "")
	if err != nil {
		t.Fatal(err)
	}
	free := []string{insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)}
	requests := []struct {
		name  string
		serve http.HandlerFunc
		body  any
		want  int
	}{
		{"create", h.CreateRecordingGroup, groupRecordingsBody(free[0], free[1]), http.StatusCreated},
		{"join", h.AddGroupMember, map[string]any{"activity_id": joiner}, http.StatusOK},
		{"primary", h.SetRecordingGroupPrimary, map[string]any{"activity_id": second}, http.StatusOK},
		{"automatic primary", h.SetRecordingGroupPrimary, map[string]any{"automatic": true}, http.StatusOK},
		{"dissolve", h.DissolveRecordingGroup, nil, http.StatusOK},
	}

	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if locked, err := database.TryFusionLockTx(t.Context(), tx, userID); err != nil || !locked {
		t.Fatalf("lock = %v, err %v", locked, err)
	}
	for _, tc := range requests {
		rr := requestRecordingGroup(t, tc.serve, userID, group.ID, tc.body)
		if code := problemCode(t, rr); rr.Code != http.StatusConflict || code != fusionCodeBusy {
			t.Errorf("%s during a fusion: status = %d, code = %q; want 409 fusion_busy", tc.name, rr.Code, code)
		}
	}
	result, source := insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)
	execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3)`, result, source, userID)
	rr := requestRecordingGroup(t, h.RevertFusion, userID, result, nil)
	if code := problemCode(t, rr); rr.Code != http.StatusConflict || code != fusionCodeBusy {
		t.Errorf("revert during a fusion: status = %d, code = %q; want 409 fusion_busy", rr.Code, code)
	}
	if members, err := db.GetRecordingGroupMembers(t.Context(), group.ID); err != nil || len(members) != 2 {
		t.Errorf("members = %d, err %v; want the group unchanged", len(members), err)
	}
	if n := recordingGroupCount(t, db, userID); n != 1 {
		t.Errorf("groups = %d, want no new one", n)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range requests {
		if rr := requestRecordingGroup(t, tc.serve, userID, group.ID, tc.body); rr.Code != tc.want {
			t.Errorf("%s after it: status = %d, want %d; body = %s", tc.name, rr.Code, tc.want, rr.Body)
		}
	}
}

// The activity or the group disappears after the request has found both.
func TestAddGroupMember_DeletedMeanwhile(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)
	for _, deleted := range []string{"activity", "group"} {
		t.Run(deleted, func(t *testing.T) {
			first, second, joiner := insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)
			group, err := db.CreateRecordingGroup(t.Context(), userID, []string{first, second}, "", "")
			if err != nil {
				t.Fatal(err)
			}
			query, id := `DELETE FROM activities WHERE id = $1`, joiner
			if deleted == "group" {
				query, id = `DELETE FROM recording_groups WHERE id = $1`, group.ID
			}
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck
			if _, err := tx.Exec(t.Context(), query, id); err != nil {
				t.Fatal(err)
			}
			response := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response <- requestRecordingGroup(t, h.AddGroupMember, userID, group.ID, map[string]any{"activity_id": joiner})
			}()
			waitForBlocked(t, pool, tx.Conn().PgConn().PID())
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if rr := <-response; rr.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404; body = %s", rr.Code, rr.Body)
			}
		})
	}
}

// The group belongs to the user in the transaction as well, not only in the
// check of the request before it.
func TestJoinRecordingGroup_OtherUsersGroup(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	owner, other := insertTestUser(t, pool), insertTestUser(t, pool)
	group, err := db.CreateRecordingGroup(t.Context(), owner,
		[]string{insertMinimalActivity(t, db, owner), insertMinimalActivity(t, db, owner)}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if joined, err := db.JoinRecordingGroup(t.Context(), other, group.ID, insertMinimalActivity(t, db, other)); joined || !errors.Is(err, database.ErrNotFound) {
		t.Errorf("joined = %v, err = %v; want ErrNotFound", joined, err)
	}
}

// A fusion inside a group keeps its sources as members. Whoever joins or
// leaves afterwards, the group stays in the activity list with a recording
// that is not one of the hidden sources.
func TestFusionInGroupStaysListed(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)
	first := insertPrimaryChoiceActivity(t, db, userID, 600, 100000, 4)
	second := insertPrimaryChoiceActivity(t, db, userID, 600, 100000, 4)
	group, err := db.CreateRecordingGroup(t.Context(), userID, []string{first, second}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	merged := mergeInRecordingGroup(t, h, userID, group.ID, first, second)
	assertOnlyListed := func(step, want string) {
		t.Helper()
		if primary, _ := primaryChoiceState(t, pool, group.ID); primary != want {
			t.Errorf("%s: primary = %s, want %s", step, primary, want)
		}
		list, err := db.ListActivities(t.Context(), userID, "", 100, "started_at", "desc", model.ActivityFilters{})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Activities) != 1 || list.Activities[0].ID != want {
			t.Errorf("%s: list = %+v, want only %s", step, list.Activities, want)
		}
	}
	assertOnlyListed("after the merge", merged)

	if rr := requestRecordingGroup(t, h.SetRecordingGroupPrimary, userID, group.ID, map[string]any{"automatic": true}); rr.Code != http.StatusOK {
		t.Fatalf("automatic: status = %d, body = %s", rr.Code, rr.Body)
	}
	assertOnlyListed("chosen automatically", merged)
	joiner := insertPrimaryChoiceActivity(t, db, userID, 100, 9000, 1)
	if _, err := db.JoinRecordingGroup(t.Context(), userID, group.ID, joiner); err != nil {
		t.Fatal(err)
	}
	assertOnlyListed("after a join", merged)
	if err := db.DeleteActivity(t.Context(), userID, joiner); err != nil {
		t.Fatal(err)
	}
	assertOnlyListed("after a member left", merged)
}

// mergeInRecordingGroup merges members of a group inside the group and
// returns the result.
func mergeInRecordingGroup(t *testing.T, h *Handler, userID, groupID string, sources ...string) string {
	t.Helper()
	rr := requestRecordingGroup(t, h.FusionMerge, userID, "", map[string]any{
		"sources": sources, "field_map": map[string]string{"gps": sources[0]}, "group_id": groupID,
	})
	var merged fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &merged); err != nil || rr.Code != http.StatusCreated {
		t.Fatalf("merge: status = %d, body = %s, err %v", rr.Code, rr.Body, err)
	}
	return merged.ID
}

// A membership can commit while the request is waiting for the group lock.
// Only a fresh confirmation may admit the new recording.
func TestAddGroupMember_ConfirmedMembers(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	user := insertTestUser(t, pool)
	a, b := insertMinimalActivity(t, db, user), insertMinimalActivity(t, db, user)
	c, joiner := insertMinimalActivity(t, db, user), insertMinimalActivity(t, db, user)
	group, err := db.CreateRecordingGroup(t.Context(), user, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	join := func(ids ...string) *httptest.ResponseRecorder {
		return requestRecordingGroup(t, h.AddGroupMember, user, group.ID, map[string]any{
			"activity_id": joiner, "activity_ids": ids,
		})
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if err := db.AddRecordingGroupMemberTx(t.Context(), tx, group.ID, c); err != nil {
		t.Fatal(err)
	}
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() { response <- join(a, b) }()
	waitForBlocked(t, pool, tx.Conn().PgConn().PID())
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, rr := range []*httptest.ResponseRecorder{<-response, join(a, b, joiner), join([]string{}...)} {
		if rr.Code != http.StatusConflict || problemCode(t, rr) != "groups_changed" {
			t.Fatalf("want 409 groups_changed, got %d %s", rr.Code, rr.Body)
		}
	}
	if rr := join("invalid"); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid confirmation: %d", rr.Code)
	}
	if members, err := db.GetRecordingGroupMembers(t.Context(), group.ID); err != nil || len(members) != 3 {
		t.Fatalf("members = %d, err %v; want three unchanged members", len(members), err)
	}
	if rr := join(c, a, b); rr.Code != http.StatusOK {
		t.Fatalf("fresh confirmation: %d %s", rr.Code, rr.Body)
	}
	if members, err := db.GetRecordingGroupMembers(t.Context(), group.ID); err != nil || len(members) != 4 {
		t.Fatalf("members = %d, err %v; want four members", len(members), err)
	}
}

func TestAddGroupMember_ConfirmedOwnershipAndLocks(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	user, other := insertTestUser(t, pool), insertTestUser(t, pool)
	ids := []string{insertMinimalActivity(t, db, user), insertMinimalActivity(t, db, user)}
	group, err := db.CreateRecordingGroup(t.Context(), user, ids, ids[0], "")
	if err != nil {
		t.Fatal(err)
	}
	foreign := insertMinimalActivity(t, db, other)
	// Check the transaction itself, independently of the handler's preflight.
	for _, tc := range []struct {
		account string
		want    error
	}{{other, database.ErrNotFound}, {user, database.ErrActivityNotFound}} {
		if joined, err := db.JoinConfirmedRecordingGroup(t.Context(), tc.account, group.ID, foreign, ids); joined || !errors.Is(err, tc.want) {
			t.Errorf("joined = %v, err = %v; want %v", joined, err, tc.want)
		}
		rr := requestRecordingGroup(t, h.AddGroupMember, tc.account, group.ID, map[string]any{
			"activity_id": foreign, "activity_ids": ids,
		})
		if rr.Code != http.StatusForbidden {
			t.Errorf("foreign resource: status = %d, want 403", rr.Code)
		}
	}

	joiner := insertMinimalActivity(t, db, user)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), "SELECT id FROM activities WHERE id=$1 FOR UPDATE", ids[0]); err != nil {
		t.Fatal(err)
	}
	rr := requestRecordingGroup(t, h.AddGroupMember, user, group.ID, map[string]any{
		"activity_id": joiner, "activity_ids": ids,
	})
	if rr.Code != http.StatusConflict || problemCode(t, rr) != fusionCodeBusy {
		t.Fatalf("locked member: status = %d, want 409 fusion_busy", rr.Code)
	}
	if members, err := db.GetRecordingGroupMembers(t.Context(), group.ID); err != nil || len(members) != len(ids) {
		t.Fatalf("members = %d, err %v; want unchanged group", len(members), err)
	}
}
