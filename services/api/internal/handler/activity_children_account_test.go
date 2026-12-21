package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func childrenAccountExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func childrenAccountUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	childrenAccountExec(t, pool, `INSERT INTO users (id, username, email, registration_source)
		VALUES ($1,$2,$3,'test')`, id, "children-read-"+id, id+"@example.test")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id=$1", id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func childrenAccountActivity(t *testing.T, pool *pgxpool.Pool, account string, parent *string, minute int) string {
	t.Helper()
	id := uuid.NewString()
	started := time.Date(2026, 1, 2, 3, minute, 0, 0, time.UTC)
	childrenAccountExec(t, pool, `INSERT INTO activities (id,user_id,sport_type,parent_id,started_at,is_indoor)
		VALUES ($1,$2,'running',$3,$4,true)`, id, account, parent, started)
	return id
}

func childrenAccountRouter(pool *pgxpool.Pool) chi.Router {
	router := chi.NewRouter()
	enforcer := middleware.NewAPIScopeEnforcer(router, middleware.DefaultAPIScopePolicy())
	router.Use(enforcer.Middleware)
	h := &Handler{DB: &database.DB{Pool: pool}}
	router.Get("/api/v1/activities/{id}/children", h.GetChildActivities)
	enforcer.Freeze()
	return router
}

func childrenAccountGET(t *testing.T, router chi.Router, account, id string, scopes ...string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if account != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	}
	if len(scopes) > 0 {
		ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
		ctx = context.WithValue(ctx, middleware.APIKeyScopesKey, scopes)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/children", nil).WithContext(ctx))
	return rec
}

func childrenAccountProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	var problem model.ProblemDetail
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Status != status || problem.Detail != detail {
		t.Fatalf("want HTTP %d detail %q, got HTTP %d: %s", status, detail, rec.Code, rec.Body)
	}
}

func childrenAccountResponse(t *testing.T, rec *httptest.ResponseRecorder) []model.Activity {
	t.Helper()
	var response struct {
		Children []model.Activity `json:"children"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Children == nil {
		t.Fatalf("want HTTP 200 children array, got HTTP %d: %s", rec.Code, rec.Body)
	}
	return response.Children
}

func childrenAccountModes(t *testing.T, fixture *pgxpool.Pool, run func(*testing.T, *pgxpool.Config)) {
	t.Helper()
	for _, mode := range []string{"bootstrap", "readonly-start"} {
		t.Run(mode, func(t *testing.T) {
			cfg := fixture.Config()
			if mode == "readonly-start" {
				// Use the stock test login with readonly as the effective role.
				// The login can still install the transaction-local request role.
				readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
				cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
					_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
					return err
				}
			}
			cfg.MaxConns = 1
			run(t, cfg)
		})
	}
}

func childrenAccountPool(t *testing.T, cfg *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestChildrenAccountHTTPAccess(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := childrenAccountUser(t, fixture), childrenAccountUser(t, fixture)
	own := childrenAccountActivity(t, fixture, a, nil, 0)
	foreign := childrenAccountActivity(t, fixture, b, nil, 0)
	childrenAccountModes(t, fixture, func(t *testing.T, cfg *pgxpool.Config) {
		router := childrenAccountRouter(childrenAccountPool(t, cfg))
		for _, tc := range []struct {
			name, account, id, detail string
			status                    int
		}{
			{"anonymous", "", own, "no user ID in context", http.StatusUnauthorized},
			{"foreign", a, foreign, "activity not found", http.StatusNotFound},
			{"missing", a, uuid.NewString(), "activity not found", http.StatusNotFound},
			{"malformed", a, "not-a-uuid", "failed to load parent activity", http.StatusInternalServerError},
		} {
			t.Run(tc.name, func(t *testing.T) {
				childrenAccountProblem(t, childrenAccountGET(t, router, tc.account, tc.id), tc.status, tc.detail)
			})
		}
		for _, tc := range []struct{ name, account, id string }{{"owner", a, own}, {"other-owner", b, foreign}, {"owner-reused", a, own}} {
			t.Run(tc.name, func(t *testing.T) {
				rec := childrenAccountGET(t, router, tc.account, tc.id)
				if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"children":[]}` {
					t.Fatalf("want empty children array, got HTTP %d: %s", rec.Code, rec.Body)
				}
			})
		}
		t.Run("read-key", func(t *testing.T) {
			if got := childrenAccountResponse(t, childrenAccountGET(t, router, a, own, middleware.ScopeActivitiesRead)); len(got) != 0 {
				t.Fatalf("children = %v, want empty", got)
			}
			childrenAccountProblem(t, childrenAccountGET(t, router, a, foreign, middleware.ScopeActivitiesRead), http.StatusNotFound, "activity not found")
		})
		t.Run("wrong-scope", func(t *testing.T) {
			rec := childrenAccountGET(t, router, a, own, middleware.ScopeRoutesRead)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("want HTTP 403, got HTTP %d: %s", rec.Code, rec.Body)
			}
		})
	})
}

func TestChildrenAccountTitlesAndFusion(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := childrenAccountUser(t, fixture), childrenAccountUser(t, fixture)
	parent := childrenAccountActivity(t, fixture, a, nil, 0)
	children := make([]string, 3)
	// Deliberately insert out of chronological order.
	for i := 2; i >= 0; i-- {
		children[i] = childrenAccountActivity(t, fixture, a, &parent, i+1)
	}
	unrelated := childrenAccountActivity(t, fixture, b, &parent, 0)
	childrenAccountExec(t, fixture, `UPDATE activities SET title='  Manual stage  ', title_auto='Automatic manual', title_is_manual=true WHERE id=$1`, children[0])
	childrenAccountExec(t, fixture, `UPDATE activities SET title=' Source stage ', title_auto=' Automatic stage ', title_is_manual=false WHERE id=$1`, children[1])
	source := childrenAccountActivity(t, fixture, a, nil, 6)
	merged := childrenAccountActivity(t, fixture, a, nil, 7)
	childrenAccountExec(t, fixture, `INSERT INTO activity_fusion_memberships (merged_id,source_id,field_key,user_id)
		VALUES ($1,$2,'power',$5),($1,$3,'gps',$5),($1,$2,'gps',$5),($4,$2,'gps',$5)`, children[0], children[1], source, merged, a)
	// Model inconsistent stored metadata in the synthetic database. The
	// membership's account alone does not make either related activity visible.
	childrenAccountExec(t, fixture, `INSERT INTO activity_fusion_memberships (merged_id,source_id,field_key,user_id)
		VALUES ($1,$2,'gps',$4),($2,$3,'gps',$4)`, children[0], unrelated, children[1], a)
	sources := []string{children[1], source}
	sort.Strings(sources)
	wantMembers := []model.FusionMembershipResponse{{SourceID: sources[0], FieldKey: "gps"}, {SourceID: sources[1], FieldKey: "gps"}, {SourceID: children[1], FieldKey: "power"}}

	childrenAccountModes(t, fixture, func(t *testing.T, cfg *pgxpool.Config) {
		router := childrenAccountRouter(childrenAccountPool(t, cfg))
		for _, tc := range []struct {
			name, policy, wantDisplay string
			enabled                   bool
		}{
			{"auto-first", "auto_first", "Automatic stage", true},
			{"source-first", "source_first", "Source stage", true},
			{"auto-disabled", "auto_first", "Source stage", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				childrenAccountExec(t, fixture, `INSERT INTO user_enrichment_settings (user_id,enable_auto_naming,auto_title_display_policy)
					VALUES ($1,$2,$3) ON CONFLICT (user_id) DO UPDATE SET enable_auto_naming=EXCLUDED.enable_auto_naming, auto_title_display_policy=EXCLUDED.auto_title_display_policy`, a, tc.enabled, tc.policy)
				got := childrenAccountResponse(t, childrenAccountGET(t, router, a, parent, middleware.ScopeActivitiesRead))
				if len(got) != len(children) {
					t.Fatalf("children count = %d, want %d", len(got), len(children))
				}
				for i, child := range got {
					if child.ID != children[i] || child.UserID != a || child.ParentID == nil || *child.ParentID != parent || child.Tags == nil {
						t.Fatalf("child %d identity/order/shape = %+v", i, child)
					}
				}
				if got[0].Title == nil || *got[0].Title != "  Manual stage  " || got[0].DisplayTitle == nil || *got[0].DisplayTitle != "Manual stage" || !got[0].TitleIsManual {
					t.Fatalf("manual title precedence changed: %+v", got[0])
				}
				if got[1].Title == nil || *got[1].Title != " Source stage " || got[1].TitleAuto == nil || *got[1].TitleAuto != " Automatic stage " || got[1].DisplayTitle == nil || *got[1].DisplayTitle != tc.wantDisplay || got[1].TitleIsManual {
					t.Fatalf("source/automatic title precedence changed: %+v", got[1])
				}
				if got[2].Title != nil || got[2].DisplayTitle != nil || got[2].TitleAuto != nil || got[2].TitleIsManual {
					t.Fatalf("unnamed child unexpectedly gained a title: %+v", got[2])
				}
				if !reflect.DeepEqual(got[0].FusionMemberships, wantMembers) || len(got[1].FusionMemberships) != 0 || len(got[2].FusionMemberships) != 0 {
					t.Fatalf("expected only the ordered same-account fusion memberships: %+v", got)
				}
				if counts := [3]int{got[0].FusionSourceCount, got[1].FusionSourceCount, got[2].FusionSourceCount}; counts != [3]int{0, 2, 0} {
					t.Fatalf("same-account distinct fusion source counts = %v, want [0 2 0]", counts)
				}
			})
		}
	})
}

// Fail one statement on the synthetic test connection, without changing
// schemas or permissions. The connection is left in PostgreSQL's failed
// transaction state so optional reads must actually restore their savepoint.
type childrenAccountFault struct {
	part      string
	called    bool
	serverErr error
	status    byte
}

func (trace *childrenAccountFault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.Join(strings.Fields(strings.ToLower(data.SQL)), "")
	part := ""
	if strings.Contains(sql, "activity_fusion_memberships") {
		part = "memberships"
		if strings.Contains(sql, "count(distinct") {
			part = "counts"
		}
	} else if strings.Contains(sql, "title_auto") && strings.Contains(sql, "parent_id") && strings.Contains(sql, "orderby") {
		part = "children"
	}
	if !trace.called && part == trace.part {
		trace.called = true
		_, trace.serverErr = conn.PgConn().Exec(ctx, "SELECT 1 / 0").ReadAll()
		trace.status = conn.PgConn().TxStatus()
	}
	return ctx
}

func (*childrenAccountFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestChildrenAccountReadFailures(t *testing.T) {
	fixture := testdb.Open(t)
	account := childrenAccountUser(t, fixture)
	parent := childrenAccountActivity(t, fixture, account, nil, 0)
	merged := childrenAccountActivity(t, fixture, account, &parent, 1)
	source := childrenAccountActivity(t, fixture, account, &parent, 2)
	childrenAccountExec(t, fixture, `INSERT INTO activity_fusion_memberships (merged_id,source_id,field_key,user_id)
		VALUES ($1,$2,'gps',$3)`, merged, source, account)
	childrenAccountModes(t, fixture, func(t *testing.T, cfg *pgxpool.Config) {
		for _, part := range []string{"children", "memberships", "counts"} {
			t.Run(part, func(t *testing.T) {
				trace := &childrenAccountFault{part: part}
				faultCfg := cfg.Copy()
				faultCfg.ConnConfig.Tracer = trace
				router := childrenAccountRouter(childrenAccountPool(t, faultCfg))
				rec := childrenAccountGET(t, router, account, parent)
				var pgErr *pgconn.PgError
				if !trace.called || !errors.As(trace.serverErr, &pgErr) || pgErr.Code != "22012" || trace.status != 'E' {
					t.Fatalf("expected injected transaction failure: called=%v status=%c error=%v", trace.called, trace.status, trace.serverErr)
				}
				if part == "children" {
					childrenAccountProblem(t, rec, http.StatusInternalServerError, "failed to get child activities")
				} else {
					got := childrenAccountResponse(t, rec)
					if len(got) != 2 || got[0].ID != merged || got[1].ID != source {
						t.Fatalf("base children changed on optional failure: %+v", got)
					}
					var raw struct {
						Children []map[string]json.RawMessage `json:"children"`
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
						t.Fatal(err)
					}
					for _, child := range raw.Children {
						for _, key := range []string{"fusion_memberships", "fusion_source_count"} {
							if _, exists := child[key]; exists {
								t.Fatalf("optional failure retained partial %q: %s", key, rec.Body)
							}
						}
					}
				}
				// The same one-connection pool must remain usable after rollback.
				got := childrenAccountResponse(t, childrenAccountGET(t, router, account, parent))
				want := []model.FusionMembershipResponse{{SourceID: source, FieldKey: "gps"}}
				if len(got) != 2 || !reflect.DeepEqual(got[0].FusionMemberships, want) || got[1].FusionSourceCount != 1 {
					t.Fatalf("healthy request after failure lost fusion data: %+v", got)
				}
			})
		}
	})
}
