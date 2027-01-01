package middleware_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func insertTestAPIKey(
	t *testing.T,
	db *database.DB,
	userID string,
	rawKey string,
	scopes []string,
	expiresAt *time.Time,
	revokedAt *time.Time,
) string {
	t.Helper()
	sum := sha256.Sum256([]byte(rawKey))
	hash := hex.EncodeToString(sum[:])
	prefix := rawKey[:12]

	var id string
	err := db.Pool.QueryRow(context.Background(), `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at, revoked_at)
		VALUES ($1, 'Test Key', $2, $3, $4, $5, $6)
		RETURNING id::text`,
		userID, prefix, hash, scopes, expiresAt, revokedAt,
	).Scan(&id)
	if err != nil {
		t.Fatalf("insert user_api_keys: %v", err)
	}
	return id
}

func TestExtractAuthCredential_EdgeCases(t *testing.T) {
	tests := []struct {
		name      string
		headers   http.Header
		wantKind  middleware.AuthCredentialKind
		wantToken string
		wantErr   string
	}{
		{
			name:     "no headers",
			headers:  http.Header{},
			wantKind: middleware.AuthCredentialNone,
		},
		{
			name:      "bearer jwt",
			headers:   http.Header{"Authorization": {"Bearer eyJabc.def.ghi"}},
			wantKind:  middleware.AuthCredentialJWT,
			wantToken: "eyJabc.def.ghi",
		},
		{
			name:      "case insensitive bearer api key",
			headers:   http.Header{"Authorization": {"bEaReR ska_" + strings.Repeat("a", 20)}},
			wantKind:  middleware.AuthCredentialAPIKey,
			wantToken: "ska_" + strings.Repeat("a", 20),
		},
		{
			name:      "x-api-key header",
			headers:   http.Header{"X-Api-Key": {"ska_" + strings.Repeat("a", 20)}},
			wantKind:  middleware.AuthCredentialAPIKey,
			wantToken: "ska_" + strings.Repeat("a", 20),
		},
		{
			name: "matching dual api key",
			headers: http.Header{
				"Authorization": {"Bearer ska_" + strings.Repeat("b", 20)},
				"X-Api-Key":     {"ska_" + strings.Repeat("b", 20)},
			},
			wantKind:  middleware.AuthCredentialAPIKey,
			wantToken: "ska_" + strings.Repeat("b", 20),
		},
		{
			name: "conflicting dual headers",
			headers: http.Header{
				"Authorization": {"Bearer ska_key_a"},
				"X-Api-Key":     {"ska_key_b"},
			},
			wantErr: "conflicting authentication headers",
		},
		{
			name: "conflicting jwt and x-api-key",
			headers: http.Header{
				"Authorization": {"Bearer eyJjwt"},
				"X-Api-Key":     {"ska_key_b"},
			},
			wantErr: "conflicting authentication headers",
		},
		{
			name:    "duplicate authorization headers",
			headers: http.Header{"Authorization": {"Bearer a", "Bearer b"}},
			wantErr: "duplicate authentication headers",
		},
		{
			name:    "duplicate x-api-key headers",
			headers: http.Header{"X-Api-Key": {"ska_a", "ska_b"}},
			wantErr: "duplicate authentication headers",
		},
		{
			name:    "non-ska x-api-key rejected without jwt fallback",
			headers: http.Header{"X-Api-Key": {"eyJnotanapikey"}},
			wantErr: "invalid or expired API key",
		},
		{
			name:    "non-bearer authorization rejected",
			headers: http.Header{"Authorization": {"Basic dXNlcjpwYXNz"}},
			wantErr: "missing or invalid Authorization header",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
			req.Header = tc.headers.Clone()
			cred, err := middleware.ExtractAuthCredential(req)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error %q, got nil", tc.wantErr)
				}
				if err.Error() != tc.wantErr {
					t.Fatalf("error=%q, want %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cred.Kind != tc.wantKind || cred.Token != tc.wantToken {
				t.Fatalf("got (%v, %q), want (%v, %q)", cred.Kind, cred.Token, tc.wantKind, tc.wantToken)
			}
		})
	}
}

func TestJWTOnlyMiddleware_RejectsAPIKeysWith403(t *testing.T) {
	secret := []byte(strings.Repeat("k", 32))
	mw := middleware.NewAuthMiddleware(secret, nil, nil, nil, context.Background())
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := mw.JWTOnlyMiddleware(next)

	for _, tc := range []struct {
		name   string
		header string
		value  string
	}{
		{"bearer ska_", "Authorization", "Bearer ska_" + strings.Repeat("c", 20)},
		{"x-api-key ska_", "X-API-Key", "ska_" + strings.Repeat("c", 20)},
		{"x-api-key arbitrary", "X-API-Key", "not_a_jwt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/sessions", nil)
			req.Header.Set(tc.header, tc.value)
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("status=%d, want 403; body=%s", rr.Code, rr.Body.String())
			}
			var body map[string]string
			_ = json.Unmarshal(rr.Body.Bytes(), &body)
			if body["error"] != "session_auth_required" {
				t.Fatalf("error=%q, want session_auth_required", body["error"])
			}
		})
	}
}

func TestAPIKeyAuth_StatesSettingsRateLimitsAndTouch(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	secret := []byte(strings.Repeat("s", 32))

	userID := uuid.NewString()
	insertMiddlewareAuthUser(t, db, userID, true, true)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	tokA, _ := auth.GenerateToken()
	tokR, _ := auth.GenerateToken()
	tokE, _ := auth.GenerateToken()
	validKey := "ska_" + tokA
	validKeyID := insertTestAPIKey(t, db, userID, validKey, []string{"activities:read"}, nil, nil)

	revokedTime := time.Now().Add(-time.Minute)
	revokedKey := "ska_" + tokR
	insertTestAPIKey(t, db, userID, revokedKey, []string{"activities:read"}, nil, &revokedTime)

	expiredKey := "ska_" + tokE
	// Insert with valid future expires_at first to satisfy CHECK (expires_at > created_at), then backdate created_at + expires_at.
	future := time.Now().Add(time.Hour)
	expiredKeyID := insertTestAPIKey(t, db, userID, expiredKey, []string{"activities:read"}, &future, nil)
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE user_api_keys SET created_at = NOW() - INTERVAL '2 hours', expires_at = NOW() - INTERVAL '1 hour' WHERE id = $1`,
		expiredKeyID); err != nil {
		t.Fatalf("backdate expired key: %v", err)
	}

	rl := &middleware.RateLimiter{}
	authMW := middleware.NewAuthMiddleware(secret, db, nil, rl, context.Background())

	var gotUserID, gotAuthMethod, gotKeyID string
	var gotIsAdmin, gotUserIsAdmin bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUserID = middleware.GetUserID(r.Context())
		gotAuthMethod = middleware.GetAuthMethod(r.Context())
		gotKeyID = middleware.GetAPIKeyID(r.Context())
		gotIsAdmin = middleware.GetIsAdmin(r.Context())
		gotUserIsAdmin = middleware.GetUserIsAdmin(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
	h := authMW.Middleware(next)

	// 1. Valid key succeeds, sets AuthMethod="api_key", UserIsAdmin=true, IsAdmin=false (isolated!).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	req.RemoteAddr = "203.0.113.42:12345"
	req.Header.Set("X-API-Key", validKey)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("valid key status=%d, want 204; body=%s", rr.Code, rr.Body.String())
	}
	if gotUserID != userID || gotAuthMethod != "api_key" || gotKeyID != validKeyID {
		t.Fatalf("unexpected context: user=%q method=%q keyID=%q", gotUserID, gotAuthMethod, gotKeyID)
	}
	if gotIsAdmin {
		t.Fatal("IsAdminKey must be false on API-key auth before admin route promotion")
	}
	if !gotUserIsAdmin {
		t.Fatal("UserIsAdminKey must reflect users.is_admin=true")
	}

	// Wait briefly for async touch and verify last_used_at + host(last_used_ip) without /32.
	var lastUsedAt *time.Time
	var lastUsedIP *string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_ = db.Pool.QueryRow(context.Background(),
			`SELECT last_used_at, host(last_used_ip) FROM user_api_keys WHERE id = $1`, validKeyID).
			Scan(&lastUsedAt, &lastUsedIP)
		if lastUsedAt != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if lastUsedAt == nil {
		t.Fatal("expected last_used_at to be updated asynchronously")
	}
	if lastUsedIP == nil || *lastUsedIP != "203.0.113.42" {
		t.Fatalf("last_used_ip=%v, want 203.0.113.42 (without /32)", lastUsedIP)
	}

	// Verify 5-minute throttle: a second request from a different IP does NOT overwrite within 5m.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	req2.RemoteAddr = "198.51.100.7:9999"
	req2.Header.Set("X-API-Key", validKey)
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusNoContent {
		t.Fatalf("second request status=%d, want 204", rr2.Code)
	}
	time.Sleep(80 * time.Millisecond)
	var afterIP *string
	_ = db.Pool.QueryRow(context.Background(),
		`SELECT host(last_used_ip) FROM user_api_keys WHERE id = $1`, validKeyID).Scan(&afterIP)
	if afterIP == nil || *afterIP != "203.0.113.42" {
		t.Fatalf("expected 5-minute throttle to keep 203.0.113.42, got %v", afterIP)
	}

	// Verify empty/unparseable IP stores NULL when throttle window elapsed.
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE user_api_keys SET last_used_at = NOW() - INTERVAL '10 minutes' WHERE id = $1`, validKeyID); err != nil {
		t.Fatalf("backdate last_used_at: %v", err)
	}
	reqBadIP := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	reqBadIP.RemoteAddr = "unix-socket"
	reqBadIP.Header.Set("X-API-Key", validKey)
	rrBadIP := httptest.NewRecorder()
	h.ServeHTTP(rrBadIP, reqBadIP)
	if rrBadIP.Code != http.StatusNoContent {
		t.Fatalf("bad-ip request status=%d, want 204", rrBadIP.Code)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_ = db.Pool.QueryRow(context.Background(),
			`SELECT host(last_used_ip) FROM user_api_keys WHERE id = $1`, validKeyID).Scan(&afterIP)
		if afterIP == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if afterIP != nil {
		t.Fatalf("expected NULL last_used_ip for unparseable RemoteAddr, got %q", *afterIP)
	}

	// 2. Revoked & expired keys return 401.
	for _, key := range []string{revokedKey, expiredKey, "ska_" + strings.Repeat("Z", 43)} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
		r.RemoteAddr = "192.0.2.50:1111"
		r.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("key %s status=%d, want 401", key[:8], rec.Code)
		}
	}

	// 3. must_change_password blocks ALL API-key requests with 403, even GET /api/v1/me.
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET must_change_password = true WHERE id = $1`, userID); err != nil {
		t.Fatalf("set must_change_password: %v", err)
	}
	reqMe := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	reqMe.Header.Set("X-API-Key", validKey)
	rrMe := httptest.NewRecorder()
	h.ServeHTTP(rrMe, reqMe)
	if rrMe.Code != http.StatusForbidden {
		t.Fatalf("must_change_password status=%d, want 403", rrMe.Code)
	}
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET must_change_password = false WHERE id = $1`, userID); err != nil {
		t.Fatalf("clear must_change_password: %v", err)
	}

	// 4. Settings gate: auth.api_keys_enabled=false returns 403 api_keys_disabled.
	t.Setenv("AUTH_API_KEYS_ENABLED", "false")
	st := settings.NewSettingsStore(db, nil, "local")
	disabledMW := middleware.NewAuthMiddleware(secret, db, st, rl, context.Background())
	reqDis := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	reqDis.Header.Set("X-API-Key", validKey)
	rrDis := httptest.NewRecorder()
	disabledMW.Middleware(next).ServeHTTP(rrDis, reqDis)
	if rrDis.Code != http.StatusForbidden {
		t.Fatalf("disabled status=%d, want 403", rrDis.Code)
	}
	var disBody map[string]string
	_ = json.Unmarshal(rrDis.Body.Bytes(), &disBody)
	if disBody["error"] != "api_keys_disabled" {
		t.Fatalf("error=%q, want api_keys_disabled", disBody["error"])
	}

	// 5. Invalid-key brute-force limiter: IPv6 /64 normalization + non-consuming IsLimited.
	bfRL := middleware.NewStoppedRateLimiter()
	bfMW := middleware.NewAuthMiddleware(secret, db, nil, bfRL, context.Background())
	bfHandler := bfMW.Middleware(next)
	// Burst is 20: 20 bad requests from different hosts in the same /64 exhaust the bucket.
	for i := range 20 {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
		r.RemoteAddr = fmt.Sprintf("[2001:db8:abcd:0001::%x]:4444", i+1)
		r.Header.Set("X-API-Key", "ska_"+strings.Repeat("X", 43))
		rec := httptest.NewRecorder()
		bfHandler.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d, want 401", i+1, rec.Code)
		}
	}
	// 21st request from another host in the same /64 is throttled with 429 BEFORE DB lookup (even with valid key).
	r21 := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	r21.RemoteAddr = "[2001:db8:abcd:0001::ffff]:4444"
	r21.Header.Set("X-API-Key", validKey)
	rec21 := httptest.NewRecorder()
	bfHandler.ServeHTTP(rec21, r21)
	if rec21.Code != http.StatusTooManyRequests {
		t.Fatalf("21st request status=%d, want 429", rec21.Code)
	}

	// 6. Per-API-key rate limit (burst 60): 60 valid requests pass, 61st returns 429.
	keyRL := middleware.NewStoppedRateLimiter()
	keyMW := middleware.NewAuthMiddleware(secret, db, nil, keyRL, context.Background())
	keyHandler := keyMW.Middleware(next)
	for i := range 60 {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
		r.RemoteAddr = "198.51.100.10:1234"
		r.Header.Set("X-API-Key", validKey)
		rec := httptest.NewRecorder()
		keyHandler.ServeHTTP(rec, r)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("per-key call %d status=%d, want 204", i+1, rec.Code)
		}
	}
	r61 := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	r61.RemoteAddr = "198.51.100.10:1234"
	r61.Header.Set("X-API-Key", validKey)
	rec61 := httptest.NewRecorder()
	keyHandler.ServeHTTP(rec61, r61)
	if rec61.Code != http.StatusTooManyRequests {
		t.Fatalf("61st per-key request status=%d, want 429", rec61.Code)
	}

	// 6b. Per-user aggregate API-key rate limit (burst 120 across multiple keys):
	// 3 distinct keys for the same user (each capped at burst 60) share burst 120.
	tokU1, _ := auth.GenerateToken()
	tokU2, _ := auth.GenerateToken()
	tokU3, _ := auth.GenerateToken()
	aggKeys := []string{"ska_" + tokU1, "ska_" + tokU2, "ska_" + tokU3}
	for _, k := range aggKeys {
		insertTestAPIKey(t, db, userID, k, []string{"activities:read"}, nil, nil)
	}
	aggRL := middleware.NewStoppedRateLimiter()
	aggMW := middleware.NewAuthMiddleware(secret, db, nil, aggRL, context.Background())
	aggHandler := aggMW.Middleware(next)
	for i := range 120 {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
		r.RemoteAddr = "198.51.100.11:1234"
		r.Header.Set("X-API-Key", aggKeys[i%3])
		rec := httptest.NewRecorder()
		aggHandler.ServeHTTP(rec, r)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("aggregate call %d status=%d, want 204", i+1, rec.Code)
		}
	}
	rAgg121 := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	rAgg121.RemoteAddr = "198.51.100.11:1234"
	rAgg121.Header.Set("X-API-Key", aggKeys[0])
	recAgg121 := httptest.NewRecorder()
	aggHandler.ServeHTTP(recAgg121, rAgg121)
	if recAgg121.Code != http.StatusTooManyRequests {
		t.Fatalf("121st aggregate user request status=%d, want 429", recAgg121.Code)
	}

	// 6c. Malformed ska_ key length rejected before DB lookup and charges failKey.
	shortRL := middleware.NewStoppedRateLimiter()
	shortMW := middleware.NewAuthMiddleware(secret, db, nil, shortRL, context.Background())
	for range 20 {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
		r.RemoteAddr = "198.51.100.77:1234"
		r.Header.Set("X-API-Key", "ska_short")
		rec := httptest.NewRecorder()
		shortMW.Middleware(next).ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("malformed key status=%d, want 401", rec.Code)
		}
	}
	if !shortRL.IsLimited("apikey-fail:198.51.100.77") {
		t.Fatal("expected malformed ska_ keys to consume invalid-key failure rate limit")
	}

	// 7. Inactive / deleted user returns 401.
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE users SET is_active = false WHERE id = $1`, userID); err != nil {
		t.Fatalf("deactivate user: %v", err)
	}
	reqInact := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	reqInact.RemoteAddr = "198.51.100.99:1234"
	reqInact.Header.Set("X-API-Key", validKey)
	rrInact := httptest.NewRecorder()
	h.ServeHTTP(rrInact, reqInact)
	if rrInact.Code != http.StatusUnauthorized {
		t.Fatalf("inactive user status=%d, want 401", rrInact.Code)
	}

	// 8. Transient DB error returns 503 and does NOT consume fail rate limiter.
	// Use a dedicated pool so the primary pool stays open for t.Cleanup.
	outagePool, err := pgxpool.New(context.Background(), testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("open outage pool: %v", err)
	}
	outageDB := &database.DB{Pool: outagePool}
	outageRL := &middleware.RateLimiter{}
	outageMW := middleware.NewAuthMiddleware(secret, outageDB, nil, outageRL, context.Background())
	outagePool.Close()
	for range 25 {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
		r.RemoteAddr = "198.51.100.200:1234"
		r.Header.Set("X-API-Key", validKey)
		rec := httptest.NewRecorder()
		outageMW.Middleware(next).ServeHTTP(rec, r)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("DB outage status=%d, want 503 (never 429)", rec.Code)
		}
	}
	if outageRL.IsLimited("apikey-fail:198.51.100.200") {
		t.Fatal("transient DB outage must not consume invalid-key failure rate limit")
	}
}

func TestRateLimiter_IsLimited_NonConsuming(t *testing.T) {
	rl := &middleware.RateLimiter{}
	if rl.IsLimited("missing") {
		t.Fatal("expected IsLimited=false for absent key")
	}
	if !rl.Allow("k", 0.001, 2) {
		t.Fatal("1st allow failed")
	}
	// Multiple IsLimited calls must not consume the remaining token.
	for range 10 {
		if rl.IsLimited("k") {
			t.Fatal("expected IsLimited=false while 1 token remains")
		}
	}
	if !rl.Allow("k", 0.001, 2) {
		t.Fatal("2nd allow failed — IsLimited consumed a token!")
	}
	if !rl.IsLimited("k") {
		t.Fatal("expected IsLimited=true after burst exhausted")
	}
}

func TestJWTAuth_SetsAuthMethodJWTAndAdminKeys(t *testing.T) {
	secret := []byte(strings.Repeat("b", 32))
	token, err := auth.IssueJWT(uuid.NewString(), true, true, false, 0, secret)
	if err != nil {
		t.Fatalf("issue jwt: %v", err)
	}
	var gotMethod string
	var gotIsAdmin, gotUserIsAdmin bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = middleware.GetAuthMethod(r.Context())
		gotIsAdmin = middleware.GetIsAdmin(r.Context())
		gotUserIsAdmin = middleware.GetUserIsAdmin(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	middleware.NewJWTAuth(secret).Middleware(next).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rr.Code)
	}
	if gotMethod != "jwt" || !gotIsAdmin || !gotUserIsAdmin {
		t.Fatalf("got method=%q isAdmin=%v userIsAdmin=%v", gotMethod, gotIsAdmin, gotUserIsAdmin)
	}
}
