package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwt"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

const (
	sessionPassword    = "Synthetic-Passw0rd-1234!"
	sessionNewPassword = "Synthetic-Passw0rd-5678!"
)

// sessionServer is one instance of the server. Several of them can use one
// database.
type sessionServer struct {
	db      *database.DB
	fixture *pgxpool.Pool
	router  chi.Router
	secret  []byte
}

func newSessionServer(t *testing.T, fixture *pgxpool.Pool, bound bool) *sessionServer {
	t.Helper()
	db := &database.DB{Pool: fixture}
	if bound {
		db.Pool, db.Accounts = strict.Open(t)
	}
	cfg := &config.Config{JWTSecretBytes: []byte(strings.Repeat("x", 32)), JWTSecret: strings.Repeat("ab", 32)}
	st := settings.NewStoreForTest(map[string]string{"auth.api_keys_enabled": "true", "app.url": "https://example.invalid", "smtp.host": "smtp.invalid", "smtp.from": "test@example.invalid", "smtp.port": "587", "smtp.tls": "starttls"})
	rl := middleware.NewRateLimiter(t.Context())
	a := auth.NewHandler(db, cfg, st, auth.NewMailerWithDB(db, st, secretstoretest.Ring(1)), rl, t.Context())
	h := &handler.Handler{DB: db, Settings: st, Config: &handler.HandlerConfig{StorageBackend: "local"}}
	return &sessionServer{db: db, fixture: fixture, secret: cfg.JWTSecretBytes,
		router: buildRouter(cfg, db, st, rl, a, h, analyticshandler.NewHandler(nil, nil), t.Context())}
}

// sessionRequests gives every request an address of its own, so that no limit
// by address applies.
var sessionRequests atomic.Uint32

func (s *sessionServer) call(t *testing.T, method, path, bearer, body string, cookie *http.Cookie) (int, map[string]any, *http.Cookie) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/"+path, strings.NewReader(body))
	n := sessionRequests.Add(1)
	req.RemoteAddr = fmt.Sprintf("198.18.%d.%d:1234", n>>8&255, n&255)
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	var answer map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.RefreshCookieName {
			return rec.Code, answer, c
		}
	}
	return rec.Code, answer, nil
}

// must is call for a request that has to succeed.
func (s *sessionServer) must(t *testing.T, method, path, bearer, body string) map[string]any {
	t.Helper()
	code, answer, _ := s.call(t, method, path, bearer, body, nil)
	if code < 200 || code > 299 {
		t.Fatalf("%s %s: %d %v", method, path, code, answer)
	}
	return answer
}

// signInSession returns the access token, the cookie of a web session and the
// refresh token of an app session.
func (s *sessionServer) signInSession(t *testing.T, email, password string) (token string, web *http.Cookie, app string) {
	t.Helper()
	body := `{"email":"` + email + `","password":"` + password + `"}`
	code, answer, web := s.call(t, "POST", "auth/login", "", body, nil)
	if code != http.StatusOK || web == nil {
		t.Fatalf("sign in: %d %v", code, answer)
	}
	token = answer["token"].(string)
	return token, web, s.must(t, "POST", "auth/mobile/login", "", body)["refresh_token"].(string)
}

// signToken signs an access token with the given session generation, or
// without one.
func (s *sessionServer) signToken(t *testing.T, id string, generation any) string {
	t.Helper()
	now := time.Now()
	claims := jwt.NewBuilder().Subject(id).Issuer(auth.JWTIssuer).Audience([]string{auth.JWTAudience}).
		IssuedAt(now).NotBefore(now).Expiration(now.Add(time.Minute)).Claim("is_admin", false)
	if generation != nil {
		claims = claims.Claim(middleware.SessionGenerationClaim, generation)
	}
	token, err := claims.Build()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := jwt.Sign(token, jwt.WithKey(jwa.HS256(), s.secret))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

func newSessionAccount(t *testing.T, fixture *pgxpool.Pool, hash string, admin bool) (id, email string) {
	t.Helper()
	id = uuid.NewString()
	email = "session_" + id[:8] + "@example.invalid"
	if _, err := fixture.Exec(t.Context(), `INSERT INTO users (id, username, email, password_hash, registration_source, email_verified, is_active, is_admin)
		VALUES ($1, $2, $3, $4, 'test', true, true, $5)`, id, "session_"+id[:8], email, hash, admin); err != nil {
		t.Fatal(err)
	}
	testdb.CleanupAccountsWithoutStreams(t, fixture, id)
	return id, email
}

func (s *sessionServer) mailToken(t *testing.T, id, kind string) string {
	t.Helper()
	token := uuid.NewString()
	if _, err := s.fixture.Exec(t.Context(), `INSERT INTO email_tokens (user_id, token_hash, type, expires_at)
		VALUES ($1, $2, $3, now() + interval '1 hour')`, id, auth.HashToken(token), kind); err != nil {
		t.Fatal(err)
	}
	return token
}

const sessionKeyBody = `{"name":"synthetic","scopes":["routes:read"]}`

// TestEndedSessions: everything that ends the sessions of an account refuses
// its earlier access tokens from the next request on, in every instance of
// the server. The account can sign in again.
func TestEndedSessions(t *testing.T) {
	transport := http.DefaultTransport
	http.DefaultTransport = passwordCheckTransport{}
	t.Cleanup(func() { http.DefaultTransport = transport })
	hash, err := argon2id.CreateHash(sessionPassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	fixture := testdb.Open(t)
	for _, mode := range []struct {
		name  string
		bound bool
	}{{"off", false}, {"strict", true}} {
		t.Run(mode.name, func(t *testing.T) {
			s, other := newSessionServer(t, fixture, mode.bound), newSessionServer(t, fixture, mode.bound)
			_, adminEmail := newSessionAccount(t, fixture, hash, true)
			admin, _, _ := s.signInSession(t, adminEmail, sessionPassword)
			manage := func(t *testing.T, id, action, body string) {
				t.Helper()
				s.must(t, "POST", "admin/users/"+id+"/"+action, admin, body)
			}
			for _, way := range []struct {
				name string
				end  func(t *testing.T, id, token string)
				// What the account signs in with afterwards, if not unchanged.
				password string
				keyError string
				email    string
			}{
				{name: "new password from an administrator", password: sessionNewPassword, keyError: "password_change_required",
					end: func(t *testing.T, id, _ string) {
						manage(t, id, "reset-password", `{"password":"`+sessionNewPassword+`"}`)
					}},
				{name: "reset by email from an administrator", end: func(t *testing.T, id, _ string) {
					manage(t, id, "reset-password", `{"send_email":true}`)
				}},
				{name: "own reset", password: sessionNewPassword, end: func(t *testing.T, id, _ string) {
					s.must(t, "POST", "auth/reset-password", "", `{"token":"`+s.mailToken(t, id, "reset")+`","new_password":"`+sessionNewPassword+`"}`)
				}},
				{name: "own password change", password: sessionNewPassword, end: func(t *testing.T, _, token string) {
					s.must(t, "POST", "auth/change-password", token, `{"current_password":"`+sessionPassword+`","new_password":"`+sessionNewPassword+`"}`)
				}},
				{name: "own email change", email: "new_", end: func(t *testing.T, id, _ string) {
					if _, err := fixture.Exec(t.Context(), `UPDATE users SET pending_email = 'new_' || email WHERE id = $1`, id); err != nil {
						t.Fatal(err)
					}
					s.must(t, "POST", "auth/confirm-email-change", "", `{"token":"`+s.mailToken(t, id, "email_change")+`"}`)
				}},
				{name: "deactivated and activated again", end: func(t *testing.T, id, _ string) {
					manage(t, id, "deactivate", "")
					manage(t, id, "activate", "")
				}},
				{name: "activated", end: func(t *testing.T, id, _ string) { manage(t, id, "activate", "") }},
				{name: "all sessions ended by an administrator", end: func(t *testing.T, id, _ string) { manage(t, id, "revoke-sessions", "") }},
				{name: "made administrator", end: func(t *testing.T, id, _ string) { manage(t, id, "set-admin", `{"is_admin":true}`) }},
				{name: "administrator rights removed", end: func(t *testing.T, id, _ string) {
					if _, err := fixture.Exec(t.Context(), `UPDATE users SET is_admin = true WHERE id = $1`, id); err != nil {
						t.Fatal(err)
					}
					manage(t, id, "set-admin", `{"is_admin":false}`)
				}},
				{name: "deleted by an administrator and restored", end: func(t *testing.T, id, _ string) {
					s.must(t, "DELETE", "admin/users/"+id, admin, `{"confirm":"session_`+id[:8]+`"}`)
					manage(t, id, "restore", "")
				}},
				{name: "deleted by its owner and restored", end: func(t *testing.T, id, token string) {
					s.must(t, "DELETE", "auth/account", token, `{"password":"`+sessionPassword+`"}`)
					manage(t, id, "restore", "")
				}},
			} {
				t.Run(way.name, func(t *testing.T) {
					id, email := newSessionAccount(t, fixture, hash, false)
					token, web, app := s.signInSession(t, email, sessionPassword)
					s.must(t, "GET", "auth/sessions", token, "")
					s.must(t, "GET", "me", token, "")

					way.end(t, id, token)

					for i, instance := range []*sessionServer{s, other} {
						for _, request := range [][3]string{{"GET", "auth/sessions"}, {"GET", "me"}, {"POST", "auth/api-keys", sessionKeyBody}} {
							if code, _, _ := instance.call(t, request[0], request[1], token, request[2], nil); code != http.StatusUnauthorized {
								t.Errorf("instance %d: %s %s with the earlier token: %d, want 401", i, request[0], request[1], code)
							}
						}
					}
					if code, _, _ := s.call(t, "POST", "auth/refresh", "", "", web); code != http.StatusUnauthorized {
						t.Errorf("refresh of the web session: %d, want 401", code)
					}
					if code, _, _ := s.call(t, "POST", "auth/mobile/refresh", "", `{"refresh_token":"`+app+`"}`, nil); code != http.StatusUnauthorized {
						t.Errorf("refresh of the app session: %d, want 401", code)
					}

					password := sessionPassword
					if way.password != "" {
						password = way.password
					}
					fresh, web, _ := s.signInSession(t, way.email+email, password)
					if way.keyError == "" {
						s.must(t, "GET", "me", fresh, "")
					}
					code, answer, _ := other.call(t, "POST", "auth/api-keys", fresh, sessionKeyBody, nil)
					if way.keyError == "" && code != http.StatusCreated || way.keyError != "" && answer["error"] != way.keyError {
						t.Errorf("API key after the new sign-in: %d %v, want %q", code, answer, way.keyError)
					}
					code, answer, _ = other.call(t, "POST", "auth/refresh", "", "", web)
					if code != http.StatusOK {
						t.Fatalf("refresh after the new sign-in: %d %v", code, answer)
					}
				})
			}
			t.Run("revoked API keys keep the sessions", func(t *testing.T) {
				id, email := newSessionAccount(t, fixture, hash, false)
				token, web, _ := s.signInSession(t, email, sessionPassword)
				key := s.must(t, "POST", "auth/api-keys", token, sessionKeyBody)["key"].(string)
				manage(t, id, "revoke-api-keys", "")
				if code, _, _ := s.call(t, "GET", "routes", key, "", nil); code != http.StatusUnauthorized {
					t.Errorf("revoked key: %d, want 401", code)
				}
				s.must(t, "GET", "auth/sessions", token, "")
				if code, _, _ := s.call(t, "POST", "auth/refresh", "", "", web); code != http.StatusOK {
					t.Errorf("refresh: %d, want 200", code)
				}
			})
			t.Run("a token without a generation belongs to the first one", func(t *testing.T) {
				id, email := newSessionAccount(t, fixture, hash, false)
				token := s.signToken(t, id, nil)
				s.must(t, "GET", "auth/sessions", token, "")
				s.must(t, "POST", "auth/api-keys", token, sessionKeyBody)
				_, _, app := s.signInSession(t, email, sessionPassword)
				// An older instance signs in without a generation.
				manage(t, id, "revoke-sessions", "")
				for _, claim := range []any{nil, 0, 2, -1, "1", true, 1.5} {
					if code, _, _ := s.call(t, "GET", "auth/sessions", s.signToken(t, id, claim), "", nil); code != http.StatusUnauthorized {
						t.Errorf("token with generation %v: %d, want 401", claim, code)
					}
				}
				s.must(t, "GET", "auth/sessions", s.signToken(t, id, 1), "")
				// Its refresh token leads to a current access token.
				if _, err := fixture.Exec(t.Context(), `UPDATE refresh_tokens SET revoked = false WHERE token_hash = $1`, auth.HashToken(app)); err != nil {
					t.Fatal(err)
				}
				renewed := s.must(t, "POST", "auth/mobile/refresh", "", `{"refresh_token":"`+app+`"}`)
				s.must(t, "GET", "auth/sessions", renewed["token"].(string), "")
			})
		})
	}
}
