package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const activityObservationPath = "/api/v1/activities/"

func activityObservationHandlers(h *Handler) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"events": h.HandleGetActivityEvents,
		"jumps":  h.HandleGetActivityJumps,
		"sets":   h.HandleGetActivitySets,
	}
}

func activityObservationRouter(h *Handler) chi.Router {
	router := chi.NewRouter()
	for key, handle := range activityObservationHandlers(h) {
		router.Get(activityObservationPath+"{id}/"+key, handle)
	}
	return router
}

func observationRequest(ctx context.Context, path, account string) *http.Request {
	ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	return httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
}

func requireObservationProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", rec.Code, status, rec.Body)
	}
	if detail == "" {
		return
	}
	var problem model.ProblemDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || problem.Detail != detail {
		t.Fatalf("problem detail %q, want %q (decode error: %v)", problem.Detail, detail, err)
	}
}

func insertObservationTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	username := "observations-test-" + uuid.NewString()
	var id string
	if err := pool.QueryRow(t.Context(), `
        INSERT INTO users (username, email, registration_source)
        VALUES ($1, $2, 'test') RETURNING id
    `, username, username+"@example.test").Scan(&id); err != nil {
		t.Fatalf("insert observation test account: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id = $1", id); err != nil {
			t.Errorf("delete observation test account: %v", err)
		}
	})
	return id
}

func insertObservationTestActivity(t *testing.T, pool *pgxpool.Pool, userID string, startedAt time.Time) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `
        INSERT INTO activities (user_id, sport_type, started_at)
        VALUES ($1, 'cycling', $2) RETURNING id
    `, userID, startedAt).Scan(&id); err != nil {
		t.Fatalf("insert observation test activity: %v", err)
	}
	return id
}

func TestGetActivityObservations_OwnershipAndPagination(t *testing.T) {
	ctx := t.Context()
	fixturePool := testdb.Open(t)
	a := insertObservationTestUser(t, fixturePool)
	b := insertObservationTestUser(t, fixturePool)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	own := insertObservationTestActivity(t, fixturePool, a, base)
	empty := insertObservationTestActivity(t, fixturePool, a, base.Add(time.Hour))
	foreign := insertObservationTestActivity(t, fixturePool, b, base)

	// The synthetic test login can switch roles, but its pool starts in the
	// readonly role without an account. A query outside the bound transaction
	// cannot read the fixture. The second test uses a login that cannot switch.
	cfg := fixturePool.Config()
	cfg.MaxConns = 1
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	requestPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requestPool.Close)
	h := &Handler{DB: &database.DB{Pool: requestPool}}
	router := activityObservationRouter(h)

	timestamp := func(i int) string { return base.Add(time.Duration(i) * time.Second).Format(time.RFC3339) }
	for _, tc := range []struct {
		key                   string
		seedSQL               string
		defaultLimit, maximum int
		first, second         map[string]any
	}{
		{"events", `INSERT INTO activity_events (activity_id, timestamp, event, event_type, data)
			SELECT $1, $3::timestamptz + interval '1 second' * i, i, 1, CASE WHEN i = 1 THEN 42 END
			FROM generate_series($2::integer, 1, -1) AS i`, 100, 500,
			map[string]any{"timestamp": timestamp(1), "event": 1.0, "event_type": 1.0, "data": 42.0},
			map[string]any{"timestamp": timestamp(2), "event": 2.0, "event_type": 1.0}},
		{"jumps", `INSERT INTO activity_jumps (activity_id, timestamp, distance_m, height_m)
			SELECT $1, $3::timestamptz + interval '1 second' * i, i, CASE WHEN i = 1 THEN 0.5 END
			FROM generate_series($2::integer, 1, -1) AS i`, 50, 200,
			map[string]any{"timestamp": timestamp(1), "distance_m": 1.0, "height_m": 0.5},
			map[string]any{"timestamp": timestamp(2), "distance_m": 2.0}},
		{"sets", `INSERT INTO activity_sets (activity_id, message_index, timestamp, exercise_categories)
			SELECT $1, i, $3::timestamptz - interval '1 second' * i, CASE WHEN i = 1 THEN ARRAY[4,9]::smallint[] END
			FROM generate_series($2::integer, 1, -1) AS i`, 50, 200,
			map[string]any{"message_index": 1.0, "timestamp": timestamp(-1), "exercise_categories": []any{4.0, 9.0}},
			map[string]any{"message_index": 2.0, "timestamp": timestamp(-2)}},
	} {
		t.Run(tc.key, func(t *testing.T) {
			if _, err := fixturePool.Exec(ctx, tc.seedSQL, own, tc.maximum+1, base); err != nil {
				t.Fatal(err)
			}
			if _, err := fixturePool.Exec(ctx, tc.seedSQL, foreign, 1, base); err != nil {
				t.Fatal(err)
			}
			for _, page := range []struct {
				name, id, account, query string
				count                    int
				first                    map[string]any
			}{
				{"default", own, a, "", tc.defaultLimit, tc.first},
				{"invalid pagination", own, a, "?limit=invalid&offset=-1", tc.defaultLimit, tc.first},
				{"nonpositive limit", own, a, "?limit=0", tc.defaultLimit, tc.first},
				{"limited page", own, a, "?limit=1&offset=1", 1, tc.second},
				{"maximum", own, a, "?limit=900", tc.maximum, tc.first},
				{"out of range", own, a, "?offset=900", 0, nil},
				{"empty owner", empty, a, "", 0, nil},
				{"other owner", foreign, b, "", 1, tc.first},
			} {
				t.Run(page.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, observationRequest(ctx, activityObservationPath+page.id+"/"+tc.key+page.query, page.account))
					if rec.Code != http.StatusOK {
						t.Fatalf("HTTP %d, want 200: %s", rec.Code, rec.Body)
					}
					var envelope map[string][]map[string]any
					err := json.Unmarshal(rec.Body.Bytes(), &envelope)
					rows := envelope[tc.key]
					if err != nil || len(envelope) != 1 || rows == nil || len(rows) != page.count {
						t.Fatalf("want %q array with %d rows: got %d rows (%v), body %s", tc.key, page.count, len(rows), err, rec.Body)
					}
					if page.count > 0 {
						stamp, _ := rows[0]["timestamp"].(string)
						parsed, err := time.Parse(time.RFC3339Nano, stamp)
						if err != nil {
							t.Fatalf("invalid timestamp %q: %v", stamp, err)
						}
						rows[0]["timestamp"] = parsed.UTC().Format(time.RFC3339Nano)
						if !reflect.DeepEqual(rows[0], page.first) {
							t.Fatalf("first row = %v, want %v", rows[0], page.first)
						}
					}
				})
			}
			for _, negative := range []struct {
				name, id, account string
				status            int
				detail            string
			}{
				{"foreign", foreign, a, http.StatusNotFound, "activity not found"},
				{"unknown", uuid.NewString(), a, http.StatusNotFound, "activity not found"},
				{"invalid", "not-a-uuid", a, http.StatusNotFound, "activity not found"},
				{"invalid wrapper", "x" + own + "y", a, http.StatusNotFound, "activity not found"},
				{"unauthenticated", own, "", http.StatusUnauthorized, ""},
			} {
				t.Run(negative.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, observationRequest(ctx, activityObservationPath+negative.id+"/"+tc.key, negative.account))
					requireObservationProblem(t, rec, negative.status, negative.detail)
				})
			}
			t.Run("missing ID", func(t *testing.T) {
				rec := httptest.NewRecorder()
				activityObservationHandlers(h)[tc.key].ServeHTTP(rec, observationRequest(ctx, activityObservationPath+tc.key, a))
				requireObservationProblem(t, rec, http.StatusBadRequest, "missing activity ID")
			})
			t.Run("canceled DB context", func(t *testing.T) {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, observationRequest(canceled, activityObservationPath+own+"/"+tc.key, a))
				requireObservationProblem(t, rec, http.StatusInternalServerError, "")
			})
		})
	}
	var role, account string
	if err := requestPool.QueryRow(ctx, `SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &account); err != nil || role != readonly || account != "" {
		t.Fatalf("pool binding leaked: %q/%q, %v; want %q and unset account", role, account, err, readonly)
	}
}

func TestGetActivityObservations_DeniedRequestRoleFailsClosed(t *testing.T) {
	owner := testdb.Open(t)
	account := insertObservationTestUser(t, owner)
	id := insertObservationTestActivity(t, owner, account, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	h := &Handler{DB: &database.DB{Pool: testdb.OpenReadonly(t)}}
	router := activityObservationRouter(h)
	for _, key := range []string{"events", "jumps", "sets"} {
		t.Run(key, func(t *testing.T) {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, observationRequest(t.Context(), activityObservationPath+id+"/"+key, account))
			requireObservationProblem(t, rec, http.StatusInternalServerError, "database error")
		})
	}
}
