package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func withAPIKeyCtx(r *http.Request, userIsAdmin bool, scopes []string) *http.Request {
	ctx := context.WithValue(r.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-000000000001")
	ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
	ctx = context.WithValue(ctx, middleware.UserIsAdminKey, userIsAdmin)
	ctx = context.WithValue(ctx, middleware.IsAdminKey, false)
	ctx = context.WithValue(ctx, middleware.APIKeyScopesKey, scopes)
	return r.WithContext(ctx)
}

func TestAPIScopeEnforcer_IsAdminIsolationAndPromotion(t *testing.T) {
	r := chi.NewRouter()
	enforcer := middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy())

	var seenIsAdmin bool
	recordAdmin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenIsAdmin = middleware.GetIsAdmin(r.Context())
		w.WriteHeader(http.StatusOK)
	})

	r.Group(func(r chi.Router) {
		r.Use(enforcer.Middleware)
		r.Get("/metrics", recordAdmin)
		r.Route("/api/v1", func(r chi.Router) {
			r.Get("/segments", recordAdmin)
			r.Get("/target-places", recordAdmin)
			r.Get("/files/{fileID}", recordAdmin)
			r.Post("/activities/upload", recordAdmin)
			r.Get("/activities", recordAdmin)
			r.Route("/routing/profiles", func(r chi.Router) {
				r.Get("/", recordAdmin)
			})
			analyticsSub := chi.NewRouter()
			analyticsSub.Get("/pmc", recordAdmin)
			r.Mount("/analytics", analyticsSub)

			r.Route("/admin", func(r chi.Router) {
				r.Use(middleware.RequireAdmin())
				r.Get("/system-status", recordAdmin)
				r.Get("/users", recordAdmin)
			})
		})
	})
	enforcer.Freeze()

	// 1. Admin user with routes:read key calling /api/v1/segments → 200, IsAdminKey MUST stay false!
	seenIsAdmin = true
	req := withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/segments", nil), true, []string{"routes:read"})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("/segments status=%d, want 200", rr.Code)
	}
	if seenIsAdmin {
		t.Fatal("IsAdminKey leaked as true on non-admin /segments route for admin-owned routes:read key")
	}

	// 2. Admin user with admin:full key calling /api/v1/target-places with routes:read too → IsAdminKey MUST still be false!
	seenIsAdmin = true
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/target-places", nil), true, []string{"routes:read", "admin:full"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("/target-places status=%d, want 200", rr.Code)
	}
	if seenIsAdmin {
		t.Fatal("IsAdminKey leaked as true on non-admin /target-places route")
	}

	// 3. Admin user with admin:ops key calling /api/v1/admin/system-status → 200, IsAdminKey promoted to true.
	seenIsAdmin = false
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/admin/system-status", nil), true, []string{"admin:ops"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("/admin/system-status status=%d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	if !seenIsAdmin {
		t.Fatal("IsAdminKey must be promoted to true on authorized /admin/* route")
	}

	// 4. Admin user with admin:ops key calling /api/v1/admin/users (requires admin:full) → 403 insufficient_scope.
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil), true, []string{"admin:ops"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("/admin/users with admin:ops status=%d, want 403", rr.Code)
	}
	var errBody map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &errBody)
	if errBody["error"] != "insufficient_scope" {
		t.Fatalf("error=%v, want insufficient_scope", errBody["error"])
	}

	// 5. Admin user with admin:full key calling /api/v1/admin/system-status (admin:full implies admin:ops) → 200.
	seenIsAdmin = false
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/admin/system-status", nil), true, []string{"admin:full"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !seenIsAdmin {
		t.Fatalf("admin:full should imply admin:ops: status=%d seenIsAdmin=%v", rr.Code, seenIsAdmin)
	}

	// 6. Demoted non-admin user holding admin:ops key → 403 admin required.
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/admin/system-status", nil), false, []string{"admin:ops"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("demoted admin status=%d, want 403", rr.Code)
	}

	// 7. activities:write implies activities:upload, but NOT activities:read.
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodPost, "/api/v1/activities/upload", nil), false, []string{"activities:write"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("activities:write should imply activities:upload: status=%d", rr.Code)
	}
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil), false, []string{"activities:write"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("activities:write must NOT imply activities:read: status=%d", rr.Code)
	}

	// 8. Default-deny: unlisted routes (/metrics, /api/v1/files/{fileID}) return 403 scope_not_allowed even with admin:full.
	for _, path := range []string{"/metrics", "/api/v1/files/abc"} {
		req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, path, nil), true, []string{"admin:full", "activities:read", "gear:read"})
		rr = httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s status=%d, want 403 scope_not_allowed", path, rr.Code)
		}
		var body map[string]string
		_ = json.Unmarshal(rr.Body.Bytes(), &body)
		if body["error"] != "scope_not_allowed" {
			t.Fatalf("%s error=%q, want scope_not_allowed", path, body["error"])
		}
	}

	// 9. chi v5.5.0 edge cases:
	// 9a. Trailing slash on /api/v1/routing/profiles/
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/routing/profiles/", nil), false, []string{"routes:read"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("trailing slash /routing/profiles/ status=%d, want 200", rr.Code)
	}

	// 9b. Invalid method on mounted sub-router root: DELETE /api/v1/routing/profiles → 405 (NOT 403!)
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodDelete, "/api/v1/routing/profiles", nil), false, []string{"routes:read"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/v1/routing/profiles status=%d, want 405", rr.Code)
	}

	// 9c. Mounted sub-router with no root handler: GET /api/v1/analytics → 404 (NOT 403!)
	req = withAPIKeyCtx(httptest.NewRequest(http.MethodGet, "/api/v1/analytics", nil), false, []string{"activities:read"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/analytics status=%d, want 404", rr.Code)
	}

	// 9d. RawPath percent-encoded slash (%2F) matches identically to chi.routeHTTP.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/files/abc%2Fdef", nil)
	req = withAPIKeyCtx(req, false, []string{"activities:read"})
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("RawPath percent-encoded /files/abc%%2Fdef status=%d, want 403", rr.Code)
	}
}

func TestNormalizeAPIKeyScopes(t *testing.T) {
	got, ok := middleware.NormalizeAPIKeyScopes([]string{"routes:read", "activities:upload", "routes:read"})
	if !ok {
		t.Fatal("expected valid scopes")
	}
	if len(got) != 2 || got[0] != "activities:upload" || got[1] != "routes:read" {
		t.Fatalf("unexpected canonical scopes: %v", got)
	}
	if _, ok := middleware.NormalizeAPIKeyScopes(nil); ok {
		t.Fatal("expected empty scopes rejected")
	}
	if _, ok := middleware.NormalizeAPIKeyScopes([]string{"bogus:scope"}); ok {
		t.Fatal("expected unknown scope rejected")
	}
}
