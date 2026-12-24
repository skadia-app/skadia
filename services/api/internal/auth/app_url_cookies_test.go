package auth

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// storeAppURLRow replaces the stored app.url row ("" = none) and removes it
// again when the test ends.
func storeAppURLRow(t *testing.T, pool *pgxpool.Pool, value string) {
	t.Helper()
	ctx := context.Background()
	del := func() { _, _ = pool.Exec(ctx, `DELETE FROM server_settings WHERE key = 'app.url'`) }
	del()
	t.Cleanup(del)
	if value == "" {
		return
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ('app.url', $1, false, now())`,
		value); err != nil {
		t.Fatalf("store app.url: %v", err)
	}
}

// appURLTestHandler builds a handler on a settings store read from the test
// database, as at startup. The Config carries the default app URL, so only
// the settings store can make the cookies Secure.
func appURLTestHandler(t *testing.T, pool *pgxpool.Pool) (*Handler, *settings.SettingsStore) {
	t.Helper()
	db := &database.DB{Pool: pool}
	st := settings.NewSettingsStore(db, nil, "local")
	cfg := &config.Config{AppURL: "http://localhost:5173"}
	return NewHandler(db, cfg, st, &Mailer{}, middleware.NewRateLimiter(context.Background()), context.Background()), st
}

// appURLCookiesSecure reports the Secure attribute of the refresh and the
// OAuth state cookie as the handler writes them.
func appURLCookiesSecure(t *testing.T, h *Handler) (refresh, oauthState bool) {
	t.Helper()
	refresh = written(t, func(w http.ResponseWriter) { h.setAppURLCookie(w, refreshCookie("tok")) }).Secure
	oauthState = written(t, func(w http.ResponseWriter) { h.setAppURLCookie(w, oauthStateCookie("state")) }).Secure
	return refresh, oauthState
}

// TestAppURLCookiesFollowEffectiveSetting checks that the refresh and OAuth
// cookies are Secure exactly when the effective app.url setting is HTTPS,
// whichever source it comes from.
func TestAppURLCookiesFollowEffectiveSetting(t *testing.T) {
	pool := testdb.Open(t)
	cases := []struct {
		name        string
		appURL      string
		frontendURL string
		stored      string
		want        bool
	}{
		{"APP_URL https", "https://env.example.test", "", "", true},
		{"stored https without env", "", "", "https://stored.example.test", true},
		{"FRONTEND_URL https without APP_URL", "", "https://legacy.example.test", "", true},
		{"APP_URL http over stored https", "http://env.example.test", "", "https://stored.example.test", false},
		{"plain http default", "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_URL", tc.appURL)
			t.Setenv("APP_URL_FILE", "")
			t.Setenv("FRONTEND_URL", tc.frontendURL)
			storeAppURLRow(t, pool, tc.stored)
			h, _ := appURLTestHandler(t, pool)
			refresh, oauthState := appURLCookiesSecure(t, h)
			if refresh != tc.want || oauthState != tc.want {
				t.Errorf("Secure refresh=%v oauth_state=%v, want %v", refresh, oauthState, tc.want)
			}
		})
	}
}

// TestAppURLCookiesFollowRuntimeChange checks that an admin change of
// app.url takes effect on the next cookie without a restart.
func TestAppURLCookiesFollowRuntimeChange(t *testing.T) {
	pool := testdb.Open(t)
	t.Setenv("APP_URL", "")
	t.Setenv("APP_URL_FILE", "")
	t.Setenv("FRONTEND_URL", "")
	storeAppURLRow(t, pool, "http://app.example.test")
	h, st := appURLTestHandler(t, pool)

	if refresh, oauthState := appURLCookiesSecure(t, h); refresh || oauthState {
		t.Fatalf("Secure before the change: refresh=%v oauth_state=%v", refresh, oauthState)
	}
	httpsURL := "https://app.example.test"
	if _, err := st.Put(context.Background(), map[string]*string{"app.url": &httpsURL}, ""); err != nil {
		t.Fatalf("Put app.url: %v", err)
	}
	if refresh, oauthState := appURLCookiesSecure(t, h); !refresh || !oauthState {
		t.Errorf("Secure after switching to https: refresh=%v oauth_state=%v, want true", refresh, oauthState)
	}
	if _, err := st.Put(context.Background(), map[string]*string{"app.url": nil}, ""); err != nil {
		t.Fatalf("Put app.url reset: %v", err)
	}
	if refresh, oauthState := appURLCookiesSecure(t, h); refresh || oauthState {
		t.Errorf("Secure after reset to the http default: refresh=%v oauth_state=%v", refresh, oauthState)
	}
}
