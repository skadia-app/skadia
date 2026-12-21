package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

type activityChildrenSignInFixture struct {
	account, parent, child, email             string
	sourceTitle, automaticTitle, displayTitle string
}

func seedActivityChildrenSignIn(t *testing.T, pool *pgxpool.Pool, hash, suffix, policy string) activityChildrenSignInFixture {
	t.Helper()
	f := activityChildrenSignInFixture{
		account:        uuid.NewString(),
		parent:         uuid.NewString(),
		child:          uuid.NewString(),
		sourceTitle:    "Imported stage " + suffix,
		automaticTitle: "Automatic stage " + suffix,
	}
	f.displayTitle = f.sourceTitle
	if policy == "auto_first" {
		f.displayTitle = f.automaticTitle
	}
	username := "test_children_" + f.account[:8]
	f.email = username + "@example.test"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users (id, username, email, password_hash, registration_source, email_verified, is_active)
		VALUES ($1,$2,$3,$4,'test',true,true)`, f.account, username, f.email, hash)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id=$1", f.account); err != nil {
			t.Errorf("delete synthetic account: %v", err)
		}
	})
	exec(`INSERT INTO user_enrichment_settings (user_id, enable_auto_naming, auto_title_display_policy)
		VALUES ($1,true,$2) ON CONFLICT (user_id) DO UPDATE
		SET enable_auto_naming=EXCLUDED.enable_auto_naming, auto_title_display_policy=EXCLUDED.auto_title_display_policy`, f.account, policy)
	exec(`INSERT INTO activities (id,user_id,sport_type,parent_id,started_at,title,title_auto)
		VALUES ($1,$2,'multisport',NULL,'2026-01-02T03:04:00Z',NULL,NULL),
		       ($3,$2,'running',$1,'2026-01-02T03:05:00Z',$4,$5)`, f.parent, f.account, f.child, f.sourceTitle, f.automaticTitle)
	return f
}

func activityChildrenReadonlyStart(t *testing.T, fixture *pgxpool.Pool) (*pgxpool.Pool, func()) {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	sessionLogin := cfg.ConnConfig.User
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	checkIdleRole := func() {
		t.Helper()
		var session, effective, account string
		var canReadTitleSettings bool
		err := pool.QueryRow(t.Context(), `SELECT session_user, current_user,
			COALESCE(current_setting('app.current_user_id', true), ''),
			has_column_privilege(current_user, 'public.user_enrichment_settings', 'enable_auto_naming', 'SELECT')`).
			Scan(&session, &effective, &account, &canReadTitleSettings)
		if err != nil {
			t.Fatal(err)
		}
		if session != sessionLogin || effective != readonly || account != "" || canReadTitleSettings {
			t.Fatalf("expected stock login with idle readonly role and no account binding or title-settings grant; got session=%q role=%q bound=%t grant=%t",
				session, effective, account != "", canReadTitleSettings)
		}
	}
	return pool, checkIdleRole
}

func activityChildrenSignInRouter(t *testing.T, loginDB, childDB *database.DB) http.Handler {
	t.Helper()
	cfg := &config.Config{
		JWTSecret:      strings.Repeat("ab", 32),
		JWTSecretBytes: []byte(strings.Repeat("a", 32)),
		AppURL:         "https://skadia.test",
	}
	st := settings.NewStoreForTest(map[string]string{"app.url": cfg.AppURL})
	limiter := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(loginDB, cfg, st, &auth.Mailer{}, limiter, t.Context())
	// Login writes a refresh token and JWT middleware revalidates the account
	// in users. Keep both on the normal pool; only the child handler starts
	// with readonly privileges in the restricted case.
	return buildRouter(cfg, loginDB, st, limiter, login, &handler.Handler{DB: childDB, Settings: st},
		analyticshandler.NewHandler(loginDB, nil), t.Context())
}

func activityChildrenSignIn(t *testing.T, router http.Handler, email, password string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"email": email, "password": password})
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(payload)).WithContext(t.Context())
	login.Header.Set("Content-Type", "application/json")
	signedIn := httptest.NewRecorder()
	router.ServeHTTP(signedIn, login)
	var session struct {
		Token string `json:"token"`
	}
	if signedIn.Code != http.StatusOK || json.Unmarshal(signedIn.Body.Bytes(), &session) != nil || session.Token == "" {
		t.Fatalf("web login: expected successful session, got HTTP %d", signedIn.Code)
	}
	return session.Token
}

func TestActivityChildrenAfterWebSignIn(t *testing.T) {
	fixture := testdb.Open(t)
	loginDB := &database.DB{Pool: fixture}
	const password = "synthetic activity children integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	a := seedActivityChildrenSignIn(t, fixture, hash, "A", "auto_first")
	b := seedActivityChildrenSignIn(t, fixture, hash, "B", "source_first")
	unknown := uuid.NewString()

	for _, mode := range []string{"bootstrap", "readonly-start"} {
		t.Run(mode, func(t *testing.T) {
			childDB := loginDB
			checkIdleRole := func() {}
			if mode == "readonly-start" {
				var pool *pgxpool.Pool
				pool, checkIdleRole = activityChildrenReadonlyStart(t, fixture)
				childDB = &database.DB{Pool: pool}
			}
			checkIdleRole()
			router := activityChildrenSignInRouter(t, loginDB, childDB)
			tokenA := activityChildrenSignIn(t, router, a.email, password)
			tokenB := activityChildrenSignIn(t, router, b.email, password)
			get := func(token, id string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/children", nil).WithContext(t.Context())
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				checkIdleRole()
				return response
			}
			for _, tc := range []struct {
				token      string
				own, other activityChildrenSignInFixture
			}{{tokenA, a, b}, {tokenB, b, a}} {
				owned := get(tc.token, tc.own.parent)
				var body struct {
					Children []model.Activity `json:"children"`
				}
				if owned.Code != http.StatusOK || json.Unmarshal(owned.Body.Bytes(), &body) != nil || len(body.Children) != 1 {
					t.Fatalf("owned parent: HTTP %d, want one child: %s", owned.Code, owned.Body)
				}
				if c := body.Children[0]; c.ID != tc.own.child || c.UserID != tc.own.account ||
					c.ParentID == nil || *c.ParentID != tc.own.parent ||
					c.Title == nil || *c.Title != tc.own.sourceTitle ||
					c.TitleAuto == nil || *c.TitleAuto != tc.own.automaticTitle ||
					c.DisplayTitle == nil || *c.DisplayTitle != tc.own.displayTitle {
					t.Fatalf("unexpected child identity or title after web sign-in: %s", owned.Body)
				}
				for _, id := range []string{tc.other.parent, unknown} {
					res := get(tc.token, id)
					var problem model.ProblemDetail
					decoder := json.NewDecoder(res.Body)
					decoder.DisallowUnknownFields()
					want := model.ProblemDetail{
						Type: "https://skadia.io/errors/Not-Found", Title: "Not Found",
						Status: http.StatusNotFound, Detail: "activity not found",
						Instance: "/api/v1/activities/" + id + "/children",
					}
					if res.Code != http.StatusNotFound || res.Header().Get("Content-Type") != "application/problem+json" ||
						decoder.Decode(&problem) != nil || problem != want {
						t.Fatalf("foreign or unknown parent did not return the same generic 404: HTTP %d %+v", res.Code, problem)
					}
				}
			}
			for _, id := range []string{a.parent, unknown} {
				res := get("", id)
				if res.Code != http.StatusUnauthorized || res.Header().Get("Content-Type") != "application/json" ||
					strings.TrimSpace(res.Body.String()) != `{"error":"missing or invalid Authorization header"}` {
					t.Fatalf("anonymous request did not return generic 401: HTTP %d %s", res.Code, res.Body)
				}
			}
		})
	}
}
