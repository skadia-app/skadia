package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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

// setAppURLEnv sets APP_URL and FRONTEND_URL ("" reads as not set) and
// empties APP_URL_FILE, so that the environment of the test run cannot leak
// in.
func setAppURLEnv(t *testing.T, appURL, frontendURL string) {
	t.Helper()
	t.Setenv("APP_URL", appURL)
	t.Setenv("APP_URL_FILE", "")
	t.Setenv("FRONTEND_URL", frontendURL)
}

// hstsSent reports whether SecurityHeaders, wired to st as the router wires
// it, sends Strict-Transport-Security.
func hstsSent(st *settings.SettingsStore) bool {
	rec := httptest.NewRecorder()
	SecurityHeaders(st.AppURLIsHTTPS)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec.Header().Get("Strict-Transport-Security") != ""
}

// TestSecurityHeadersHSTSFollowsEffectiveAppURL checks that HSTS is sent
// exactly when the effective app.url setting is HTTPS, whichever source it
// comes from.
func TestSecurityHeadersHSTSFollowsEffectiveAppURL(t *testing.T) {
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
			setAppURLEnv(t, tc.appURL, tc.frontendURL)
			storeAppURLRow(t, pool, tc.stored)
			st := settings.NewSettingsStore(&database.DB{Pool: pool}, nil, "local")
			if got := hstsSent(st); got != tc.want {
				t.Errorf("HSTS sent = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSecurityHeadersHSTSFollowsRuntimeChange checks that an admin change
// of app.url switches HSTS on the next response without a restart.
func TestSecurityHeadersHSTSFollowsRuntimeChange(t *testing.T) {
	pool := testdb.Open(t)
	setAppURLEnv(t, "", "")
	storeAppURLRow(t, pool, "http://app.example.test")
	st := settings.NewSettingsStore(&database.DB{Pool: pool}, nil, "local")

	if hstsSent(st) {
		t.Fatal("HSTS sent for an http app URL")
	}
	httpsURL := "https://app.example.test"
	if _, err := st.Put(context.Background(), map[string]*string{"app.url": &httpsURL}, ""); err != nil {
		t.Fatalf("Put app.url: %v", err)
	}
	if !hstsSent(st) {
		t.Error("HSTS not sent after switching app.url to https")
	}
}
