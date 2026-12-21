package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

func detailReadsRouter(pool *pgxpool.Pool) chi.Router {
	h := &Handler{DB: &database.DB{Pool: pool}}
	router := chi.NewRouter()
	router.Get("/activities/{id}/lengths", h.GetLengths)
	router.Get("/activities/{id}/climb-pro", h.GetClimbProEvents)
	return router
}

func detailReadsRequest(ctx context.Context, id, key, account string) *http.Request {
	ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	return httptest.NewRequest(http.MethodGet, "/activities/"+id+"/"+key, nil).WithContext(ctx)
}

func detailReadsProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	var problem model.ProblemDetail
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Detail != detail {
		t.Fatalf("want HTTP %d detail %q, got HTTP %d: %s", status, detail, rec.Code, rec.Body)
	}
}

func detailReadsUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	name := "detail-test-" + uuid.NewString()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id = $1", id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func detailReadsActivity(t *testing.T, pool *pgxpool.Pool, account string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'swimming', '2026-01-02T03:04:05Z') RETURNING id`, account).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Both login modes must return the same stored detail data. Starting the pool
// in readonly without an account makes an unbound pool read fail this contract.
func TestActivityDetailReads_Contract(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := detailReadsUser(t, fixture), detailReadsUser(t, fixture)
	own, empty, foreign := detailReadsActivity(t, fixture, a), detailReadsActivity(t, fixture, a), detailReadsActivity(t, fixture, b)
	first, second := uuid.NewString(), uuid.NewString()
	cases := []struct {
		key, seed string
		want      []map[string]any
	}{
		{"lengths", `INSERT INTO activity_lengths
			(id, activity_id, message_index, start_time, end_time, total_elapsed_time_s, total_timer_time_s,
			total_strokes, total_calories, avg_speed_ms, avg_swimming_cadence, swim_stroke, length_type)
			VALUES ($3, $1, 2, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL),
			($2, $1, 1, '2026-01-02T03:04:05Z', '2026-01-02T03:04:35Z', 30, 25, 0, 7, 1.5, 40, 'freestyle', 'active')`,
			[]map[string]any{
				{"id": first, "length_index": 1.0, "start_time": "2026-01-02T03:04:05Z", "end_time": "2026-01-02T03:04:35Z", "elapsed_time_s": 30.0, "timer_time_s": 25.0, "total_strokes": 0.0, "total_calories": 7.0, "avg_speed_ms": 1.5, "avg_swimming_cadence": 40.0, "swim_stroke": "freestyle", "length_type": "active"},
				{"id": second, "length_index": 2.0},
			}},
		{"climb-pro", `INSERT INTO activity_climb_pro_events
			(id, activity_id, timestamp, event_type, climb_number, climb_category, current_dist_m, lat, lng)
			VALUES ($3, $1, NULL, NULL, NULL, NULL, NULL, NULL, NULL),
			($2, $1, '2026-01-02T03:04:05Z', 'start', 1, 2, 0, 0, 0)`,
			[]map[string]any{
				{"id": first, "timestamp": "2026-01-02T03:04:05Z", "event_type": "start", "climb_number": 1.0, "climb_category": 2.0, "current_dist_m": 0.0, "lat": 0.0, "lng": 0.0},
				{"id": second},
			}},
	}
	for _, tc := range cases {
		if _, err := fixture.Exec(t.Context(), tc.seed, own, first, second); err != nil {
			t.Fatal(err)
		}
	}
	cfg := fixture.Config()
	cfg.MaxConns = 1
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	requestPool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requestPool.Close)

	for _, mode := range []struct {
		name string
		pool *pgxpool.Pool
	}{{"bootstrap", fixture}, {"request", requestPool}} {
		t.Run(mode.name, func(t *testing.T) {
			router := detailReadsRouter(mode.pool)
			for _, tc := range cases {
				t.Run(tc.key, func(t *testing.T) {
					for _, id := range []string{own, strings.ToUpper(own), strings.ReplaceAll(own, "-", ""), "{" + own + "}"} {
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, detailReadsRequest(t.Context(), id, tc.key, a))
						var got []map[string]any
						if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
							t.Fatalf("populated HTTP %d: %s", rec.Code, rec.Body)
						}
						for _, row := range got {
							for _, key := range []string{"timestamp", "start_time", "end_time"} {
								if stamp, ok := row[key].(string); ok {
									parsed, err := time.Parse(time.RFC3339Nano, stamp)
									if err != nil {
										t.Fatal(err)
									}
									row[key] = parsed.UTC().Format(time.RFC3339Nano)
								}
							}
						}
						if !reflect.DeepEqual(got, tc.want) {
							t.Fatalf("got %#v, want %#v", got, tc.want)
						}
					}
					for _, item := range []struct{ id, account string }{{empty, a}, {foreign, b}} {
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, detailReadsRequest(t.Context(), item.id, tc.key, item.account))
						if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
							t.Fatalf("empty HTTP %d: %s", rec.Code, rec.Body)
						}
					}
					for _, id := range []string{foreign, uuid.NewString(), "not-a-uuid"} {
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, detailReadsRequest(t.Context(), id, tc.key, a))
						detailReadsProblem(t, rec, http.StatusNotFound, "activity not found")
					}
					for _, id := range []string{"urn:uuid:" + own} {
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, detailReadsRequest(t.Context(), id, tc.key, a))
						detailReadsProblem(t, rec, http.StatusInternalServerError, "failed to load activity")
					}
					ctx, cancel := context.WithCancel(t.Context())
					cancel()
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, detailReadsRequest(ctx, own, tc.key, a))
					detailReadsProblem(t, rec, http.StatusInternalServerError, "failed to load activity")
				})
			}
		})
	}
	var role, account string
	if err := requestPool.QueryRow(t.Context(), `SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &account); err != nil || role != readonly || account != "" {
		t.Fatalf("pool binding = %q/%q (%v), want readonly and unset account", role, account, err)
	}
}

func TestActivityDetailReads_MissingIdentity(t *testing.T) {
	h := &Handler{}
	for key, handle := range map[string]http.HandlerFunc{"lengths": h.GetLengths, "climb-pro": h.GetClimbProEvents} {
		t.Run(key, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handle(rec, detailReadsRequest(t.Context(), "", key, ""))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("HTTP %d, want 401", rec.Code)
			}
			rec = httptest.NewRecorder()
			handle(rec, detailReadsRequest(t.Context(), "", key, uuid.NewString()))
			detailReadsProblem(t, rec, http.StatusBadRequest, "missing activity ID")
		})
	}
}

func TestActivityDetailReads_DeniedRequestRole(t *testing.T) {
	fixture := testdb.Open(t)
	account := detailReadsUser(t, fixture)
	id := detailReadsActivity(t, fixture, account)
	router := detailReadsRouter(testdb.OpenReadonly(t))
	for _, key := range []string{"lengths", "climb-pro"} {
		t.Run(key, func(t *testing.T) {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, detailReadsRequest(t.Context(), id, key, account))
			detailReadsProblem(t, rec, http.StatusInternalServerError, "failed to load activity")
		})
	}
}

func TestActivityDetailReads_ErrorDetails(t *testing.T) {
	for _, detail := range []string{"failed to get lengths", "failed to get climb pro events"} {
		t.Run(detail, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				err    error
				status int
				detail string
			}{
				{"parent", context.Canceled, http.StatusInternalServerError, "failed to load activity"},
				{"child", fmt.Errorf("%w: synthetic read failure", database.ErrActivityDetailRead), http.StatusInternalServerError, detail},
				{"not found", database.ErrActivityNotFound, http.StatusNotFound, "activity not found"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodGet, "/activities/example/lengths", nil)
					if !handleActivityDetailReadError(rec, req, tc.err, detail) {
						t.Fatal("error was not handled")
					}
					detailReadsProblem(t, rec, tc.status, tc.detail)
				})
			}
		})
	}
	if handleActivityDetailReadError(httptest.NewRecorder(), nil, nil, "unused") {
		t.Fatal("nil error was handled")
	}
}
