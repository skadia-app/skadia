package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// adminPurposeRoutes are the admin routes that work under the admin purpose
// instead of the account of the calling administrator, by path below
// /api/v1/admin, each group with its reason. Every other admin route keeps
// the caller's account.
var adminPurposeRoutes = []struct {
	reason string
	routes []string
}{
	{"They manage the accounts, sessions, keys and folders of other users and read the audit log of all of them.", []string{
		"GET /users", "POST /users", "DELETE /users/{id}", "POST /users/{id}/activate", "POST /users/{id}/deactivate",
		"POST /users/{id}/reset-password", "GET /users/{id}/sessions", "POST /users/{id}/revoke-sessions",
		"GET /users/{id}/api-keys", "DELETE /users/{id}/api-keys/{keyId}", "POST /users/{id}/revoke-api-keys",
		"POST /users/{id}/hotfolder", "POST /users/{id}/set-admin", "POST /users/{id}/restore",
		"GET /users/{id}/library-dir", "PUT /users/{id}/library-dir", "GET /audit-log",
	}},
	{"They read and write the settings and the mail templates of the instance, which no account may read itself.", []string{
		"GET /settings", "PUT /settings", "POST /settings/reload", "POST /settings/test-email",
		"GET /email/templates", "GET /email/templates/{key}", "PUT /email/templates/{key}", "DELETE /email/templates/{key}",
		"POST /email/templates/{key}/preview", "POST /email/templates/{key}/test",
		"GET /library-settings", "PUT /library-settings",
	}},
	{"They write the map layers and weather sources of the instance; the list of them is read under the settings purpose.", []string{
		"POST /map-layers", "PATCH /map-layers/{id}", "DELETE /map-layers/{id}", "POST /map-layers/sort", "PATCH /system-layer-visibility/{key}", "PATCH /weather-sources/{key}",
	}},
	{"Background jobs are the work of the instance: the account of an administrator sees none of the system schedules, of the workers or of the runs of other accounts.", []string{
		"GET /tasks", "GET /task-schedules", "POST /task-schedules", "POST /task-schedules/preview", "PATCH /task-schedules/{id}",
		"DELETE /task-schedules/{id}", "POST /task-schedules/{id}/run-now", "GET /task-runs", "POST /task-runs/{id}/cancel",
		"GET /task-db-jobs", "GET /task-workers", "GET /task-settings", "PUT /task-settings",
	}},
	{"The model settings and the trust limit belong to the instance; no account may write them.", []string{
		"GET /llm-config", "PUT /llm-config/{role}", "PATCH /llm-config/{role}/eval-waiver", "POST /llm-config/{role}/eval",
		"DELETE /llm-config/{role}/model-evals", "GET /llm-config/models", "POST /llm-config/models", "POST /llm-config/test",
		"GET /llm-config/max-auto-confirm-level", "PUT /llm-config/max-auto-confirm-level",
	}},
	{"The storage overview counts the files of all accounts.", []string{"GET /storage"}},
	{"The map areas, their files and the area requests of all users belong to the instance; an account reads the areas and its own requests only.", []string{
		"GET /geodata/catalog", "GET /geodata/areas", "POST /geodata/areas", "PATCH /geodata/areas/{id}", "DELETE /geodata/areas/{id}",
		"POST /geodata/areas/{id}/{action}", "POST /geodata/areas/{id}/planned-changes", "DELETE /geodata/planned-changes/{id}",
		"POST /geodata/plan", "GET /geodata/suggestions", "GET /geodata/storage", "GET /geodata/defaults", "PUT /geodata/defaults",
		"POST /geodata/offline/update", "POST /geodata/offline/retry", "POST /geodata/cleanup", "DELETE /geodata/cleanup",
		"POST /geodata/cleanup-intermediate", "DELETE /geodata/cleanup-intermediate",
		"GET /geodata/requests", "POST /geodata/requests/{id}/approve", "POST /geodata/requests/{id}/decline",
	}},
}

type passwordCheckTransport struct{}

func (passwordCheckTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
}

func TestRequestRoutes(t *testing.T) {
	pool, sw := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: sw}
	fixture := testdb.Open(t)
	ctx := t.Context()
	cfg := &config.Config{JWTSecretBytes: []byte(strings.Repeat("x", 32)), JWTSecret: strings.Repeat("ab", 32)}
	st := settings.NewStoreForTest(map[string]string{"auth.api_keys_enabled": "true", "app.url": "https://example.invalid", "smtp.host": "smtp.invalid", "smtp.from": "test@example.invalid", "smtp.port": "587", "smtp.tls": "starttls"})
	rl := middleware.NewRateLimiter(ctx)
	a := auth.NewHandler(db, cfg, st, auth.NewMailerWithDB(db, st, secretstoretest.Ring(1)), rl, ctx)
	r := buildRouter(cfg, db, st, rl, a, &handler.Handler{DB: db, Settings: st, Config: &handler.HandlerConfig{StorageBackend: "local"}}, analyticshandler.NewHandler(nil, nil), ctx)
	id := uuid.NewString()
	token, err := auth.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	key := middleware.APITokenPrefix + token
	if _, err := fixture.Exec(ctx, `INSERT INTO users (id,username,is_admin,email_verified,is_active) VALUES ($1,$2,true,true,true)`, id, "test-"+id); err != nil {
		t.Fatal(err)
	}
	testdb.CleanupAccountsWithoutStreams(t, fixture, id)
	if _, err := fixture.Exec(ctx, `INSERT INTO user_api_keys(user_id,name,key_prefix,key_hash,scopes) VALUES ($1,'route',$2,$3,'{routes:read}')`, id, key[:12], fmt.Sprintf("%x", sha256.Sum256([]byte(key)))); err != nil {
		t.Fatal(err)
	}
	jwt, err := auth.IssueJWT(id, true, true, false, 0, cfg.JWTSecretBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, bearer string
		status       int
	}{
		{"sports/taxonomy", "", 200}, {"target-places?link_token=sample", "", 200}, {"target-places", jwt, 200}, {"target-places", "invalid", 401},
		{"auth/sessions", "", 401}, {"auth/sessions", jwt, 200}, {"admin/users", jwt, 200}, {"target-places", key, 200}, {"admin/users", key, 403},
		// The model settings belong to the instance, also where an account reads them.
		{"admin/llm-config", jwt, 200}, {"user/llm-config/options", jwt, 200},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/"+c.path, nil)
		if c.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+c.bearer)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.path, rec.Code, c.status)
		}
	}
	waitForResult := func(query string, args ...any) { t.Helper(); testdb.WaitForResult(t, ctx, fixture, query, args...) }
	waitForResult("SELECT last_used_at IS NOT NULL FROM user_api_keys WHERE user_id=$1", id)

	// Replay the actual middleware chain of every admin route with a role
	// probe as the endpoint: a route works under the admin purpose exactly
	// when adminPurposeRoutes lists it, and as the calling account otherwise.
	listed := map[string]bool{}
	for _, group := range adminPurposeRoutes {
		if len(strings.Fields(group.reason)) < 4 {
			t.Fatalf("admin purpose without a reason: %v", group.routes)
		}
		for _, route := range group.routes {
			listed[route] = false
		}
	}
	database := pool.Config().ConnConfig.Database
	if err := chi.Walk(r, func(method, path string, _ http.Handler, chain ...func(http.Handler) http.Handler) error {
		route, ok := strings.CutPrefix(path, "/api/v1/admin")
		if !ok {
			return nil
		}
		route = method + " " + route
		want := "skadia_account"
		if _, ok := listed[route]; ok {
			want, listed[route] = "sk_task_admin", true
		}
		var got string
		probe := chi.NewRouter()
		probe.With(chain...).MethodFunc(method, path, func(_ http.ResponseWriter, req *http.Request) {
			if err := pool.QueryRow(req.Context(), "SELECT current_user").Scan(&got); err != nil {
				t.Error(route, err)
			}
		})
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+jwt)
		probe.ServeHTTP(httptest.NewRecorder(), req)
		if got != dbrole.ForDatabase(want, database) {
			t.Errorf("%s works as %q, want %s: list a route of the instance with its reason in adminPurposeRoutes", route, got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for route, found := range listed {
		if !found {
			t.Errorf("%s: listed in adminPurposeRoutes, but no such route", route)
		}
	}
	call := func(method, path, bearer, body string, cookie *http.Cookie, status int) *http.Response {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s: %d, want %d", method, path, rec.Code, status)
		}
		return rec.Result()
	}
	code := uuid.NewString()
	if err := db.CreateAuthCode(dbaccount.As(ctx, id), uuid.MustParse(id), 0, auth.HashToken(code), "", "", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var session *http.Cookie
	for _, step := range []string{"exchange-code", "refresh", "logout"} {
		body := ""
		if step == "exchange-code" {
			body = `{"code":"` + code + `"}`
		}
		res := call("POST", "auth/"+step, "", body, session, 200)
		prior := session
		for _, c := range res.Cookies() {
			if c.Name == auth.RefreshCookieName {
				session = c
			}
		}
		if session == prior || (step == "logout") != (session.MaxAge < 0) {
			t.Fatal("refresh cookie", step)
		}
		if step == "logout" {
			call("POST", "auth/refresh", "", "", prior, 401)
		}
	}
	member := uuid.NewString()
	email := "mail-" + member + "@example.invalid"
	if _, err := fixture.Exec(ctx, `INSERT INTO users (id,username,email,registration_source,email_verified,is_active) VALUES ($1,$2,$3,'email',false,true)`, member, "mail-"+member, email); err != nil {
		t.Fatal(err)
	}
	testdb.CleanupAccountsWithoutStreams(t, fixture, member)
	signed, err := auth.IssueJWT(member, false, false, false, 0, cfg.JWTSecretBytes)
	if err != nil {
		t.Fatal(err)
	}
	// The storage overview is about every account, not only the caller's own.
	if _, err := fixture.Exec(ctx, `INSERT INTO user_files (user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes) VALUES ($1,'media','local',$2,'image/png','synthetic.png',7)`, member, member+"/synthetic.png"); err != nil {
		t.Fatal(err)
	}
	overview := call("GET", "admin/storage", jwt, "", nil, 200)
	var storage struct {
		Users []struct {
			UserID    string `json:"user_id"`
			FileCount int    `json:"file_count"`
		} `json:"users"`
	}
	if err := json.NewDecoder(overview.Body).Decode(&storage); err != nil {
		t.Fatal(err)
	}
	counted := map[string]int{}
	for _, u := range storage.Users {
		counted[u.UserID] = u.FileCount
	}
	if own, ok := counted[id]; !ok || own != 0 || counted[member] != 1 {
		t.Errorf("storage overview: %d files of the caller (listed: %t), %d of another account, want 0 and 1", own, ok, counted[member])
	}
	byEmail := `{"email":"` + email + `"}`
	for i, c := range []struct{ path, bearer, body, kind string }{
		{"resend-verification-email", "", byEmail, "verification"},
		{"resend-verification", signed, "", "verification"},
		{"forgot-password", "", byEmail, "reset"},
		{"change-email", signed, `{"new_email":"next-` + email + `"}`, "email_change"},
	} {
		call("POST", "auth/"+c.path, c.bearer, c.body, nil, 200)
		waitForResult(`SELECT (SELECT count(*) FROM email_outbox WHERE user_id=$1)=$2
            AND EXISTS(SELECT FROM email_tokens WHERE user_id=$1 AND type=$3)`, member, i+1, c.kind)
	}
	waitForResult(`SELECT pending_email=$2 FROM users WHERE id=$1`, member, "next-"+email)
	waitForResult(`SELECT EXISTS(SELECT FROM auth_audit_log WHERE user_id=$1 AND event_type='email_change_requested')`, member)

	// Password checks use an offline response.
	oldTransport := http.DefaultTransport
	http.DefaultTransport = passwordCheckTransport{}
	defer func() { http.DefaultTransport = oldTransport }()
	name := "created_" + uuid.NewString()[:8]
	call("POST", "admin/users", jwt, `{"email":"`+name+`@example.invalid","username":"`+name+`","password":"temporary password"}`, nil, 201)
	var target string
	if err := fixture.QueryRow(ctx, "SELECT id FROM users WHERE username=$1", name).Scan(&target); err != nil {
		t.Fatal(err)
	}
	testdb.CleanupAccountsWithoutStreams(t, fixture, target)
	folder := "admin/users/" + target + "/library-dir"
	clash := call("PUT", folder, jwt, `{"library_dir_name":"`+member+`"}`, nil, 200)
	body, err := io.ReadAll(clash.Body)
	clash.Body.Close()
	if err != nil || strings.TrimSpace(string(body)) != `{"status":"library_dir_name_clashes_with_user_uuid"}` {
		t.Fatal("folder collision", string(body), err)
	}
	call("PUT", folder, jwt, `{"library_dir_name":"`+uuid.NewString()+`"}`, nil, 400)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/reset-password", `{"password":"different temporary password"}`},
		{"PUT", "/library-dir", `{"library_dir_name":"` + name + `"}`},
		{"DELETE", "", `{"confirm":"` + name + `"}`},
	} {
		call(c.method, "admin/users/"+target+c.path, jwt, c.body, nil, 200)
	}
	waitForResult(`SELECT deleted_at IS NOT NULL AND library_dir_name=$2 AND must_change_password FROM users WHERE id=$1`, target, name)
	waitForResult(`SELECT count(DISTINCT event_type)=3 FROM auth_audit_log WHERE user_id=$1 AND event_type IN ('admin_create_user','admin_reset_password','admin_delete_user')`, id)
}
