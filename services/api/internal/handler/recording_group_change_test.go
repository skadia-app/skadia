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
	requests := []struct {
		name  string
		serve http.HandlerFunc
		body  any
		want  int
	}{
		{"join", h.AddGroupMember, map[string]any{"activity_id": joiner}, http.StatusOK},
		{"primary", h.SetRecordingGroupPrimary, map[string]any{"activity_id": second}, http.StatusOK},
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
