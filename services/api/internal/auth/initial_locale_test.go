package auth

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func registerWithBody(t *testing.T, h *Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(body))
	req.RemoteAddr = net.JoinHostPort("127.0.0.1", "12345")
	rr := httptest.NewRecorder()
	h.Register(rr, req)
	return rr
}

func insertExistingUser(t *testing.T, db *database.DB, suffix string) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(),
		`INSERT INTO users (username, email, email_verified, registration_source)
		 VALUES ($1, $2, true, 'test')`,
		"existing_"+suffix[:8], "existing_"+suffix+"@example.com",
	); err != nil {
		t.Fatalf("insert existing user: %v", err)
	}
}

func TestRegisterStoresRequestedLocale(t *testing.T) {
	stubHIBP(t)
	ctx := context.Background()
	db := &database.DB{Pool: testdb.Open(t)}
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"smtp.host": "smtp.invalid",
		"smtp.from": "noreply@example.com",
	})
	suffix := uuid.NewString()
	insertExistingUser(t, db, suffix)

	email := "locale-" + suffix + "@example.com"
	username := "locale_" + strings.ReplaceAll(suffix[:8], "-", "_")
	rr := registerWithBody(t, h, `{"email":"`+email+`","username":"`+username+`","password":"correct horse battery staple","locale":"fr"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("Register status = %d, body=%s", rr.Code, rr.Body.String())
	}

	user, err := db.GetUserByEmail(ctx, email)
	if err != nil {
		t.Fatalf("get created user: %v", err)
	}
	if user.Locale != "fr" {
		t.Fatalf("locale = %q, want fr", user.Locale)
	}
}

func TestRegisterWithoutLocaleKeepsColumnDefault(t *testing.T) {
	stubHIBP(t)
	ctx := context.Background()
	db := &database.DB{Pool: testdb.Open(t)}
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"smtp.host": "smtp.invalid",
		"smtp.from": "noreply@example.com",
	})
	suffix := uuid.NewString()
	insertExistingUser(t, db, suffix)

	email := "nolocale-" + suffix + "@example.com"
	username := "nolocale_" + strings.ReplaceAll(suffix[:8], "-", "_")
	rr := registerWithBody(t, h, `{"email":"`+email+`","username":"`+username+`","password":"correct horse battery staple"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("Register status = %d, body=%s", rr.Code, rr.Body.String())
	}

	user, err := db.GetUserByEmail(ctx, email)
	if err != nil {
		t.Fatalf("get created user: %v", err)
	}
	var columnDefault string
	if err := db.Pool.QueryRow(ctx,
		`SELECT replace(split_part(column_default, '::', 1), '''', '')
		   FROM information_schema.columns
		  WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = 'locale'`,
	).Scan(&columnDefault); err != nil {
		t.Fatalf("read locale column default: %v", err)
	}
	if user.Locale != columnDefault {
		t.Fatalf("locale = %q, want column default %q", user.Locale, columnDefault)
	}
}

func TestRegisterRejectsUnsupportedLocale(t *testing.T) {
	stubHIBP(t)
	ctx := context.Background()
	db := &database.DB{Pool: testdb.Open(t)}
	h := newDBBackedAuthHandler(t, db, nil)
	suffix := uuid.NewString()
	insertExistingUser(t, db, suffix)

	email := "badlocale-" + suffix + "@example.com"
	username := "badlocale_" + strings.ReplaceAll(suffix[:8], "-", "_")
	rr := registerWithBody(t, h, `{"email":"`+email+`","username":"`+username+`","password":"correct horse battery staple","locale":"pt"}`)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid_locale") {
		t.Fatalf("Register status = %d, body=%s, want 400 invalid_locale", rr.Code, rr.Body.String())
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email = $1)`, email).Scan(&exists); err != nil {
		t.Fatalf("check user: %v", err)
	}
	if exists {
		t.Fatal("user was created despite unsupported locale")
	}
}

func TestBootstrapAdminStoresRequestedLocale(t *testing.T) {
	db := isolatedBootstrapDB(t)

	user, err := db.CreateBootstrapAdminSeeded(context.Background(),
		"bootstrap-locale@example.com", "bootstrap_locale", "hash", net.ParseIP("127.0.0.1"),
		automation.EnsureSystemArtifactsTx, database.WithInitialLocale("es"))
	if err != nil || user == nil {
		t.Fatalf("create bootstrap admin: user=%v err=%v", user, err)
	}
	if user.Locale != "es" {
		t.Fatalf("returned locale = %q, want es", user.Locale)
	}
	stored, err := db.GetUserByID(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("reload bootstrap admin: %v", err)
	}
	if stored.Locale != "es" {
		t.Fatalf("stored locale = %q, want es", stored.Locale)
	}
}

func TestOAuthUserStoresInitialLocaleOnlyOnCreate(t *testing.T) {
	ctx := context.Background()
	db := &database.DB{Pool: testdb.Open(t)}
	suffix := uuid.NewString()
	create := func(opts ...database.UserCreateOption) string {
		t.Helper()
		user, _, err := db.GetOrCreateUserByOAuthSeeded(ctx,
			"test_provider", "provider-"+suffix, "oauth-"+suffix+"@example.com", true, "oauth_"+suffix[:8],
			true, false, automation.EnsureSystemArtifactsTx, opts...)
		if err != nil {
			t.Fatalf("get or create oauth user: %v", err)
		}
		return user.Locale
	}

	if got := create(database.WithInitialLocale("it")); got != "it" {
		t.Fatalf("new oauth user locale = %q, want it", got)
	}
	// A returning user keeps the stored locale even if the sign-in carried another one.
	if got := create(database.WithInitialLocale("es")); got != "it" {
		t.Fatalf("returning oauth user locale = %q, want it", got)
	}
}

func TestSocialLoginRemembersSupportedLocale(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"social.google_client_id":     "client-id",
		"social.google_client_secret": "client-secret",
	})
	router := chi.NewRouter()
	router.Get("/auth/social/{provider}", h.SocialLogin)

	localeCookie := func(query string) *http.Cookie {
		t.Helper()
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/auth/social/google"+query, nil))
		if rr.Code != http.StatusTemporaryRedirect {
			t.Fatalf("SocialLogin status = %d, body=%s", rr.Code, rr.Body.String())
		}
		for _, c := range rr.Result().Cookies() {
			if c.Name == socialLocaleCookieName {
				return c
			}
		}
		return nil
	}

	if c := localeCookie("?locale=it"); c == nil || c.Value != "it" || !c.HttpOnly {
		t.Fatalf("locale cookie = %+v, want HttpOnly cookie with value it", c)
	}
	// Without a usable locale the response only clears the cookie.
	for _, query := range []string{"?locale=pt", ""} {
		if c := localeCookie(query); c == nil || c.Value != "" || c.MaxAge >= 0 {
			t.Fatalf("query %q: locale cookie = %+v, want a clearing cookie", query, c)
		}
	}
}

func TestSocialLoginClearsStaleLocaleCookie(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"social.google_client_id":     "client-id",
		"social.google_client_secret": "client-secret",
	})
	router := chi.NewRouter()
	router.Get("/auth/social/{provider}", h.SocialLogin)

	for _, query := range []string{"", "?locale=pt"} {
		req := httptest.NewRequest(http.MethodGet, "/auth/social/google"+query, nil)
		req.AddCookie(&http.Cookie{Name: socialLocaleCookieName, Value: "fr"})
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)

		var cleared bool
		for _, c := range rr.Result().Cookies() {
			if c.Name == socialLocaleCookieName && c.MaxAge < 0 {
				cleared = true
			}
		}
		if !cleared {
			t.Fatalf("query %q: stale %s cookie was not cleared", query, socialLocaleCookieName)
		}
	}
}

// socialCallbackResult drives SocialCallback for a new Google user against a
// stubbed provider and returns the stored locale plus the response.
func socialCallbackResult(t *testing.T, localeCookie *http.Cookie) (string, *http.Response) {
	t.Helper()
	ctx := dbaccount.AsGuest(t.Context())
	db := routeDB(t)
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"social.google_client_id":     "client-id",
		"social.google_client_secret": "client-secret",
	})
	suffix := uuid.NewString()
	email := "social-" + suffix + "@example.com"

	provider := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := ""
		switch r.URL.Path {
		case "/token":
			body = `{"access_token":"access","refresh_token":"refresh","token_type":"Bearer","expires_in":3600}`
		case "/oauth2/v2/userinfo":
			body = `{"id":"google-` + suffix + `","email":"` + email + `","verified_email":true,"name":"social_` + suffix[:8] + `"}`
		default:
			t.Fatalf("unexpected provider request %s", r.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
		}, nil
	})}

	router := chi.NewRouter()
	router.Get("/auth/social/{provider}/callback", h.SocialCallback)
	req := httptest.NewRequest(http.MethodGet, "/auth/social/google/callback?state=state-1&code=code-1", nil)
	req = req.WithContext(context.WithValue(ctx, oauth2.HTTPClient, provider))
	req.AddCookie(&http.Cookie{Name: "oauth_state", Value: "state-1"})
	if localeCookie != nil {
		req.AddCookie(localeCookie)
	}
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	res := rr.Result()
	if loc := res.Header.Get("Location"); !strings.Contains(loc, "/callback?code=") {
		t.Fatalf("SocialCallback redirected to %q, want the frontend callback with an auth code", loc)
	}

	user, err := db.GetSignInUserByEmail(ctx, email)
	if err != nil {
		t.Fatalf("get social user: %v", err)
	}
	fixture := testdb.Open(t)
	testdb.CleanupAccountsWithoutStreams(t, fixture, user.ID)
	testdb.WaitForResult(t, ctx, fixture, `SELECT EXISTS(SELECT FROM auth_audit_log WHERE user_id=$1 AND event_type='login_success')`, user.ID)
	ctx = dbaccount.As(ctx, user.ID)
	var providerID string
	if err := db.Pool.QueryRow(ctx, `
		SELECT provider_id FROM oauth_connections
		WHERE user_id = $1 AND provider = 'google'`, user.ID).Scan(&providerID); err != nil {
		t.Fatalf("read oauth connection: %v", err)
	}
	if providerID != "google-"+suffix {
		t.Error("social login linked the wrong provider identity")
	}
	return user.Locale, res
}

func localeCookieCleared(res *http.Response) bool {
	for _, c := range res.Cookies() {
		if c.Name == socialLocaleCookieName && c.MaxAge < 0 {
			return true
		}
	}
	return false
}

func TestSocialCallbackAppliesAndClearsLocaleCookie(t *testing.T) {
	locale, res := socialCallbackResult(t, &http.Cookie{Name: socialLocaleCookieName, Value: "it"})
	if locale != "it" {
		t.Fatalf("locale = %q, want it", locale)
	}
	if !localeCookieCleared(res) {
		t.Fatal("locale cookie was not cleared")
	}
}

func TestSocialCallbackIgnoresInvalidLocaleCookie(t *testing.T) {
	locale, res := socialCallbackResult(t, &http.Cookie{Name: socialLocaleCookieName, Value: "pt"})
	if locale != "en" {
		t.Fatalf("locale = %q, want default en", locale)
	}
	if !localeCookieCleared(res) {
		t.Fatal("invalid locale cookie was not cleared")
	}
}

func TestSocialCallbackWithoutLocaleCookieUsesDefault(t *testing.T) {
	locale, _ := socialCallbackResult(t, nil)
	if locale != "en" {
		t.Fatalf("locale = %q, want default en", locale)
	}
}
