package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func buildLiveTestRouter(t *testing.T, db *database.DB) chi.Router {
	t.Helper()
	return buildTestRouterWithKeys(t, db, true)
}

func buildTestRouterWithKeys(t *testing.T, db *database.DB, apiKeysEnabled bool) chi.Router {
	t.Helper()
	return buildTestRouterWith(t, db, apiKeysEnabled, nil)
}

// buildTestRouterWith lets prepare complete the configuration and the handler.
func buildTestRouterWith(t *testing.T, db *database.DB, apiKeysEnabled bool, prepare func(*config.Config, *handler.Handler)) chi.Router {
	t.Helper()
	cfg := &config.Config{
		JWTSecret:      strings.Repeat("ab", 32),
		JWTSecretBytes: []byte(strings.Repeat("a", 32)),
		AppURL:         "https://skadia.test",
		DevAuth:        false,
	}
	st := settings.NewStoreForTest(map[string]string{
		"auth.api_keys_enabled": strconv.FormatBool(apiKeysEnabled),
		"app.url":               cfg.AppURL,
	})
	authRL := middleware.NewRateLimiter(context.Background())
	authH := auth.NewHandler(db, cfg, st, &auth.Mailer{}, authRL, context.Background())
	h := &handler.Handler{
		DB:       db,
		Settings: st,
	}
	if prepare != nil {
		prepare(cfg, h)
	}
	ah := analyticshandler.NewHandler(db, nil)
	return buildRouter(cfg, db, st, authRL, authH, h, ah, context.Background())
}

func TestAPIScopePolicy_ChiWalkParityAndSecurityInvariants(t *testing.T) {
	r := buildLiveTestRouter(t, nil)
	validRoutes := middleware.CollectValidChiRoutes(r)
	policy := middleware.DefaultAPIScopePolicy()

	// 1. 100% of allowlist entries MUST match a real registered route in the live router.
	for rk := range policy {
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("policy entry %s %s does not exist in live router (drift/typo)", rk.Method, rk.Pattern)
		}
	}

	// 2. Zero /api/v1/auth/* routes and zero /metrics routes in policy.
	for rk := range policy {
		if strings.HasPrefix(rk.Pattern, "/api/v1/auth") {
			t.Errorf("forbidden auth route found in API-key policy: %s %s", rk.Method, rk.Pattern)
		}
		if rk.Pattern == "/metrics" {
			t.Errorf("forbidden /metrics route found in API-key policy: %s %s", rk.Method, rk.Pattern)
		}
		if strings.HasPrefix(rk.Pattern, "/api/v1/downloads/gdpr") {
			t.Errorf("forbidden GDPR download route in API-key policy: %s %s", rk.Method, rk.Pattern)
		}
		if rk.Pattern == "/api/v1/files/{fileID}" {
			t.Errorf("forbidden generic file route in API-key policy: %s %s", rk.Method, rk.Pattern)
		}
		if strings.HasPrefix(rk.Pattern, "/api/v1/chat/") {
			t.Errorf("forbidden chat route (including write-trust settings) in API-key policy: %s %s", rk.Method, rk.Pattern)
		}
		if strings.HasPrefix(rk.Pattern, "/api/v1/agent/") {
			t.Errorf("forbidden route for the rights and changes of agents in API-key policy: %s %s", rk.Method, rk.Pattern)
		}
		if strings.HasPrefix(rk.Pattern, "/api/v1/routes/from-activity") ||
			strings.HasSuffix(rk.Pattern, "/publish-course") ||
			strings.HasSuffix(rk.Pattern, "/publication-privacy-review") ||
			strings.HasPrefix(rk.Pattern, "/api/v1/route-publications/{id}/relationships") {
			t.Errorf("forbidden publication/from-activity route in API-key policy: %s %s", rk.Method, rk.Pattern)
		}
	}

	// 3. Sensitive admin routes MUST NEVER be satisfied by admin:ops or any user scope.
	sensitivePrefixes := []string{
		"/api/v1/admin/users",
		"/api/v1/admin/settings",
		"/api/v1/admin/weather-sources",
		"/api/v1/admin/llm-config",
		"/api/v1/admin/audit-log",
		"/api/v1/admin/streams/dedup/apply",
	}
	for rk, rule := range policy {
		for _, pref := range sensitivePrefixes {
			if strings.HasPrefix(rk.Pattern, pref) {
				if !rule.IsAdminRoute {
					t.Errorf("sensitive admin route %s %s missing IsAdminRoute=true", rk.Method, rk.Pattern)
				}
				if middleware.ScopesSatisfy([]string{middleware.ScopeAdminOps}, rule.AnyOf) {
					t.Errorf("sensitive admin route %s %s MUST NOT be satisfied by admin:ops", rk.Method, rk.Pattern)
				}
				for _, userScope := range middleware.AllUserScopes {
					if middleware.ScopesSatisfy([]string{userScope}, rule.AnyOf) {
						t.Errorf("sensitive admin route %s %s MUST NOT be satisfied by user scope %s", rk.Method, rk.Pattern, userScope)
					}
				}
			}
		}
	}

	// 3b. Value decisions are activity data: writing a device value rule
	// needs activities:write next to gear:write, and the per-activity value
	// routes need activities:write.
	for _, rk := range []middleware.RouteKey{
		{Method: http.MethodPut, Pattern: "/api/v1/hardware/{id}/value-rules/{metric}"},
		{Method: http.MethodDelete, Pattern: "/api/v1/hardware/{id}/value-rules/{metric}"},
		{Method: http.MethodPut, Pattern: "/api/v1/activities/{id}/value-decisions/{metric}"},
		{Method: http.MethodDelete, Pattern: "/api/v1/activities/{id}/value-decisions/{metric}"},
		{Method: http.MethodPost, Pattern: "/api/v1/activities/{id}/value-decisions/{metric}/acknowledge"},
		{Method: http.MethodPost, Pattern: "/api/v1/activities/{id}/value-decisions/{metric}/revert"},
		{Method: http.MethodDelete, Pattern: "/api/v1/activities/{id}/value-decisions/{metric}/transition"},
	} {
		rule, ok := policy[rk]
		if !ok {
			t.Errorf("value route %s %s missing from the policy", rk.Method, rk.Pattern)
			continue
		}
		if rule.SatisfiedBy([]string{middleware.ScopeGearWrite}) {
			t.Errorf("value route %s %s satisfied by gear:write alone", rk.Method, rk.Pattern)
		}
		want := []string{middleware.ScopeActivitiesWrite}
		if strings.HasPrefix(rk.Pattern, "/api/v1/hardware/") {
			want = append(want, middleware.ScopeGearWrite)
		}
		if !rule.SatisfiedBy(want) {
			t.Errorf("value route %s %s not satisfied by %v", rk.Method, rk.Pattern, want)
		}
	}

	// 4. Every registered route under /api/v1/admin/* MUST be explicitly mapped to admin:ops or admin:full.
	for rk := range validRoutes {
		if !strings.HasPrefix(rk.Pattern, "/api/v1/admin") {
			continue
		}
		rule, ok := policy[rk]
		if !ok {
			t.Errorf("registered admin route %s %s is missing from DefaultAPIScopePolicy", rk.Method, rk.Pattern)
			continue
		}
		if !rule.IsAdminRoute {
			t.Errorf("admin route %s %s must have IsAdminRoute=true", rk.Method, rk.Pattern)
		}
		if !middleware.ScopesSatisfy([]string{middleware.ScopeAdminFull}, rule.AnyOf) {
			t.Errorf("admin route %s %s must be satisfiable by admin:full", rk.Method, rk.Pattern)
		}
	}

	// 5. Background jobs: the bulk recompute is a user route next to its
	// admin alias; the user's schedules and runs are registered but stay
	// out of the policy (session only, 403 for API keys).
	route := func(method, pattern string) middleware.RouteKey {
		return middleware.RouteKey{Method: method, Pattern: middleware.NormalizeChiPattern(pattern)}
	}
	for _, rk := range []middleware.RouteKey{
		route(http.MethodPost, "/api/v1/activities/recompute-all"),
		route(http.MethodGet, "/api/v1/activities/recompute-status"),
		route(http.MethodPost, "/api/v1/admin/activities/recompute-all"),
		route(http.MethodGet, "/api/v1/admin/activities/recompute-status"),
		route(http.MethodGet, "/api/v1/admin/task-db-jobs"),
		route(http.MethodGet, "/api/v1/admin/geodata/requests"),
		route(http.MethodPost, "/api/v1/admin/geodata/requests/{id}/approve"),
		route(http.MethodPost, "/api/v1/admin/geodata/requests/{id}/decline"),
	} {
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("route %s %s is not registered", rk.Method, rk.Pattern)
		}
		if _, ok := policy[rk]; !ok {
			t.Errorf("route %s %s is missing from DefaultAPIScopePolicy", rk.Method, rk.Pattern)
		}
	}
	for _, rk := range []middleware.RouteKey{
		route(http.MethodGet, "/api/v1/tasks"),
		route(http.MethodGet, "/api/v1/task-schedules"),
		route(http.MethodPost, "/api/v1/task-schedules"),
		route(http.MethodPost, "/api/v1/task-schedules/preview"),
		route(http.MethodPatch, "/api/v1/task-schedules/{id}"),
		route(http.MethodDelete, "/api/v1/task-schedules/{id}"),
		route(http.MethodPost, "/api/v1/task-schedules/{id}/run-now"),
		route(http.MethodGet, "/api/v1/task-runs"),
		route(http.MethodPost, "/api/v1/task-runs/{id}/cancel"),
	} {
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("user job route %s %s is not registered", rk.Method, rk.Pattern)
		}
		if _, ok := policy[rk]; ok {
			t.Errorf("user job route %s %s must stay session only", rk.Method, rk.Pattern)
		}
	}

	// 6. The offline map admin actions are registered and need admin:ops;
	// no user scope reaches them.
	for _, rk := range []middleware.RouteKey{
		route(http.MethodPost, "/api/v1/admin/geodata/offline/update"),
		route(http.MethodPost, "/api/v1/admin/geodata/offline/retry"),
	} {
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("offline map route %s %s is not registered", rk.Method, rk.Pattern)
		}
		rule, ok := policy[rk]
		if !ok {
			t.Errorf("offline map route %s %s is missing from DefaultAPIScopePolicy", rk.Method, rk.Pattern)
			continue
		}
		if !rule.IsAdminRoute || !middleware.ScopesSatisfy([]string{middleware.ScopeAdminOps}, rule.AnyOf) {
			t.Errorf("offline map route %s %s must be an admin:ops route", rk.Method, rk.Pattern)
		}
		for _, userScope := range middleware.AllUserScopes {
			if middleware.ScopesSatisfy([]string{userScope}, rule.AnyOf) {
				t.Errorf("offline map route %s %s satisfied by user scope %s", rk.Method, rk.Pattern, userScope)
			}
		}
	}

	// 7. Geodata: the areas list, area requests and weather warning reads are
	// session only; a request's rectangle and note never reach an API key.
	for _, rk := range []middleware.RouteKey{
		route(http.MethodGet, "/api/v1/geodata/areas"),
		route(http.MethodGet, "/api/v1/geodata/catalog"),
		route(http.MethodGet, "/api/v1/geodata/requests"),
		route(http.MethodPost, "/api/v1/geodata/requests"),
		route(http.MethodDelete, "/api/v1/geodata/requests/{id}"),
		route(http.MethodGet, "/api/v1/geo-notices/weather/status"),
		route(http.MethodGet, "/api/v1/geo-notices/weather/tiles/{z}/{x}/{y}"),
		route(http.MethodPost, "/api/v1/geo-notices/weather/at"),
	} {
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("user geodata route %s %s is not registered", rk.Method, rk.Pattern)
		}
		if _, ok := policy[rk]; ok {
			t.Errorf("user geodata route %s %s must stay session only", rk.Method, rk.Pattern)
		}
	}

	// 8. Workshop: the combined view, preview and commit expose activity
	// evidence and cost data and stay session only.
	for _, rk := range []middleware.RouteKey{
		route(http.MethodGet, "/api/v1/gear/workshop"),
		route(http.MethodPost, "/api/v1/gear/workshop/preview"),
		route(http.MethodPost, "/api/v1/gear/workshop/commit"),
		route(http.MethodPost, "/api/v1/gear/workshop/restore-notices/{id}/dismiss"),
	} {
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("workshop route %s %s is not registered", rk.Method, rk.Pattern)
		}
		if _, ok := policy[rk]; ok {
			t.Errorf("workshop route %s %s must stay session only", rk.Method, rk.Pattern)
		}
	}
}

func TestAPIScopePolicy_RecordingReads(t *testing.T) {
	policy := middleware.DefaultAPIScopePolicy()
	for _, path := range []string{
		"/api/v1/fusion-queue", "/api/v1/fusion-queue/cases",
		"/api/v1/recording-groups", "/api/v1/recording-groups/overview",
	} {
		rule := policy[middleware.RouteKey{Method: http.MethodGet, Pattern: path}]
		if rule.IsAdminRoute || len(rule.AllOf) != 0 || !slices.Equal(rule.AnyOf, []string{middleware.ScopeActivitiesRead}) {
			t.Errorf("rule of %s = %+v, want exactly activities:read", path, rule)
		}
	}
}

// Answering a fusion candidate changes activity data.
func TestAPIScopePolicy_FusionCandidateAnswers(t *testing.T) {
	policy, validRoutes := middleware.DefaultAPIScopePolicy(), middleware.CollectValidChiRoutes(buildLiveTestRouter(t, nil))
	for _, pattern := range []string{
		"/api/v1/fusion-candidates/dismiss", "/api/v1/fusion-candidates/restore",
		"/api/v1/recording-groups/{id}/members", "/api/v1/recording-groups/{id}/merge",
	} {
		rk := middleware.RouteKey{Method: http.MethodPost, Pattern: middleware.NormalizeChiPattern(pattern)}
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("route %s is not registered", rk.Pattern)
		}
		if rule := policy[rk]; rule.IsAdminRoute || !slices.Equal(rule.AnyOf, []string{middleware.ScopeActivitiesWrite}) {
			t.Errorf("rule of %s = %+v, want exactly activities:write", rk.Pattern, rule)
		}
	}
}

// These tiles are for the maps of the web interface only.
func TestAPIScopePolicy_MapTilesAreSessionOnly(t *testing.T) {
	policy, validRoutes := middleware.DefaultAPIScopePolicy(), middleware.CollectValidChiRoutes(buildLiveTestRouter(t, nil))
	for _, pattern := range []string{
		"/api/v1/map-layers/{id}/tiles/{z}/{x}/{y}",
		"/api/v1/map-layers/user/{id}/tiles/{z}/{x}/{y}",
		"/api/v1/coverage/info",
		"/api/v1/coverage/tiles/*",
	} {
		rk := middleware.RouteKey{Method: http.MethodGet, Pattern: middleware.NormalizeChiPattern(pattern)}
		if _, ok := validRoutes[rk]; !ok {
			t.Errorf("route %s is not registered", rk.Pattern)
		}
		if _, ok := policy[rk]; ok {
			t.Errorf("route %s must stay session only", rk.Pattern)
		}
	}
}

func TestAPIScopePolicy_LiveHTTPAuthMetricsAndOptionalAuth(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	r := buildLiveTestRouter(t, db)

	// Create an admin user and two real API keys: one admin:full, one activities:upload.
	adminID := uuid.NewString()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, is_active)
		VALUES ($1, $2, $3, true, 'test', true, true)`,
		adminID, "router_admin_"+adminID[:8], "router_admin_"+adminID[:8]+"@example.test",
	)
	if err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, adminID)
	})

	createKey := func(name string, scopes []string) string {
		tok, err := auth.GenerateToken()
		if err != nil {
			t.Fatalf("generate token: %v", err)
		}
		full := "ska_" + tok
		sum := sha256.Sum256([]byte(full))
		hash := hex.EncodeToString(sum[:])
		exp := time.Now().UTC().Add(30 * 24 * time.Hour)
		if _, err := db.Pool.Exec(context.Background(), `
			INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			adminID, name, full[:12], hash, scopes, exp,
		); err != nil {
			t.Fatalf("insert key %s: %v", name, err)
		}
		return full
	}

	adminFullKey := createKey("admin-full", []string{middleware.ScopeAdminFull})
	uploadOnlyKey := createKey("upload-only", []string{middleware.ScopeActivitiesUpload})
	routesReadKey := createKey("routes-read", []string{middleware.ScopeRoutesRead})

	// 1. Every authenticated /api/v1/auth/* route, GET /metrics and map tiles MUST reject admin:full API key with 403!
	authenticatedAuthRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/gear/workshop"},
		{http.MethodPost, "/api/v1/gear/workshop/preview"},
		{http.MethodPost, "/api/v1/gear/workshop/commit"},
		{http.MethodPost, "/api/v1/auth/change-password"},
		{http.MethodGet, "/api/v1/auth/sessions"},
		{http.MethodPost, "/api/v1/auth/sessions/00000000-0000-0000-0000-000000000001/revoke"},
		{http.MethodGet, "/api/v1/auth/api-keys"},
		{http.MethodPost, "/api/v1/auth/api-keys"},
		{http.MethodDelete, "/api/v1/auth/api-keys/00000000-0000-0000-0000-000000000001"},
		{http.MethodPost, "/api/v1/auth/link/strava"},
		{http.MethodDelete, "/api/v1/auth/link/strava"},
		{http.MethodPost, "/api/v1/auth/resend-verification"},
		{http.MethodPost, "/api/v1/auth/change-email"},
		{http.MethodDelete, "/api/v1/auth/account"},
		{http.MethodPost, "/api/v1/auth/data-export"},
		{http.MethodGet, "/api/v1/auth/data-export/latest"},
		{http.MethodGet, "/api/v1/auth/data-export/00000000-0000-0000-0000-000000000001"},
		{http.MethodPost, "/api/v1/auth/data-export/00000000-0000-0000-0000-000000000001/download-session"},
		{http.MethodGet, "/api/v1/auth/data-export/00000000-0000-0000-0000-000000000001/download"},
		{http.MethodPost, "/api/v1/auth/data-import"},
		{http.MethodPost, "/api/v1/auth/data-import/multipart"},
		{http.MethodPost, "/api/v1/auth/data-import/00000000-0000-0000-0000-000000000001/parts/part-001"},
		{http.MethodPost, "/api/v1/auth/data-import/00000000-0000-0000-0000-000000000001/start"},
		{http.MethodPost, "/api/v1/auth/data-import/00000000-0000-0000-0000-000000000001/cancel"},
		{http.MethodGet, "/api/v1/auth/data-import/00000000-0000-0000-0000-000000000001"},
		{http.MethodGet, "/metrics"},
		{http.MethodGet, "/api/v1/map-layers/1/tiles/0/0/0"},
	}

	for _, rt := range authenticatedAuthRoutes {
		req := httptest.NewRequest(rt.method, rt.path, nil)
		req.Header.Set("Authorization", "Bearer "+adminFullKey)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Errorf("%s %s with admin:full API key returned %d, want 403; body=%s", rt.method, rt.path, rr.Code, rr.Body.String())
		}
	}

	// 2. optionalJWTAuth tests (including POST /api/v1/segments/export):
	// 2a. Invalid API key returns 401 (never silently downgraded to anonymous).
	reqInv := httptest.NewRequest(http.MethodGet, "/api/v1/segments", nil)
	reqInv.Header.Set("X-API-Key", "ska_"+strings.Repeat("Z", 43))
	rrInv := httptest.NewRecorder()
	r.ServeHTTP(rrInv, reqInv)
	if rrInv.Code != http.StatusUnauthorized {
		t.Fatalf("optionalJWTAuth invalid API key status=%d, want 401", rrInv.Code)
	}

	// 2b. Valid API key WITHOUT routes:read returns 403 on GET /segments and POST /segments/export.
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/segments"},
		{http.MethodPost, "/api/v1/segments/export"},
	} {
		req := httptest.NewRequest(rt.method, rt.path, nil)
		req.Header.Set("Authorization", "Bearer "+uploadOnlyKey)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("optionalJWTAuth %s %s without routes:read status=%d, want 403", rt.method, rt.path, rr.Code)
		}
	}

	// 2c. Valid API key WITH routes:read passes auth + scope check on GET /api/v1/segments (not 401/403).
	reqOk := httptest.NewRequest(http.MethodGet, "/api/v1/segments", nil)
	reqOk.Header.Set("X-API-Key", routesReadKey)
	rrOk := httptest.NewRecorder()
	r.ServeHTTP(rrOk, reqOk)
	if rrOk.Code == http.StatusUnauthorized || rrOk.Code == http.StatusForbidden {
		t.Fatalf("optionalJWTAuth GET /segments with routes:read rejected: status=%d body=%s", rrOk.Code, rrOk.Body.String())
	}

	// 2d. Anonymous request to GET /api/v1/segments still succeeds (not 401/403).
	reqAnon := httptest.NewRequest(http.MethodGet, "/api/v1/segments", nil)
	rrAnon := httptest.NewRecorder()
	r.ServeHTTP(rrAnon, reqAnon)
	if rrAnon.Code == http.StatusUnauthorized || rrAnon.Code == http.StatusForbidden {
		t.Fatalf("optionalJWTAuth anonymous GET /segments rejected: status=%d", rrAnon.Code)
	}

	// 3. Admin stream-dedup scope boundary: admin:ops may call dry-run/latest/{jobID},
	// but MUST be rejected with 403 on destructive POST /apply (requires admin:full).
	adminOpsKey := createKey("admin-ops", []string{middleware.ScopeAdminOps})

	reqApplyOps := httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/apply", strings.NewReader(`{}`))
	reqApplyOps.Header.Set("Authorization", "Bearer "+adminOpsKey)
	rrApplyOps := httptest.NewRecorder()
	r.ServeHTTP(rrApplyOps, reqApplyOps)
	if rrApplyOps.Code != http.StatusForbidden {
		t.Fatalf("POST /admin/streams/dedup/apply with admin:ops key status=%d, want 403; body=%s", rrApplyOps.Code, rrApplyOps.Body.String())
	}

	for _, rt := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/admin/streams/dedup/latest", ""},
		{http.MethodGet, "/api/v1/admin/streams/dedup/00000000-0000-0000-0000-000000000001", ""},
		{http.MethodPost, "/api/v1/admin/streams/dedup/dry-run", `{"conflict_mode":"invalid"}`},
	} {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		req.Header.Set("Authorization", "Bearer "+adminOpsKey)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code == http.StatusUnauthorized || rr.Code == http.StatusForbidden {
			t.Fatalf("%s %s with admin:ops key rejected: status=%d body=%s", rt.method, rt.path, rr.Code, rr.Body.String())
		}
	}

	// 4. Background jobs: an activities:write key starts the bulk recompute
	// (an invalid filter answers 400 behind the scope gate), but the
	// user's schedules and runs need a session.
	activitiesWriteKey := createKey("activities-write", []string{middleware.ScopeActivitiesWrite})
	reqRecompute := httptest.NewRequest(http.MethodPost, "/api/v1/activities/recompute-all", strings.NewReader(`{"unknown":1}`))
	reqRecompute.Header.Set("Authorization", "Bearer "+activitiesWriteKey)
	rrRecompute := httptest.NewRecorder()
	r.ServeHTTP(rrRecompute, reqRecompute)
	if rrRecompute.Code != http.StatusBadRequest {
		t.Fatalf("POST /activities/recompute-all with activities:write key status=%d, want 400 (passed scope gate); body=%s", rrRecompute.Code, rrRecompute.Body.String())
	}
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/tasks"},
		{http.MethodGet, "/api/v1/task-schedules"},
		{http.MethodPost, "/api/v1/task-schedules"},
		{http.MethodGet, "/api/v1/task-runs"},
	} {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+activitiesWriteKey)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Errorf("%s %s with activities:write key status=%d, want 403; body=%s", rt.method, rt.path, rr.Code, rr.Body.String())
		}
	}

	reqApplyFull := httptest.NewRequest(http.MethodPost, "/api/v1/admin/streams/dedup/apply", strings.NewReader(`{"conflict_mode":"invalid"}`))
	reqApplyFull.Header.Set("Authorization", "Bearer "+adminFullKey)
	rrApplyFull := httptest.NewRecorder()
	r.ServeHTTP(rrApplyFull, reqApplyFull)
	if rrApplyFull.Code != http.StatusBadRequest {
		t.Fatalf("POST /admin/streams/dedup/apply with admin:full key status=%d, want 400 (passed scope gate); body=%s", rrApplyFull.Code, rrApplyFull.Body.String())
	}
}

func TestAPIScopePolicy_SegmentCourseFollowsSegmentEdits(t *testing.T) {
	policy := middleware.DefaultAPIScopePolicy()
	for _, suffix := range []string{"", "/course"} {
		key := middleware.RouteKey{Method: http.MethodPut, Pattern: middleware.NormalizeChiPattern("/api/v1/segments/{id}" + suffix)}
		if _, ok := policy[key]; ok {
			t.Errorf("%s must stay session only", key.Pattern)
		}
	}
}
