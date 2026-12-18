package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func multisportGroupTestHandler(t *testing.T) (*Handler, string, []string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, userID, "multisport-"+userID, userID+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM activities WHERE user_id = $1`, userID); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Error(err)
		}
	})
	ids := []string{uuid.NewString(), uuid.NewString()}
	for i, id := range ids {
		if _, err := pool.Exec(ctx, `INSERT INTO activities
			(id, user_id, sport_type, started_at, elapsed_time_s, distance_m, is_indoor)
			VALUES ($1, $2, 'running', $3, 60, 100, true)`,
			id, userID, time.Date(2026, 1, 2, i, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	return &Handler{DB: &database.DB{Pool: pool}}, userID, ids
}

func requestMultisportGroup(t *testing.T, h *Handler, userID string, ids []string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"activity_ids": ids, "title": "Test group"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/activities/group", bytes.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	w := httptest.NewRecorder()
	h.GroupActivities(w, r)
	return w
}

func TestGroupActivitiesCommitsParentChildrenAndMetrics(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	// The request order must not determine the parent's timestamp.
	w := requestMultisportGroup(t, h, userID, []string{ids[1], ids[0]})
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body)
	}
	var response model.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	parent, err := h.DB.GetActivity(context.Background(), response.ID)
	if err != nil || parent == nil {
		t.Fatalf("get parent: %v", err)
	}
	if parent.UserID != userID || parent.SportType != "multisport" || parent.Title == nil || *parent.Title != "Test group" ||
		!parent.StartedAt.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) ||
		parent.ElapsedTimeS == nil || *parent.ElapsedTimeS != 120 || parent.DistanceM == nil || *parent.DistanceM != 200 || !parent.IsIndoor {
		t.Fatalf("unexpected grouped parent: %+v", parent)
	}
	var linked int
	if err := h.DB.Pool.QueryRow(context.Background(), `SELECT count(*) FROM activities
		WHERE user_id = $1 AND parent_id = $2 AND id = ANY($3::uuid[])`, userID, parent.ID, ids).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 2 {
		t.Fatalf("linked children = %d, want 2", linked)
	}
}

func TestGroupActivitiesRollsBackOnWriteFailure(t *testing.T) {
	for _, tc := range []struct{ name, condition string }{
		{"child assignment", "parent_id IS NULL"},
		{"metric aggregation", "sport_type <> 'multisport' OR elapsed_time_s IS NULL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, userID, ids := multisportGroupTestHandler(t)
			// Restrict this synthetic user's writes to exercise rollback at each
			// stage without affecting any other test fixture.
			constraint := pgx.Identifier{"multisport_test_" + uuid.NewString()}.Sanitize()
			query := fmt.Sprintf("ALTER TABLE activities ADD CONSTRAINT %s CHECK (user_id <> '%s'::uuid OR (%s)) NOT VALID",
				constraint, userID, tc.condition)
			if _, err := h.DB.Pool.Exec(context.Background(), query); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := h.DB.Pool.Exec(context.Background(), "ALTER TABLE activities DROP CONSTRAINT "+constraint); err != nil {
					t.Error(err)
				}
			})
			w := requestMultisportGroup(t, h, userID, ids)
			if w.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500; body = %s", w.Code, w.Body)
			}
			var remaining, linked int
			if err := h.DB.Pool.QueryRow(context.Background(), `SELECT count(*), count(parent_id)
				FROM activities WHERE user_id = $1`, userID).Scan(&remaining, &linked); err != nil {
				t.Fatal(err)
			}
			if remaining != 2 || linked != 0 {
				t.Errorf("remaining activities = %d, linked = %d; want 2 unchanged children", remaining, linked)
			}
		})
	}
}

func TestGroupActivitiesRejectsIncompleteSelection(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	for _, selection := range [][]string{{ids[0], uuid.NewString()}, {ids[0], ids[0]}} {
		w := requestMultisportGroup(t, h, userID, selection)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body = %s", w.Code, w.Body)
		}
		// The transaction revalidates the full selection independently of
		// the HTTP precheck, which may have read an earlier snapshot.
		parent := &model.Activity{ID: uuid.NewString(), UserID: userID, SportType: "multisport"}
		if err := h.DB.CreateMultisportGroup(context.Background(), parent, selection); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("incomplete transaction selection: got %v, want ErrNoRows", err)
		}
	}
	var remaining, linked int
	if err := h.DB.Pool.QueryRow(context.Background(), `SELECT count(*), count(parent_id)
		FROM activities WHERE user_id = $1`, userID).Scan(&remaining, &linked); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 || linked != 0 {
		t.Fatalf("remaining activities = %d, linked = %d; want 2 unchanged children", remaining, linked)
	}
}

// A waiting group must not hold child rows or the only query connection while
// the importer holds the shared multisport decision lock.
func TestGroupActivitiesWaitsForMultisportLock(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelRequest), func(t *testing.T) {
			h, userID, ids := multisportGroupTestHandler(t)
			unlock, err := h.DB.AcquireMultisportImportLock(context.Background(), userID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()

			cfg := h.DB.Pool.Config()
			cfg.MaxConns, cfg.MinConns = 1, 0
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			waitingHandler := &Handler{DB: &database.DB{Pool: pool}}
			body, err := json.Marshal(map[string]any{"activity_ids": ids})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/activities/group", bytes.NewReader(body))
			r = r.WithContext(context.WithValue(ctx, middleware.UserIDKey, userID))
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				waitingHandler.GroupActivities(w, r)
			}()
			defer func() {
				cancel()
				<-done
			}()

			// The HTTP precheck uses the first checkout; the transaction needs
			// the next one. Observe those attempts before checking availability.
			for pool.Stat().AcquireCount() < 2 {
				select {
				case <-done:
					t.Fatalf("group returned while import lock held: status %d", w.Code)
				case <-ctx.Done():
					t.Fatal("group did not attempt a transaction")
				case <-time.After(time.Millisecond):
				}
			}
			probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Second)
			defer probeCancel()
			probe, err := pool.Begin(probeCtx)
			if err != nil {
				t.Fatalf("waiting group retained the only pool slot: %v", err)
			}
			defer probe.Rollback(context.Background()) //nolint:errcheck
			rows, err := probe.Query(probeCtx, `SELECT id FROM activities
				WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE NOWAIT`, ids)
			if err != nil {
				t.Fatalf("waiting group locked child rows: %v", err)
			}
			if _, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				t.Fatalf("waiting group locked child rows: %v", err)
			}
			var remaining, linked int
			if err := probe.QueryRow(probeCtx, `SELECT count(*), count(parent_id)
				FROM activities WHERE user_id = $1`, userID).Scan(&remaining, &linked); err != nil {
				t.Fatal(err)
			}
			if remaining != 2 || linked != 0 {
				t.Fatalf("group mutated activities while import lock held: count=%d linked=%d", remaining, linked)
			}
			if err := probe.Rollback(probeCtx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
				t.Fatalf("group returned while import lock held: status %d", w.Code)
			default:
			}
			if cancelRequest {
				cancel()
			} else {
				unlock()
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("group did not finish promptly after cancellation or lock release")
			}
			wantStatus, wantCount, wantLinked := http.StatusCreated, 3, 2
			if cancelRequest {
				wantStatus, wantCount, wantLinked = http.StatusInternalServerError, 2, 0
			}
			if w.Code != wantStatus {
				t.Fatalf("status=%d want=%d body=%s", w.Code, wantStatus, w.Body)
			}
			if err := pool.QueryRow(context.Background(), `SELECT count(*), count(parent_id)
				FROM activities WHERE user_id = $1`, userID).Scan(&remaining, &linked); err != nil {
				t.Fatal(err)
			}
			if remaining != wantCount || linked != wantLinked {
				t.Fatalf("activities=%d linked=%d want=%d/%d", remaining, linked, wantCount, wantLinked)
			}
		})
	}
}

func TestGroupActivitiesRejectsAlreadyGroupedChildren(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed=%t", mixed), func(t *testing.T) {
			h, userID, ids := multisportGroupTestHandler(t)
			first := requestMultisportGroup(t, h, userID, ids)
			if first.Code != http.StatusCreated {
				t.Fatalf("initial group: status=%d body=%s", first.Code, first.Body)
			}
			var original model.Activity
			if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil {
				t.Fatal(err)
			}
			selection := append([]string(nil), ids...)
			wantCount := 3
			if mixed {
				selection[1] = uuid.NewString()
				if _, err := h.DB.Pool.Exec(context.Background(), `INSERT INTO activities
					(id, user_id, sport_type, started_at) VALUES ($1, $2, 'running', $3)`,
					selection[1], userID, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)); err != nil {
					t.Fatal(err)
				}
				wantCount++
			}
			w := requestMultisportGroup(t, h, userID, selection)
			if w.Code != http.StatusConflict {
				t.Errorf("regroup: status=%d want=409 body=%s", w.Code, w.Body)
			}
			// Validate in the row-locked transaction as well, not merely in
			// an HTTP precheck that can become stale before the write.
			attempt := &model.Activity{ID: uuid.NewString(), UserID: userID, SportType: "multisport"}
			if err := h.DB.CreateMultisportGroup(context.Background(), attempt, selection); err == nil {
				t.Error("transaction accepted already-grouped children")
			}
			var remaining, originalLinks int
			if err := h.DB.Pool.QueryRow(context.Background(), `SELECT count(*),
				count(*) FILTER (WHERE parent_id = $2) FROM activities WHERE user_id = $1`,
				userID, original.ID).Scan(&remaining, &originalLinks); err != nil {
				t.Fatal(err)
			}
			if remaining != wantCount || originalLinks != 2 {
				t.Errorf("activities=%d original children=%d; want=%d/2", remaining, originalLinks, wantCount)
			}
			parent, err := h.DB.GetActivity(context.Background(), original.ID)
			if err != nil || parent == nil || parent.DistanceM == nil || *parent.DistanceM != 200 {
				t.Errorf("original parent changed: parent=%+v err=%v", parent, err)
			}
		})
	}
}

func TestGroupActivitiesConcurrentSelectionConflicts(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	// Prepare both requests from the same user-visible selection, then race
	// them. Exactly one group may claim the children.
	body, err := json.Marshal(map[string]any{"activity_ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan int, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for range 2 {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/activities/group", bytes.NewReader(body))
		r = r.WithContext(context.WithValue(ctx, middleware.UserIDKey, userID))
		go func() {
			<-start
			w := httptest.NewRecorder()
			h.GroupActivities(w, r)
			results <- w.Code
		}()
	}
	close(start)
	statuses := map[int]int{}
	for range 2 {
		statuses[<-results]++
	}
	if statuses[http.StatusCreated] != 1 || statuses[http.StatusConflict] != 1 {
		t.Errorf("concurrent statuses=%v, want one 201 and one 409", statuses)
	}
	var parents, linked int
	if err := h.DB.Pool.QueryRow(context.Background(), `SELECT
		count(*) FILTER (WHERE sport_type = 'multisport'), count(parent_id)
		FROM activities WHERE user_id = $1`, userID).Scan(&parents, &linked); err != nil {
		t.Fatal(err)
	}
	if parents != 1 || linked != 2 {
		t.Errorf("parents=%d linked children=%d; want 1/2", parents, linked)
	}
}
