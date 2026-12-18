package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// TestRouterHSTSFollowsAppURLSetting checks that the live router sends HSTS
// exactly when the app.url setting is HTTPS. The startup Config holds the
// opposite scheme each time, so only the setting can decide.
func TestRouterHSTSFollowsAppURLSetting(t *testing.T) {
	cases := []struct {
		name       string
		configURL  string
		settingURL string
		want       bool
	}{
		{"https setting, http config", "http://localhost:5173", "https://app.example.test", true},
		{"http setting, https config", "https://app.example.test", "http://app.example.test", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				JWTSecret:      strings.Repeat("ab", 32),
				JWTSecretBytes: []byte(strings.Repeat("a", 32)),
				AppURL:         tc.configURL,
			}
			st := settings.NewStoreForTest(map[string]string{"app.url": tc.settingURL})
			authRL := middleware.NewRateLimiter(context.Background())
			authH := auth.NewHandler(nil, cfg, st, &auth.Mailer{}, authRL, context.Background())
			h := &handler.Handler{Settings: st}
			r := buildRouter(cfg, nil, st, authRL, authH, h, analyticshandler.NewHandler(nil, nil), context.Background())

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/livez", nil))
			got := rec.Header().Get("Strict-Transport-Security")
			if tc.want && got != "max-age=31536000; includeSubDomains" {
				t.Errorf("Strict-Transport-Security = %q, want max-age=31536000; includeSubDomains", got)
			}
			if !tc.want && got != "" {
				t.Errorf("Strict-Transport-Security = %q, want none", got)
			}
		})
	}
}
