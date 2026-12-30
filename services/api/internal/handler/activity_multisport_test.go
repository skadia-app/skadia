package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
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
		// The duration spans both legs and the hour between their starts.
		parent.ElapsedTimeS == nil || *parent.ElapsedTimeS != 3660 || parent.DistanceM == nil || *parent.DistanceM != 200 || !parent.IsIndoor {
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

func TestUngroupActivitiesRefreshesRetainedLegGear(t *testing.T) {
	h, userID, legs := multisportGroupTestHandler(t)
	ctx := t.Context()
	pool := h.DB.Pool
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'cycling', distance_m = 25000
		WHERE id = $1 AND user_id = $2`, legs[0], userID); err != nil {
		t.Fatalf("set fixture leg metrics: %v", err)
	}
	gearID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear (id, user_id, name, type, scope)
		VALUES ($1, $2, 'Leg bike', 'bike', 'bike')`, gearID, userID); err != nil {
		t.Fatalf("insert fixture gear: %v", err)
	}
	if _, err := h.DB.AddActivityGearAssignment(ctx, userID, legs[0], gearID, "primary"); err != nil {
		t.Fatalf("assign gear to the retained leg: %v", err)
	}
	w := requestMultisportGroup(t, h, userID, legs)
	if w.Code != http.StatusCreated {
		t.Fatalf("create multisport group: status = %d, body = %s", w.Code, w.Body.String())
	}
	var parent model.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || parent.ID == "" {
		t.Fatalf("read created multisport parent ID: %q, err = %v", parent.ID, err)
	}
	primaryID, siblingID := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at)
		VALUES ($1, $2, 'cycling', now()), ($3, $2, 'cycling', now())`, primaryID, userID, siblingID); err != nil {
		t.Fatalf("insert fixture recording peers: %v", err)
	}
	group, err := h.DB.CreateRecordingGroup(ctx, userID, []string{primaryID, siblingID}, primaryID, "")
	if err != nil {
		t.Fatalf("create recording group: %v", err)
	}
	readUsage := func() (int, float64) {
		t.Helper()
		var count int
		var distance float64
		if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1 AND user_id = $2`,
			gearID, userID).Scan(&count, &distance); err != nil {
			t.Fatalf("read gear totals: %v", err)
		}
		return count, distance
	}
	if count, distance := readUsage(); count != 1 || distance != 25000 {
		t.Fatalf("visible grouped leg gear usage = (%d, %.0f), want (1, 25000)", count, distance)
	}

	router := chi.NewRouter()
	router.Post("/api/v1/recording-groups/{id}/members", h.AddGroupMember)
	router.Delete("/api/v1/activities/{id}/group", h.UngroupActivities)
	ownerCtx := context.WithValue(ctx, middleware.UserIDKey, userID)
	body, err := json.Marshal(map[string]string{"activity_id": parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	add := httptest.NewRequestWithContext(ownerCtx, http.MethodPost, "/api/v1/recording-groups/"+group.ID+"/members", bytes.NewReader(body))
	add.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, add)
	if w.Code != http.StatusOK {
		t.Fatalf("add multisport parent to recording group: status = %d, body = %s", w.Code, w.Body.String())
	}
	var secondary bool
	if err := pool.QueryRow(ctx, `SELECT is_group_secondary FROM activities WHERE id = $1 AND user_id = $2`,
		parent.ID, userID).Scan(&secondary); err != nil || !secondary {
		t.Fatalf("multisport parent is secondary = %t, err = %v", secondary, err)
	}
	// Observe the hidden state before ungrouping so that earlier work cannot
	// supply the final result.
	drainCountingRefresh(t, h, userID)
	if count, distance := readUsage(); count != 0 || distance != 0 {
		t.Fatalf("hidden leg gear usage = (%d, %.0f), want (0, 0) before ungroup", count, distance)
	}

	ungroup := httptest.NewRequestWithContext(ownerCtx, http.MethodDelete, "/api/v1/activities/"+parent.ID+"/group", nil)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, ungroup)
	if w.Code != http.StatusNoContent {
		t.Fatalf("ungroup activities: status = %d, body = %s", w.Code, w.Body.String())
	}
	var parentExists bool
	var retained int
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1 AND user_id = $2),
		(SELECT count(*) FROM activities WHERE user_id = $2 AND id = ANY($3::uuid[]) AND parent_id IS NULL AND NOT is_group_secondary)`,
		parent.ID, userID, legs).Scan(&parentExists, &retained); err != nil || parentExists || retained != len(legs) {
		t.Fatalf("after ungroup: parent exists = %t, visible detached legs = %d, err = %v", parentExists, retained, err)
	}
	var assignments int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments
		WHERE activity_id = $1 AND user_id = $2 AND gear_id = $3 AND role_key = 'primary' AND source = 'user'`,
		legs[0], userID, gearID).Scan(&assignments); err != nil || assignments != 1 {
		t.Fatalf("retained leg primary assignment count = %d, err = %v; want 1", assignments, err)
	}
	if count, distance := readUsage(); count != 1 || distance != 25000 {
		t.Fatalf("ungrouped leg gear usage = (%d, %.0f), want (1, 25000)", count, distance)
	}
}

// Deleting the visible primary can expose the surviving member at commit,
// beyond the legs the ungrouping request already detached.
func TestUngroupActivitiesRefreshesDeletedParentAndExposedPeerGear(t *testing.T) {
	h, userID, legs := multisportGroupTestHandler(t)
	ctx := t.Context()
	pool := h.DB.Pool

	w := requestMultisportGroup(t, h, userID, legs)
	if w.Code != http.StatusCreated {
		t.Fatalf("create multisport group: status = %d, body = %s", w.Code, w.Body.String())
	}
	var parent model.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || parent.ID == "" {
		t.Fatalf("read multisport parent ID: %q, err = %v", parent.ID, err)
	}

	peer, peerLeg := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO activities
		(id, user_id, sport_type, started_at, distance_m, is_indoor)
		VALUES ($1, $2, 'multisport', now(), 25000, true), ($3, $2, 'cycling', now(), 25000, true)`,
		peer, userID, peerLeg); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2 AND user_id = $3`, peer, peerLeg, userID); err != nil {
		t.Fatal(err)
	}
	group, err := h.DB.CreateRecordingGroup(ctx, userID, []string{parent.ID, peer}, parent.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if group.PrimaryActivityID == nil || *group.PrimaryActivityID != parent.ID {
		t.Fatalf("expected the multisport parent to be the recording-group primary: %+v", group)
	}
	var secondary bool
	if err := pool.QueryRow(ctx, `SELECT is_group_secondary FROM activities WHERE user_id = $1 AND id = $2`, userID, peer).
		Scan(&secondary); err != nil || !secondary {
		t.Fatalf("peer secondary = %t, err = %v before ungroup", secondary, err)
	}

	parentGear, peerLegGear := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear (id, user_id, name, type, scope)
		VALUES ($1, $2, 'Parent gear', 'bike', 'bike'), ($3, $2, 'Peer leg gear', 'bike', 'bike')`,
		parentGear, userID, peerLegGear); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.AddActivityGearAssignment(ctx, userID, parent.ID, parentGear, "primary"); err != nil {
		t.Fatal(err)
	}
	peerAssignment, err := h.DB.AddActivityGearAssignment(ctx, userID, peerLeg, peerLegGear, "primary")
	if err != nil {
		t.Fatal(err)
	}
	readUsage := func(gearID string) (int, float64) {
		t.Helper()
		var count int
		var distance float64
		if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1 AND user_id = $2`,
			gearID, userID).Scan(&count, &distance); err != nil {
			t.Fatal(err)
		}
		return count, distance
	}
	if count, distance := readUsage(parentGear); count != 1 || distance != 200 {
		t.Fatalf("visible parent usage = (%d, %.0f), want (1, 200)", count, distance)
	}
	if count, distance := readUsage(peerLegGear); count != 0 || distance != 0 {
		t.Fatalf("hidden peer leg usage = (%d, %.0f), want (0, 0)", count, distance)
	}

	router := chi.NewRouter()
	router.Delete("/api/v1/activities/{id}/group", h.UngroupActivities)
	ownerCtx := context.WithValue(ctx, middleware.UserIDKey, userID)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequestWithContext(ownerCtx, http.MethodDelete, "/api/v1/activities/"+parent.ID+"/group", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("ungroup activities: status = %d, body = %s", w.Code, w.Body.String())
	}
	var parentExists, peerLegPreserved bool
	if err := pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM activities WHERE user_id = $1 AND id = $2),
		EXISTS (SELECT 1 FROM activities leg
			JOIN activities peer ON peer.id = leg.parent_id AND peer.user_id = leg.user_id
			JOIN activity_gear_assignments aga ON aga.activity_id = leg.id AND aga.user_id = leg.user_id
			WHERE leg.user_id = $1 AND peer.id = $3 AND NOT peer.is_group_secondary
			  AND leg.id = $4 AND aga.id = $5 AND aga.gear_id = $6 AND aga.role_key = 'primary')`,
		userID, parent.ID, peer, peerLeg, peerAssignment.ID, peerLegGear).Scan(&parentExists, &peerLegPreserved); err != nil || parentExists || !peerLegPreserved {
		t.Fatalf("after ungroup: parent exists = %t, visible peer leg assignment preserved = %t, err = %v", parentExists, peerLegPreserved, err)
	}
	if count, distance := readUsage(parentGear); count != 0 || distance != 0 {
		t.Errorf("deleted parent usage = (%d, %.0f), want (0, 0)", count, distance)
	}
	drainCountingRefresh(t, h, userID)
	if count, distance := readUsage(peerLegGear); count != 1 || distance != 25000 {
		t.Fatalf("exposed peer leg usage = (%d, %.0f), want (1, 25000)", count, distance)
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

// An outing recorded by several devices is one activity; making one of its
// recordings a leg would put it into two outings.
func TestGroupActivitiesRejectsGroupedRecordings(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	other := uuid.NewString()
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at)
		VALUES ($1, $2, 'running', $3)`, other, userID, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.CreateRecordingGroup(t.Context(), userID, []string{ids[0], other}, ids[0], ""); err != nil {
		t.Fatal(err)
	}
	w := requestMultisportGroup(t, h, userID, ids)
	var problem model.ProblemDetail
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusConflict || problem.Code != "activity_in_recording_group" {
		t.Errorf("status = %d, code = %q; want 409 activity_in_recording_group", w.Code, problem.Code)
	}
	var count, legs int
	if err := h.DB.Pool.QueryRow(t.Context(), `SELECT count(*), count(parent_id) FROM activities WHERE user_id = $1`,
		userID).Scan(&count, &legs); err != nil || count != 3 || legs != 0 {
		t.Errorf("activities = %d, legs = %d, err = %v; want 3 and none", count, legs, err)
	}
}

func TestRecordingGroupsRejectMultisportLegs(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	if w := requestMultisportGroup(t, h, userID, ids); w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body)
	}
	others := []string{uuid.NewString(), uuid.NewString()}
	for _, id := range others {
		if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at)
			VALUES ($1, $2, 'running', $3)`, id, userID, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.DB.CreateRecordingGroup(t.Context(), userID, []string{ids[0], others[0]}, "", ""); !errors.Is(err, database.ErrMultisportLeg) {
		t.Errorf("new group with a leg = %v, want ErrMultisportLeg", err)
	}
	group, err := h.DB.CreateRecordingGroup(t.Context(), userID, others, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.JoinRecordingGroup(t.Context(), userID, group.ID, ids[0]); !errors.Is(err, database.ErrMultisportLeg) {
		t.Errorf("leg added to a group = %v, want ErrMultisportLeg", err)
	}
	if code := doAddGroupMember(t, h, userID, group.ID, ids[0]); code != http.StatusConflict {
		t.Errorf("leg added over the API: status = %d, want 409", code)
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

// The activity becomes a leg while the request to add it to a group runs.
func TestAddGroupMemberWaitsForNewMultisportLeg(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	others := []string{uuid.NewString(), uuid.NewString()}
	for _, id := range others {
		if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at)
			VALUES ($1, $2, 'running', $3)`, id, userID, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	group, err := h.DB.CreateRecordingGroup(t.Context(), userID, others, "", "")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `UPDATE activities SET parent_id = $1 WHERE id = $2`, ids[1], ids[0]); err != nil {
		t.Fatal(err)
	}
	status := make(chan int, 1)
	go func() { status <- doAddGroupMember(t, h, userID, group.ID, ids[0]) }()
	for blocked, deadline := false, time.Now().Add(20*time.Second); !blocked; time.Sleep(10 * time.Millisecond) {
		if err := h.DB.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`,
			int32(tx.Conn().PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the request never waited for the new leg")
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if code := <-status; code != http.StatusConflict {
		t.Errorf("status = %d, want 409", code)
	}
}

func TestGroupActivitiesRejectsMultisportAsLeg(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	w := requestMultisportGroup(t, h, userID, ids)
	var parent model.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, err = %v", w.Code, err)
	}
	other := uuid.NewString()
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at)
		VALUES ($1, $2, 'running', '2026-01-03 08:00Z')`, other, userID); err != nil {
		t.Fatal(err)
	}
	w = requestMultisportGroup(t, h, userID, []string{parent.ID, other})
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusConflict || problem.Code != "activity_has_legs" {
		t.Fatalf("status = %d, code = %q; want 409, activity_has_legs", w.Code, problem.Code)
	}
	var linked int
	if err := h.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activities WHERE user_id = $1 AND parent_id IS NOT NULL
		AND id NOT IN ($2, $3)`, userID, ids[0], ids[1]).Scan(&linked); err != nil || linked != 0 {
		t.Fatalf("newly linked activities = %d, err = %v; want 0", linked, err)
	}
}

// What did not count as part of a multisport activity must not count again
// once its parts stand alone, whether it was dissolved or deleted.
func TestLegsKeepTheExclusionsOfTheirParent(t *testing.T) {
	for name, remove := range map[string]func(*testing.T, *Handler, string, string){
		"dissolved": func(t *testing.T, h *Handler, userID, parentID string) {
			if w := requestActivityDelete(t, h, userID, parentID+"/group"); w.Code != http.StatusNoContent {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body)
			}
		},
		"deleted": func(t *testing.T, h *Handler, userID, parentID string) {
			if n, err := h.DB.DeleteActivities(t.Context(), userID, []string{parentID}); err != nil || n != 1 {
				t.Fatalf("deleted = %d, err = %v", n, err)
			}
		},
	} {
		for _, column := range []string{"exclude_from_totals", "exclude_from_load", "exclude_from_gear", "exclude_from_heatmap"} {
			t.Run(name+" "+column, func(t *testing.T) {
				h, userID, ids := multisportGroupTestHandler(t)
				w := requestMultisportGroup(t, h, userID, ids)
				var parent model.Activity
				if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || w.Code != http.StatusCreated {
					t.Fatalf("create: status = %d, err = %v", w.Code, err)
				}
				if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET `+column+` = true WHERE id = $1`, parent.ID); err != nil {
					t.Fatal(err)
				}
				remove(t, h, userID, parent.ID)
				var alone, excluded, other int
				if err := h.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE parent_id IS NULL),
					count(*) FILTER (WHERE `+column+`), count(*) FILTER (WHERE exclude_from_totals AND exclude_from_heatmap)
					FROM activities WHERE id = ANY($1::uuid[])`, ids).Scan(&alone, &excluded, &other); err != nil {
					t.Fatal(err)
				}
				if alone != 2 || excluded != 2 || other != 0 {
					t.Fatalf("legs alone = %d, with %s = %d, with both = %d; want 2, 2, 0", alone, column, excluded, other)
				}
			})
		}
	}
}

// A virtual multisport activity is left out of the heatmap because of its flag.
// A leg that is not virtual must not take that over.
func TestLegsOfVirtualParentStayInHeatmap(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	w := requestMultisportGroup(t, h, userID, ids)
	var parent model.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, err = %v", w.Code, err)
	}
	if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET is_virtual = true, exclude_from_heatmap = true
		WHERE id = ANY($1::uuid[])`, []string{parent.ID, ids[0]}); err != nil {
		t.Fatal(err)
	}
	if n, err := h.DB.DeleteActivities(t.Context(), userID, []string{parent.ID}); err != nil || n != 1 {
		t.Fatalf("deleted = %d, err = %v", n, err)
	}
	var virtual, outdoor bool
	if err := h.DB.Pool.QueryRow(t.Context(), `SELECT bool_or(exclude_from_heatmap) FILTER (WHERE id = $1),
		bool_or(exclude_from_heatmap) FILTER (WHERE id = $2) FROM activities`, ids[0], ids[1]).Scan(&virtual, &outdoor); err != nil {
		t.Fatal(err)
	}
	if !virtual || outdoor {
		t.Errorf("excluded from the heatmap: virtual leg = %t, other leg = %t; want only the virtual one", virtual, outdoor)
	}
}

// The sums count the multisport activity instead of its legs. It must not bring
// back activities that did not count alone.
func TestMultisportGroupTakesExclusionsOfAllLegs(t *testing.T) {
	for _, excluded := range []int{1, 2} {
		t.Run(fmt.Sprint(excluded), func(t *testing.T) {
			h, userID, ids := multisportGroupTestHandler(t)
			if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET exclude_from_stats = true, exclude_from_heatmap = true
				WHERE id = ANY($1::uuid[])`, ids[:excluded]); err != nil {
				t.Fatal(err)
			}
			w := requestMultisportGroup(t, h, userID, ids)
			var parent model.Activity
			if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || w.Code != http.StatusCreated {
				t.Fatalf("create: status = %d, err = %v", w.Code, err)
			}
			var stats, heatmap bool
			if err := h.DB.Pool.QueryRow(t.Context(), `SELECT exclude_from_totals, exclude_from_heatmap FROM activities WHERE id = $1`,
				parent.ID).Scan(&stats, &heatmap); err != nil {
				t.Fatal(err)
			}
			if want := excluded == 2; stats != want || heatmap != want {
				t.Errorf("excluded from statistics = %t, from heatmap = %t; want %t", stats, heatmap, want)
			}
			if parent.Counting.Excluded("totals") != stats || parent.Counting.Excluded("heatmap") != heatmap {
				t.Errorf("response: excluded from statistics = %t, from heatmap = %t", parent.Counting.Excluded("totals"), parent.Counting.Excluded("heatmap"))
			}
		})
	}
}

func requestActivityDelete(t *testing.T, h *Handler, userID, path string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Delete("/api/v1/activities/{id}/group", h.UngroupActivities)
	router.Delete("/api/v1/activities/{id}", h.DeleteActivity)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequestWithContext(context.WithValue(context.Background(), middleware.UserIDKey, userID),
		http.MethodDelete, "/api/v1/activities/"+path, nil))
	return w
}

// The .meta companion of a leg lists its exclusions. It must follow when the
// leg takes over those of its dissolved multisport activity.
func TestReleasedLegsRewriteTheirCompanion(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	fs := sportFlowShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}, metas: map[string][]byte{}}
	h.ShadowFS = fs
	fileID := uuid.NewString()
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO user_files (id, user_id, file_type, file_name, content_type,
			storage_backend, storage_path, size_bytes, file_hash, has_sidecar, status)
		VALUES ($1, $2, 'activity', 'leg.fit', 'application/octet-stream', 'local', $3, 1, $3, false, 'active')`, fileID, userID, "leg-"+fileID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET file_id = $1 WHERE id = $2`, fileID, ids[0]); err != nil {
		t.Fatal(err)
	}
	w := requestMultisportGroup(t, h, userID, ids)
	var parent model.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, err = %v", w.Code, err)
	}
	if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET exclude_from_stats = true WHERE id = $1`, parent.ID); err != nil {
		t.Fatal(err)
	}
	if w := requestActivityDelete(t, h, userID, parent.ID+"/group"); w.Code != http.StatusNoContent {
		t.Fatalf("dissolve: status = %d, body = %s", w.Code, w.Body)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	var meta struct {
		ExcludeFromStats bool `json:"exclude_from_stats"`
	}
	if err := json.Unmarshal(fs.metas[fileID+".meta"], &meta); err != nil || !meta.ExcludeFromStats {
		t.Fatalf("companion = %s, err = %v; want the exclusion", fs.metas[fileID+".meta"], err)
	}
}

// Dissolving a multisport activity and deleting one of its legs lock the same
// activities. Neither may end in a deadlock.
func TestUngroupActivitiesWhileALegIsDeleted(t *testing.T) {
	h, userID, _ := multisportGroupTestHandler(t)
	for range 10 {
		first, second := uuid.NewString(), uuid.NewString()
		if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at)
			SELECT id, $2, 'running', now() FROM unnest($1::uuid[]) id`, []string{first, second}, userID); err != nil {
			t.Fatal(err)
		}
		w := requestMultisportGroup(t, h, userID, []string{first, second})
		var parent model.Activity
		if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || w.Code != http.StatusCreated {
			t.Fatalf("create: status = %d, err = %v", w.Code, err)
		}
		start, results := make(chan struct{}), make(chan *httptest.ResponseRecorder, 2)
		for _, path := range []string{parent.ID + "/group", first} {
			go func() {
				<-start
				results <- requestActivityDelete(t, h, userID, path)
			}()
		}
		close(start)
		for range cap(results) {
			// The loser of the race may be asked to retry.
			if w := <-results; w.Code != http.StatusNoContent && w.Code != http.StatusConflict {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body)
			}
		}
	}
}

func TestGroupActivitiesWithFusionResults(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("nested=%t", nested), func(t *testing.T) {
			h, user, legs := multisportGroupTestHandler(t)
			db := h.DB
			members := []string{legs[0]}
			merge := func(result string) string {
				source := insertMinimalActivity(t, db, user)
				execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships(merged_id,source_id,user_id,field_key) VALUES($1,$2,$3,'gps')`, result, source, user)
				members = append(members, source)
				return source
			}
			source := merge(legs[0])
			if nested {
				merge(source)
			}
			assertRecordingConflict(t, requestMultisportGroup(t, h, user, []string{source, legs[1]}), "fusion_source")
			g := mergeTestGroup(t, db, user, members)
			insertFusionPair(t, db, user, legs[0], source)
			execFusionTestSQL(t, db, "DELETE FROM activity_derived_recompute_queue WHERE user_id=$1", user)
			assertRecordingConflict(t, requestMultisportGroup(t, h, user, []string{source, legs[1]}), "fusion_source")
			check := func(done bool) {
				t.Helper()
				var dissolved, dismissed bool
				var queued int
				err := db.Pool.QueryRow(t.Context(), `SELECT NOT EXISTS(SELECT FROM recording_groups WHERE id=$1),
					(SELECT dismissed_at IS NOT NULL FROM fusion_candidates WHERE user_id=$2),
					(SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id=ANY($3))`, g, user, members).Scan(&dissolved, &dismissed, &queued)
				want := 0
				if done {
					want = len(members)
				}
				if err != nil || dissolved != done || dismissed != done || queued != want {
					t.Fatalf("dissolved, dismissed, queued: %t %t %d want %t %d (%v)", dissolved, dismissed, queued, done, want, err)
				}
			}
			failing := &Handler{DB: &database.DB{Pool: hookedTestPool(t, queryHook{text: "UPDATE activities SET parent_id = $1", fail: func(string) bool { return true }})}}
			if rr := requestMultisportGroup(t, failing, user, legs); rr.Code != 500 {
				t.Fatalf("failed create: %d %s", rr.Code, rr.Body)
			}
			check(false)
			rr := requestMultisportGroup(t, h, user, legs)
			var parent model.Activity
			if rr.Code != 201 || json.Unmarshal(rr.Body.Bytes(), &parent) != nil {
				t.Fatalf("create: %d %s", rr.Code, rr.Body)
			}
			saved, err := db.GetActivity(t.Context(), parent.ID)
			if err != nil || saved == nil || saved.DistanceM == nil || *saved.DistanceM != 200 {
				t.Fatalf("saved multisport: %v %v", saved, err)
			}
			check(true)
			for i, area := range model.CountingAreas {
				var valid bool
				if err := db.Pool.QueryRow(t.Context(), `SELECT count(*)=2 AND bool_and(a.id=ANY($2::uuid[]))
					FROM activities a WHERE a.user_id=$1 AND `+database.CountedUnitSQL(database.CountingArea(i)), user, legs).Scan(&valid); err != nil || !valid {
					t.Errorf("%s: wrong counted legs %v", area, err)
				}
			}
			if rr := requestActivityDelete(t, h, user, parent.ID+"/group"); rr.Code != 204 {
				t.Fatalf("ungroup %d %s", rr.Code, rr.Body)
			}
			if group, err := db.GetRecordingGroupForActivity(t.Context(), legs[0]); err != nil || group != nil {
				t.Fatalf("group restored %v %v", group, err)
			}
		})
	}
}

func TestGroupActivitiesFusionBlockers(t *testing.T) {
	f := newReleaseFixture(t)
	h, ids := f.h, f.body.ActivityIDs
	standalone := insertMinimalActivity(t, h.DB, f.user)
	legs := []string{ids[0], standalone}
	assertRecordingConflict(t, requestMultisportGroup(t, h, f.user, legs), "release_recordings")
	tx, err := h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), "SET LOCAL skadia.skip_rgm_cleanup='true'"); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertFusionMemberships(t.Context(), tx, []database.FusionMembership{{MergedID: ids[2], SourceID: ids[3], FieldKey: "gps", UserID: f.user}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertRecordingConflict(t, requestMultisportGroup(t, h, f.user, legs), "independent_fusions")
	assertRecordingConflict(t, requestMultisportGroup(t, h, f.user, []string{ids[0], ids[2]}), "independent_fusions")
	if got, err := h.DB.GetRecordingGroupDetails(t.Context(), f.user, f.group); err != nil || len(got.Members) != 4 || len(got.Separation.RevertResults) != 2 {
		t.Fatalf("group changed %v %v", got, err)
	}
}

func TestGroupActivitiesBusyFusion(t *testing.T) {
	f := newReleaseFixture(t)
	h, ids := f.h, f.body.ActivityIDs
	if rr := f.request(t); rr.Code != 200 {
		t.Fatalf("release: %d %s", rr.Code, rr.Body)
	}
	legs := []string{ids[0], ids[2]}
	for sql, id := range map[string]string{
		"": f.user,
		"SELECT FROM recording_groups WHERE id=$1 FOR UPDATE":                 f.group,
		"SELECT FROM recording_group_members WHERE activity_id=$1 FOR UPDATE": ids[1],
		"SELECT FROM activities WHERE id=$1 FOR UPDATE":                       ids[1],
		"SELECT FROM activities WHERE id=$1 FOR NO KEY UPDATE":                ids[2],
	} {
		tx, err := h.DB.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck
		if sql == "" {
			if ok, err := database.TryFusionLockTx(t.Context(), tx, id); err != nil || !ok {
				t.Fatalf("fusion lock: %v", err)
			}
		} else if _, err := tx.Exec(t.Context(), sql, id); err != nil {
			t.Fatal(err)
		}
		assertRecordingConflict(t, requestMultisportGroup(t, h, f.user, legs), fusionCodeBusy)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if rr := requestMultisportGroup(t, h, f.user, legs); rr.Code != 201 {
		t.Fatalf("retry %d %s", rr.Code, rr.Body)
	}
}

func TestGroupActivitiesLegacyFusionSources(t *testing.T) {
	h, user, legs := multisportGroupTestHandler(t)
	sources := []string{insertMinimalActivity(t, h.DB, user), insertMinimalActivity(t, h.DB, user)}
	seedLegacyFusion(t, h.DB, user, legs[0], sources...)
	check := func(ids []string) {
		t.Helper()
		for i, area := range model.CountingAreas {
			var ok bool
			if err := h.DB.Pool.QueryRow(t.Context(), `SELECT count(*)=cardinality($2::uuid[]) AND bool_and(a.id=ANY($2))
				FROM activities a WHERE a.user_id=$1 AND `+database.CountedActivitySQL(database.CountingArea(i)), user, ids).Scan(&ok); err != nil || !ok {
				t.Fatalf("legacy %s: wanted %v, %v", area, ids, err)
			}
		}
	}
	assertRecordingConflict(t, requestMultisportGroup(t, h, user, []string{sources[0], legs[1]}), "fusion_source")
	check(legs)
	if rr := requestRecordingGroup(t, h.RevertFusion, user, legs[0], nil); rr.Code != 204 {
		t.Fatalf("legacy revert %d %s", rr.Code, rr.Body)
	}
	check(append(sources, legs[1]))
}

func TestGroupActivitiesTwoResultGroups(t *testing.T) {
	h, user, legs := multisportGroupTestHandler(t)
	for _, leg := range legs {
		source := insertMinimalActivity(t, h.DB, user)
		execFusionTestSQL(t, h.DB, `INSERT INTO activity_fusion_memberships(merged_id,source_id,user_id,field_key) VALUES($1,$2,$3,'gps')`, leg, source, user)
		mergeTestGroup(t, h.DB, user, []string{leg, source})
	}
	if rr := requestMultisportGroup(t, h, user, legs); rr.Code != 201 {
		t.Fatalf("multisport %d %s", rr.Code, rr.Body)
	}
	for _, leg := range legs {
		if g, err := h.DB.GetRecordingGroupForActivity(t.Context(), leg); err != nil || g != nil {
			t.Fatalf("group left over: %v %v", g, err)
		}
	}
}

func TestGroupActivitiesRejectsBrokenGroup(t *testing.T) {
	for _, kind := range []string{"foreign", "cycle"} {
		t.Run(kind, func(t *testing.T) {
			h, user, legs := multisportGroupTestHandler(t)
			db := h.DB
			source := insertMinimalActivity(t, db, user)
			other := insertMinimalActivity(t, db, user)
			execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships(merged_id,source_id,user_id,field_key)
				VALUES($1,$2,$3,'gps'),($2,$4,$3,'hr')`, legs[0], source, user, other)
			members := []string{legs[0], source, other}
			if kind == "foreign" {
				members = append(members, insertMinimalActivity(t, db, insertTestUser(t, db.Pool)))
			} else {
				// Every other member is reachable from the result. A plain
				// reachability check would incorrectly accept this cycle.
				execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships(merged_id,source_id,user_id,field_key) VALUES($1,$2,$3,'gps')`, other, source, user)
			}
			g := mergeTestGroup(t, db, user, members)
			rr := requestMultisportGroup(t, h, user, legs)
			if kind == "cycle" {
				assertRecordingConflict(t, rr, "groups_changed")
			} else if rr.Code != 400 || bytes.Contains(rr.Body.Bytes(), []byte(members[3])) {
				t.Fatalf("foreign member: %d %s", rr.Code, rr.Body)
			}
			var count int
			if err := db.Pool.QueryRow(t.Context(), "SELECT count(*) FROM recording_group_members WHERE group_id=$1", g).Scan(&count); err != nil || count != len(members) {
				t.Fatalf("changed group: %d %v", count, err)
			}
		})
	}
}

func TestGroupActivitiesSecondGroupRollback(t *testing.T) {
	h, user, legs := multisportGroupTestHandler(t)
	db := h.DB
	var last string
	for _, leg := range legs {
		source := insertMinimalActivity(t, db, user)
		execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships(merged_id,source_id,user_id,field_key) VALUES($1,$2,$3,'gps')`, leg, source, user)
		g := mergeTestGroup(t, db, user, []string{leg, source})
		last = max(last, g)
		insertFusionPair(t, db, user, leg, source)
	}
	// Groups are locked and processed in ID order.
	execFusionTestSQL(t, db, "INSERT INTO recording_group_members(group_id,activity_id) VALUES($1,$2)", last, insertMinimalActivity(t, db, user))
	execFusionTestSQL(t, db, "DELETE FROM activity_derived_recompute_queue WHERE user_id=$1", user)
	state := func() string {
		t.Helper()
		var snapshot string
		var queue int
		err := db.Pool.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(g ORDER BY id) FROM recording_groups g WHERE user_id=$1),
			(SELECT jsonb_agg(m ORDER BY activity_id) FROM recording_group_members m JOIN recording_groups g ON m.group_id=g.id WHERE g.user_id=$1),
			(SELECT jsonb_agg(a ORDER BY id) FROM activities a WHERE user_id=$1),
			(SELECT jsonb_agg(f ORDER BY merged_id,source_id) FROM activity_fusion_memberships f WHERE user_id=$1),
			(SELECT jsonb_agg(p ORDER BY activity_id_a) FROM fusion_candidates p WHERE user_id=$1::uuid::text))::text,
			(SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id=$1)`, user).Scan(&snapshot, &queue)
		if err != nil || queue != 0 {
			t.Fatalf("queue %d %v", queue, err)
		}
		return snapshot
	}
	before := state()
	assertRecordingConflict(t, requestMultisportGroup(t, h, user, legs), "release_recordings")
	if state() != before {
		t.Fatal("failed selection changed groups, activities, links or pairs")
	}
}

func TestGroupActivitiesCountingAfterDissolution(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("nested=%t", nested), func(t *testing.T) {
			run := func(previous bool) []string {
				t.Helper()
				h, user, legs := multisportGroupTestHandler(t)
				db := h.DB
				result := legs[0]
				members := []string{result}
				for {
					source := insertMinimalActivity(t, db, user)
					execFusionTestSQL(t, db, `INSERT INTO activity_fusion_memberships(merged_id,source_id,user_id,field_key) VALUES($1,$2,$3,'gps')`, result, source, user)
					members = append(members, source)
					if !nested || len(members) == 3 {
						break
					}
					result = source
				}
				g := mergeTestGroup(t, db, user, members)
				execFusionTestSQL(t, db, "UPDATE activities SET exclude_from_load=true,exclude_from_heatmap=true WHERE id=$1", legs[0])
				execFusionTestSQL(t, db, "UPDATE activities SET exclude_from_load=true,exclude_from_records=true WHERE id=$1", legs[1])
				if previous {
					// Reproduce the former two-request path directly. The public
					// dissolution endpoint now protects these groups.
					execFusionTestSQL(t, db, "UPDATE activities SET is_group_secondary=false WHERE user_id=$1", user)
					execFusionTestSQL(t, db, "DELETE FROM recording_groups WHERE id=$1", g)
				}
				rr := requestMultisportGroup(t, h, user, legs)
				var parent model.Activity
				if rr.Code != 201 || json.Unmarshal(rr.Body.Bytes(), &parent) != nil {
					t.Fatalf("create %d %s", rr.Code, rr.Body)
				}
				var observed []string
				counts := func() {
					t.Helper()
					for i, area := range model.CountingAreas {
						var got string
						err := db.Pool.QueryRow(t.Context(), `SELECT COALESCE(string_agg(
							CASE a.id WHEN $2 THEN 'result' WHEN $3 THEN 'other' WHEN $4 THEN 'parent' ELSE 'source' END,
							',') FILTER (WHERE `+database.CountedActivitySQL(database.CountingArea(i))+`),'')
							FROM activities a WHERE a.user_id=$1`, user, legs[0], legs[1], parent.ID).Scan(&got)
						if err != nil || strings.Contains(got, "source") {
							t.Fatalf("%s %q %v", area, got, err)
						}
						roles := strings.Split(got, ",")
						slices.Sort(roles)
						observed = append(observed, strings.Join(roles, ","))
					}
				}
				counts()
				if rr := requestActivityDelete(t, h, user, parent.ID+"/group"); rr.Code != 204 {
					t.Fatalf("ungroup %d %s", rr.Code, rr.Body)
				}
				counts()
				return observed
			}
			previous, current := run(true), run(false)
			if !slices.Equal(previous, current) || current[database.CountingLoad] != "" || current[len(model.CountingAreas)+int(database.CountingTotals)] != "other,result" {
				t.Fatalf("former path %v, now %v", previous, current)
			}
		})
	}
}
