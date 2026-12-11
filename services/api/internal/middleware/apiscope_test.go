package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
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

// TestDefaultAPIScopePolicy_GeodataAreas checks the policy of the geodata
// area API: every admin route needs admin:ops, the list every user sees is
// reachable with a session only, and the pipeline endpoints the areas
// replace are gone.
func TestDefaultAPIScopePolicy_GeodataAreas(t *testing.T) {
	policy := middleware.DefaultAPIScopePolicy()
	key := func(method, pattern string) middleware.RouteKey {
		return middleware.RouteKey{Method: method, Pattern: middleware.NormalizeChiPattern(pattern)}
	}
	for _, rt := range []struct{ method, pattern string }{
		{http.MethodGet, "/api/v1/admin/geodata/catalog"},
		{http.MethodGet, "/api/v1/admin/geodata/areas"},
		{http.MethodPost, "/api/v1/admin/geodata/plan"},
		{http.MethodPost, "/api/v1/admin/geodata/areas"},
		{http.MethodPatch, "/api/v1/admin/geodata/areas/{id}"},
		{http.MethodDelete, "/api/v1/admin/geodata/areas/{id}"},
		{http.MethodPost, "/api/v1/admin/geodata/areas/{id}/{action}"},
		{http.MethodPost, "/api/v1/admin/geodata/areas/{id}/planned-changes"},
		{http.MethodDelete, "/api/v1/admin/geodata/planned-changes/{id}"},
		{http.MethodGet, "/api/v1/admin/geodata/suggestions"},
		{http.MethodGet, "/api/v1/admin/geodata/storage"},
		{http.MethodPost, "/api/v1/admin/geodata/offline/update"},
		{http.MethodPost, "/api/v1/admin/geodata/offline/retry"},
		{http.MethodPost, "/api/v1/admin/geodata/cleanup"},
		{http.MethodDelete, "/api/v1/admin/geodata/cleanup"},
		{http.MethodPost, "/api/v1/admin/geodata/cleanup-intermediate"},
		{http.MethodDelete, "/api/v1/admin/geodata/cleanup-intermediate"},
		{http.MethodGet, "/api/v1/admin/geodata/defaults"},
		{http.MethodPut, "/api/v1/admin/geodata/defaults"},
		{http.MethodGet, "/api/v1/admin/geodata/requests"},
		{http.MethodPost, "/api/v1/admin/geodata/requests/{id}/approve"},
		{http.MethodPost, "/api/v1/admin/geodata/requests/{id}/decline"},
	} {
		rule, ok := policy[key(rt.method, rt.pattern)]
		if !ok {
			t.Errorf("%s %s missing from the policy", rt.method, rt.pattern)
			continue
		}
		if !rule.IsAdminRoute || !middleware.ScopesSatisfy([]string{middleware.ScopeAdminOps}, rule.AnyOf) {
			t.Errorf("%s %s: admin route %v, admin:ops satisfies %v", rt.method, rt.pattern, rule.IsAdminRoute,
				middleware.ScopesSatisfy([]string{middleware.ScopeAdminOps}, rule.AnyOf))
		}
		for _, s := range middleware.AllUserScopes {
			if middleware.ScopesSatisfy([]string{s}, rule.AnyOf) {
				t.Errorf("%s %s satisfied by user scope %s", rt.method, rt.pattern, s)
			}
		}
	}
	for _, rt := range []struct{ method, pattern string }{
		{http.MethodGet, "/api/v1/geodata/areas"},
		{http.MethodGet, "/api/v1/geodata/requests"},
		{http.MethodPost, "/api/v1/geodata/requests"},
		{http.MethodDelete, "/api/v1/geodata/requests/{id}"},
	} {
		if _, ok := policy[key(rt.method, rt.pattern)]; ok {
			t.Errorf("%s %s must not be reachable with an API key", rt.method, rt.pattern)
		}
	}
	for _, rt := range []struct{ method, pattern string }{
		{http.MethodPost, "/api/v1/admin/osm-import/start"},
		{http.MethodPost, "/api/v1/admin/osm-import/cancel/{jobID}"},
		{http.MethodGet, "/api/v1/admin/osm-schedule"},
		{http.MethodPost, "/api/v1/admin/osm-schedule"},
		{http.MethodPost, "/api/v1/admin/osm-regions/update-all"},
		{http.MethodPost, "/api/v1/admin/osm-regions/{regionID}/update"},
		{http.MethodDelete, "/api/v1/admin/osm-regions/{regionID}"},
		{http.MethodGet, "/api/v1/admin/osm-regions"},
		{http.MethodPost, "/api/v1/admin/dem/download"},
		{http.MethodPost, "/api/v1/admin/routing/download-brouter-segments"},
		{http.MethodPost, "/api/v1/admin/build-coverage"},
		{http.MethodPost, "/api/v1/admin/routing/rebuild-tiles"},
		{http.MethodPost, "/api/v1/admin/routing/rebuild-landmarks"},
		{http.MethodPost, "/api/v1/admin/routing/build-brouter-segments"},
	} {
		if _, ok := policy[key(rt.method, rt.pattern)]; ok {
			t.Errorf("removed endpoint %s %s is still in the policy", rt.method, rt.pattern)
		}
	}
	// The expert actions and read-only status endpoints stay.
	for _, rt := range []struct{ method, pattern string }{
		{http.MethodPost, "/api/v1/admin/osm-import/retry-enrichment"},
		{http.MethodPost, "/api/v1/admin/dem/import"},
		{http.MethodGet, "/api/v1/admin/osm-regions/status"},
		{http.MethodGet, "/api/v1/admin/osm-disk-usage"},
	} {
		if _, ok := policy[key(rt.method, rt.pattern)]; !ok {
			t.Errorf("kept endpoint %s %s is missing from the policy", rt.method, rt.pattern)
		}
	}
}

// TestDefaultAPIScopePolicy_BackgroundJobs checks the policy of the
// background job routes: the bulk recompute of the caller's activities is
// open to activities keys, the database job list needs admin:ops, and the
// user's own schedules and runs stay reachable with a session only.
func TestDefaultAPIScopePolicy_BackgroundJobs(t *testing.T) {
	policy := middleware.DefaultAPIScopePolicy()
	key := func(method, pattern string) middleware.RouteKey {
		return middleware.RouteKey{Method: method, Pattern: middleware.NormalizeChiPattern(pattern)}
	}
	for _, rt := range []struct {
		method, pattern string
		scope           string
		admin           bool
	}{
		{http.MethodPost, "/api/v1/activities/recompute-all", middleware.ScopeActivitiesWrite, false},
		{http.MethodGet, "/api/v1/activities/recompute-status", middleware.ScopeActivitiesRead, false},
		{http.MethodPost, "/api/v1/admin/activities/recompute-all", middleware.ScopeAdminOps, true},
		{http.MethodGet, "/api/v1/admin/activities/recompute-status", middleware.ScopeAdminOps, true},
		{http.MethodGet, "/api/v1/admin/task-db-jobs", middleware.ScopeAdminOps, true},
	} {
		rule, ok := policy[key(rt.method, rt.pattern)]
		if !ok {
			t.Errorf("%s %s missing from the policy", rt.method, rt.pattern)
			continue
		}
		if rule.IsAdminRoute != rt.admin || !slices.Equal(rule.AnyOf, []string{rt.scope}) {
			t.Errorf("%s %s = %+v, want %s (admin %v)", rt.method, rt.pattern, rule, rt.scope, rt.admin)
		}
	}
	for _, rt := range []struct{ method, pattern string }{
		{http.MethodGet, "/api/v1/tasks"},
		{http.MethodGet, "/api/v1/task-schedules"},
		{http.MethodPost, "/api/v1/task-schedules"},
		{http.MethodPost, "/api/v1/task-schedules/preview"},
		{http.MethodPatch, "/api/v1/task-schedules/{id}"},
		{http.MethodDelete, "/api/v1/task-schedules/{id}"},
		{http.MethodPost, "/api/v1/task-schedules/{id}/run-now"},
		{http.MethodGet, "/api/v1/task-runs"},
		{http.MethodPost, "/api/v1/task-runs/{id}/cancel"},
	} {
		if _, ok := policy[key(rt.method, rt.pattern)]; ok {
			t.Errorf("%s %s must not be reachable with an API key", rt.method, rt.pattern)
		}
	}
}
