package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func apiKeyTestHandler(t *testing.T, overrides map[string]string) (*Handler, *database.DB) {
	t.Helper()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	cfg := &config.Config{
		JWTSecret:      strings.Repeat("ab", 32),
		JWTSecretBytes: []byte(strings.Repeat("a", 32)),
		AppURL:         "https://skadia.test",
	}
	st := settings.NewStoreForTest(overrides)
	h := NewHandler(db, cfg, st, &Mailer{}, middleware.NewRateLimiter(context.Background()), context.Background())
	return h, db
}

func insertAPIKeyTestUser(t *testing.T, db *database.DB, isAdmin bool) (string, string) {
	t.Helper()
	id := uuid.NewString()
	username := "apikey_" + id[:8]
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, is_active)
		VALUES ($1, $2, $3, true, 'test', $4, true)`,
		id, username, username+"@example.test", isAdmin,
	)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id, username
}

func withSessionUser(r *http.Request, userID string, isAdmin bool) *http.Request {
	ctx := context.WithValue(r.Context(), middleware.UserIDKey, userID)
	ctx = context.WithValue(ctx, middleware.IsAdminKey, isAdmin)
	ctx = context.WithValue(ctx, middleware.UserIsAdminKey, isAdmin)
	ctx = context.WithValue(ctx, middleware.AuthMethodKey, "jwt")
	return r.WithContext(ctx)
}

func withChiParams(r *http.Request, kv ...string) *http.Request {
	rctx := chi.NewRouteContext()
	for i := 0; i+1 < len(kv); i += 2 {
		rctx.URLParams.Add(kv[i], kv[i+1])
	}
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func TestAPIKeys_SelfServiceCRUDAndValidation(t *testing.T) {
	h, db := apiKeyTestHandler(t, map[string]string{"auth.api_keys_enabled": "true"})
	userID, _ := insertAPIKeyTestUser(t, db, false)
	otherID, _ := insertAPIKeyTestUser(t, db, false)
	adminID, _ := insertAPIKeyTestUser(t, db, true)

	// 1. ListMyAPIKeys for non-admin hides admin scopes.
	req := withSessionUser(httptest.NewRequest(http.MethodGet, "/api/v1/auth/api-keys", nil), userID, false)
	rr := httptest.NewRecorder()
	h.ListMyAPIKeys(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("list status=%d, want 200", rr.Code)
	}
	if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", cc)
	}
	var listResp struct {
		Enabled         bool                   `json:"api_keys_enabled"`
		Keys            []database.APIKeyEntry `json:"api_keys"`
		MaxActive       int                    `json:"max_active_keys"`
		ActiveCount     int                    `json:"active_count"`
		AvailableScopes []string               `json:"available_scopes"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if !listResp.Enabled || listResp.MaxActive != 25 || listResp.ActiveCount != 0 {
		t.Fatalf("unexpected list metadata: %+v", listResp)
	}
	if slices.Contains(listResp.AvailableScopes, "admin:ops") || slices.Contains(listResp.AvailableScopes, "admin:full") {
		t.Fatalf("non-admin should not see admin scopes: %v", listResp.AvailableScopes)
	}

	// Admin sees admin scopes.
	reqAdminList := withSessionUser(httptest.NewRequest(http.MethodGet, "/api/v1/auth/api-keys", nil), adminID, true)
	rrAdminList := httptest.NewRecorder()
	h.ListMyAPIKeys(rrAdminList, reqAdminList)
	var adminListResp struct {
		AvailableScopes []string `json:"available_scopes"`
	}
	_ = json.Unmarshal(rrAdminList.Body.Bytes(), &adminListResp)
	if !slices.Contains(adminListResp.AvailableScopes, "admin:ops") || !slices.Contains(adminListResp.AvailableScopes, "admin:full") {
		t.Fatalf("admin should see admin scopes: %v", adminListResp.AvailableScopes)
	}

	// 2. CreateMyAPIKey validation errors.
	badPayloads := []struct {
		name     string
		actorID  string
		isAdmin  bool
		body     string
		wantCode int
		wantErr  string
	}{
		{"blank name", userID, false, `{"name":"   ","scopes":["activities:upload"]}`, http.StatusBadRequest, "invalid_name"},
		{"name with a zero character", userID, false, `{"name":"a\u0000b","scopes":["activities:upload"]}`, http.StatusBadRequest, "invalid_name"},
		{"empty scopes", userID, false, `{"name":"Key","scopes":[]}`, http.StatusBadRequest, "invalid_scopes"},
		{"unknown scope", userID, false, `{"name":"Key","scopes":["nope:read"]}`, http.StatusBadRequest, "invalid_scopes"},
		{"non-admin admin scope", userID, false, `{"name":"Key","scopes":["admin:ops"]}`, http.StatusForbidden, "admin_scope_forbidden"},
		{"both expiry fields", userID, false, `{"name":"Key","scopes":["activities:upload"],"expires_in_days":30,"expires_at":"2027-01-01T00:00:00Z"}`, http.StatusBadRequest, "invalid_expiry"},
		{"expiry too short", userID, false, fmt.Sprintf(`{"name":"Key","scopes":["activities:upload"],"expires_at":%q}`, time.Now().UTC().Add(10*time.Minute).Format(time.RFC3339)), http.StatusBadRequest, "invalid_expiry"},
		{"admin:full missing expiry", adminID, true, `{"name":"Admin","scopes":["admin:full"]}`, http.StatusBadRequest, "admin_full_requires_expiry"},
		{"admin:full > 90 days", adminID, true, `{"name":"Admin","scopes":["admin:full"],"expires_in_days":91}`, http.StatusBadRequest, "invalid_expiry"},
	}
	for _, tc := range badPayloads {
		t.Run(tc.name, func(t *testing.T) {
			r := withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys", strings.NewReader(tc.body)), tc.actorID, tc.isAdmin)
			rec := httptest.NewRecorder()
			h.CreateMyAPIKey(rec, r)
			if rec.Code != tc.wantCode {
				t.Fatalf("status=%d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body.String())
			}
			var resp map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if resp["error"] != tc.wantErr {
				t.Fatalf("error=%q, want %q", resp["error"], tc.wantErr)
			}
		})
	}

	// 3. Valid creation returns 201 + plaintext ska_ key once.
	createBody := `{"name":"  Mobile Auto-Upload  ","scopes":["routes:read","activities:upload","routes:read"],"expires_in_days":90}`
	reqCreate := withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys", strings.NewReader(createBody)), userID, false)
	rrCreate := httptest.NewRecorder()
	h.CreateMyAPIKey(rrCreate, reqCreate)
	if rrCreate.Code != http.StatusCreated {
		t.Fatalf("create status=%d, want 201; body=%s", rrCreate.Code, rrCreate.Body.String())
	}
	var created struct {
		APIKey database.APIKeyEntry `json:"api_key"`
		Key    string               `json:"key"`
	}
	if err := json.Unmarshal(rrCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal create: %v", err)
	}
	if !strings.HasPrefix(created.Key, "ska_") || len(created.Key) != 47 {
		t.Fatalf("unexpected key format len=%d key=%q", len(created.Key), created.Key)
	}
	if created.APIKey.KeyPrefix != created.Key[:12] || created.APIKey.Name != "Mobile Auto-Upload" {
		t.Fatalf("unexpected metadata: %+v", created.APIKey)
	}
	if !slices.Equal(created.APIKey.Scopes, []string{"activities:upload", "routes:read"}) {
		t.Fatalf("scopes not deduplicated/canonicalized: %v", created.APIKey.Scopes)
	}

	// 4. Revoke validation & foreign ownership protection & idempotency.
	reqBadID := withChiParams(withSessionUser(httptest.NewRequest(http.MethodDelete, "/api/v1/auth/api-keys/not-a-uuid", nil), userID, false), "id", "not-a-uuid")
	rrBadID := httptest.NewRecorder()
	h.RevokeMyAPIKey(rrBadID, reqBadID)
	if rrBadID.Code != http.StatusBadRequest {
		t.Fatalf("bad uuid status=%d, want 400", rrBadID.Code)
	}

	// Foreign user gets 404 and key stays active.
	reqForeign := withChiParams(withSessionUser(httptest.NewRequest(http.MethodDelete, "/api/v1/auth/api-keys/"+created.APIKey.ID, nil), otherID, false), "id", created.APIKey.ID)
	rrForeign := httptest.NewRecorder()
	h.RevokeMyAPIKey(rrForeign, reqForeign)
	if rrForeign.Code != http.StatusNotFound {
		t.Fatalf("foreign revoke status=%d, want 404", rrForeign.Code)
	}

	// Owner revokes -> 200, second revoke -> idempotent 200.
	for range 2 {
		reqRev := withChiParams(withSessionUser(httptest.NewRequest(http.MethodDelete, "/api/v1/auth/api-keys/"+created.APIKey.ID, nil), userID, false), "id", created.APIKey.ID)
		rrRev := httptest.NewRecorder()
		h.RevokeMyAPIKey(rrRev, reqRev)
		if rrRev.Code != http.StatusOK {
			t.Fatalf("revoke status=%d, want 200", rrRev.Code)
		}
	}

	// 5. Disabled setting blocks creation with 403 api_keys_disabled, while list remains 200 with api_keys_enabled=false.
	hDisabled := NewHandler(db, h.Config, settings.NewStoreForTest(map[string]string{"auth.api_keys_enabled": "false"}), &Mailer{}, h.RL, context.Background())
	reqDisCreate := withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys", strings.NewReader(`{"name":"Key","scopes":["activities:upload"]}`)), userID, false)
	rrDisCreate := httptest.NewRecorder()
	hDisabled.CreateMyAPIKey(rrDisCreate, reqDisCreate)
	if rrDisCreate.Code != http.StatusForbidden {
		t.Fatalf("disabled create status=%d, want 403", rrDisCreate.Code)
	}
	reqDisList := withSessionUser(httptest.NewRequest(http.MethodGet, "/api/v1/auth/api-keys", nil), userID, false)
	rrDisList := httptest.NewRecorder()
	hDisabled.ListMyAPIKeys(rrDisList, reqDisList)
	if rrDisList.Code != http.StatusOK {
		t.Fatalf("disabled list status=%d, want 200", rrDisList.Code)
	}
	var disList struct {
		Enabled bool `json:"api_keys_enabled"`
	}
	_ = json.Unmarshal(rrDisList.Body.Bytes(), &disList)
	if disList.Enabled {
		t.Fatal("expected api_keys_enabled=false")
	}

	// AuthConfig reflects api_keys_enabled.
	rrCfg := httptest.NewRecorder()
	hDisabled.AuthConfig(rrCfg, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	var cfgResp map[string]any
	_ = json.Unmarshal(rrCfg.Body.Bytes(), &cfgResp)
	if cfgResp["api_keys_enabled"] != false {
		t.Fatalf("AuthConfig api_keys_enabled=%v, want false", cfgResp["api_keys_enabled"])
	}
}

func TestAPIKeys_MaxActive25ConcurrencyCap(t *testing.T) {
	h, db := apiKeyTestHandler(t, map[string]string{"auth.api_keys_enabled": "true"})
	userID, _ := insertAPIKeyTestUser(t, db, false)

	const totalAttempts = 30
	var createdCount, conflictCount, otherCount atomic.Int32
	var wg sync.WaitGroup
	wg.Add(totalAttempts)
	for i := range totalAttempts {
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"name":"Concurrent Key %d","scopes":["activities:upload"]}`, idx)
			req := withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys", strings.NewReader(body)), userID, false)
			rr := httptest.NewRecorder()
			h.CreateMyAPIKey(rr, req)
			switch rr.Code {
			case http.StatusCreated:
				createdCount.Add(1)
			case http.StatusConflict:
				conflictCount.Add(1)
			default:
				otherCount.Add(1)
			}
		}(i)
	}
	wg.Wait()

	if createdCount.Load() != 25 || conflictCount.Load() != 5 || otherCount.Load() != 0 {
		t.Fatalf("created=%d conflict=%d other=%d, want 25/5/0", createdCount.Load(), conflictCount.Load(), otherCount.Load())
	}
}

func TestAPIKeys_AdminEndpointsAndCrossUserProtection(t *testing.T) {
	h, db := apiKeyTestHandler(t, map[string]string{"auth.api_keys_enabled": "true"})
	adminID, _ := insertAPIKeyTestUser(t, db, true)
	userA, _ := insertAPIKeyTestUser(t, db, false)
	userB, _ := insertAPIKeyTestUser(t, db, false)

	// Create 2 keys for userA and 1 key for userB.
	createFor := func(uid, name string) string {
		tok, _ := GenerateToken()
		full := "ska_" + tok
		e, err := db.CreateAPIKey(context.Background(), database.NewAPIKey{UserID: uid, Name: name, Prefix: full[:12], Hash: HashToken(full), Scopes: []string{"activities:upload"}, MaxActive: 25})
		if err != nil {
			t.Fatalf("create key: %v", err)
		}
		return e.ID
	}
	keyA1 := createFor(userA, "A1")
	_ = createFor(userA, "A2")
	keyB1 := createFor(userB, "B1")

	// Set last_used_ip on keyA1 to verify host() formatting without /32.
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE user_api_keys SET last_used_at = NOW(), last_used_ip = '192.0.2.55'::inet WHERE id = $1`, keyA1); err != nil {
		t.Fatalf("set last_used_ip: %v", err)
	}

	// AdminListUserAPIKeys for userA.
	reqList := withChiParams(withSessionUser(httptest.NewRequest(http.MethodGet, "/api/v1/admin/users/"+userA+"/api-keys?limit=10&offset=0", nil), adminID, true), "id", userA)
	rrList := httptest.NewRecorder()
	h.AdminListUserAPIKeys(rrList, reqList)
	if rrList.Code != http.StatusOK {
		t.Fatalf("admin list status=%d, want 200", rrList.Code)
	}
	var listResp struct {
		Keys  []database.APIKeyEntry `json:"api_keys"`
		Total int                    `json:"total"`
	}
	_ = json.Unmarshal(rrList.Body.Bytes(), &listResp)
	if listResp.Total != 2 || len(listResp.Keys) != 2 {
		t.Fatalf("got total=%d len=%d, want 2/2", listResp.Total, len(listResp.Keys))
	}
	foundIP := false
	for _, k := range listResp.Keys {
		if k.ID == keyA1 && k.LastUsedIP != nil && *k.LastUsedIP == "192.0.2.55" {
			foundIP = true
		}
	}
	if !foundIP {
		t.Fatalf("expected keyA1 last_used_ip=192.0.2.55 (without /32), got %+v", listResp.Keys)
	}

	// Cross-user admin delete: userA + keyB1 MUST return 404 and leave keyB1 active!
	reqCross := withChiParams(withSessionUser(httptest.NewRequest(http.MethodDelete, "/api/v1/admin/users/"+userA+"/api-keys/"+keyB1, nil), adminID, true), "id", userA, "keyId", keyB1)
	rrCross := httptest.NewRecorder()
	h.AdminRevokeUserAPIKey(rrCross, reqCross)
	if rrCross.Code != http.StatusNotFound {
		t.Fatalf("cross-user admin delete status=%d, want 404", rrCross.Code)
	}
	var bRevoked *time.Time
	_ = db.Pool.QueryRow(context.Background(), `SELECT revoked_at FROM user_api_keys WHERE id = $1`, keyB1).Scan(&bRevoked)
	if bRevoked != nil {
		t.Fatal("cross-user admin delete must not revoke foreign user's key")
	}

	// Admin revoke single keyA1 -> 200.
	reqOne := withChiParams(withSessionUser(httptest.NewRequest(http.MethodDelete, "/api/v1/admin/users/"+userA+"/api-keys/"+keyA1, nil), adminID, true), "id", userA, "keyId", keyA1)
	rrOne := httptest.NewRecorder()
	h.AdminRevokeUserAPIKey(rrOne, reqOne)
	if rrOne.Code != http.StatusOK {
		t.Fatalf("admin revoke single status=%d, want 200", rrOne.Code)
	}

	// Admin revoke all remaining keys for userA expects a revoked count of 1.
	reqAll := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+userA+"/revoke-api-keys", nil), adminID, true), "id", userA)
	rrAll := httptest.NewRecorder()
	h.AdminRevokeAllUserAPIKeys(rrAll, reqAll)
	if rrAll.Code != http.StatusOK {
		t.Fatalf("admin revoke all status=%d, want 200", rrAll.Code)
	}
	var allResp struct {
		RevokedCount int64 `json:"revoked_count"`
	}
	_ = json.Unmarshal(rrAll.Body.Bytes(), &allResp)
	if allResp.RevokedCount != 1 {
		t.Fatalf("revoked_count=%d, want 1", allResp.RevokedCount)
	}
}

func TestAPIKeys_LifecycleRevocationsAndIPScrubbing(t *testing.T) {
	h, db := apiKeyTestHandler(t, map[string]string{"auth.api_keys_enabled": "true"})
	adminActorID, _ := insertAPIKeyTestUser(t, db, true)
	targetAdminID, _ := insertAPIKeyTestUser(t, db, true)
	userSelfDelID, _ := insertAPIKeyTestUser(t, db, false)
	userAdminDelID, userAdminDelName := insertAPIKeyTestUser(t, db, false)
	userResetID, _ := insertAPIKeyTestUser(t, db, false)

	insertKey := func(uid, name string, scopes []string, exp *time.Time) string {
		tok, _ := GenerateToken()
		full := "ska_" + tok
		e, err := db.CreateAPIKey(context.Background(), database.NewAPIKey{UserID: uid, Name: name, Prefix: full[:12], Hash: HashToken(full), Scopes: scopes, ExpiresAt: exp, MaxActive: 25})
		if err != nil {
			t.Fatalf("create key: %v", err)
		}
		return e.ID
	}

	isRevoked := func(keyID string) bool {
		var r *time.Time
		if err := db.Pool.QueryRow(context.Background(), `SELECT revoked_at FROM user_api_keys WHERE id = $1`, keyID).Scan(&r); err != nil {
			t.Fatalf("query revoked_at: %v", err)
		}
		return r != nil
	}

	// 1. AdminSetUserAdmin(false) revokes admin:ops & admin:full keys, preserves user-only key.
	exp30 := time.Now().UTC().Add(30 * 24 * time.Hour)
	kOps := insertKey(targetAdminID, "ops", []string{"admin:ops"}, nil)
	kFull := insertKey(targetAdminID, "full", []string{"admin:full"}, &exp30)
	kUpload := insertKey(targetAdminID, "upload", []string{"activities:upload"}, nil)

	reqDemote := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+targetAdminID+"/set-admin", bytes.NewBufferString(`{"is_admin":false}`)), adminActorID, true), "id", targetAdminID)
	rrDemote := httptest.NewRecorder()
	h.AdminSetUserAdmin(rrDemote, reqDemote)
	if rrDemote.Code != http.StatusOK {
		t.Fatalf("demote status=%d, want 200; body=%s", rrDemote.Code, rrDemote.Body.String())
	}
	if !isRevoked(kOps) || !isRevoked(kFull) {
		t.Fatal("expected admin:ops and admin:full keys revoked on demotion")
	}
	if isRevoked(kUpload) {
		t.Fatal("expected non-admin activities:upload key preserved on demotion")
	}

	// 2. DeleteAccount (self soft-delete) revokes all keys.
	kSelf := insertKey(userSelfDelID, "self", []string{"activities:upload"}, nil)
	reqSelfDel := withSessionUser(httptest.NewRequest(http.MethodDelete, "/api/v1/auth/account", bytes.NewBufferString(`{"confirmation":"ACCOUNT LÖSCHEN"}`)), userSelfDelID, false)
	rrSelfDel := httptest.NewRecorder()
	h.DeleteAccount(rrSelfDel, reqSelfDel)
	if rrSelfDel.Code != http.StatusOK {
		t.Fatalf("delete account status=%d, want 200; body=%s", rrSelfDel.Code, rrSelfDel.Body.String())
	}
	if !isRevoked(kSelf) {
		t.Fatal("expected all keys revoked on DeleteAccount")
	}

	// 3. AdminDeleteUser revokes all keys.
	kAdminDel := insertKey(userAdminDelID, "del", []string{"activities:upload"}, nil)
	reqAdminDel := withChiParams(withSessionUser(httptest.NewRequest(http.MethodDelete, "/api/v1/admin/users/"+userAdminDelID, bytes.NewBufferString(fmt.Sprintf(`{"confirm":%q}`, userAdminDelName))), adminActorID, true), "id", userAdminDelID)
	rrAdminDel := httptest.NewRecorder()
	h.AdminDeleteUser(rrAdminDel, reqAdminDel)
	if rrAdminDel.Code != http.StatusOK {
		t.Fatalf("admin delete status=%d, want 200; body=%s", rrAdminDel.Code, rrAdminDel.Body.String())
	}
	if !isRevoked(kAdminDel) {
		t.Fatal("expected all keys revoked on AdminDeleteUser")
	}

	// 4. AdminResetPassword (direct reset) revokes all keys.
	kReset := insertKey(userResetID, "reset", []string{"activities:upload"}, nil)
	reqReset := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+userResetID+"/reset-password", bytes.NewBufferString(`{"password":"A-Very-Strong-Unique-Temp-Password-991!"}`)), adminActorID, true), "id", userResetID)
	rrReset := httptest.NewRecorder()
	h.AdminResetPassword(rrReset, reqReset)
	if rrReset.Code != http.StatusOK {
		t.Fatalf("admin reset-password status=%d, want 200; body=%s", rrReset.Code, rrReset.Body.String())
	}
	if !isRevoked(kReset) {
		t.Fatal("expected all keys revoked on AdminResetPassword (direct)")
	}

	// 4b. AdminResetPassword (send_email: true) also revokes all keys immediately.
	smtpSettings := settings.NewStoreForTest(map[string]string{
		"app.url":   "https://skadia.test",
		"smtp.host": "smtp.example.test",
		"smtp.port": "587",
		"smtp.from": "noreply@example.test",
	})
	hEmail := NewHandler(
		db,
		&config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"},
		smtpSettings,
		&Mailer{
			settings:   smtpSettings,
			templates:  NewEmailTemplateStore(nil),
			deliverRaw: func(to, subject, templateName, htmlBody, textBody string) error { return nil },
		},
		middleware.NewRateLimiter(context.Background()),
		context.Background(),
	)
	kResetEmail := insertKey(userResetID, "reset-email", []string{"activities:upload"}, nil)
	reqResetEmail := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+userResetID+"/reset-password", bytes.NewBufferString(`{"send_email":true}`)), adminActorID, true), "id", userResetID)
	rrResetEmail := httptest.NewRecorder()
	hEmail.AdminResetPassword(rrResetEmail, reqResetEmail)
	if rrResetEmail.Code != http.StatusOK {
		t.Fatalf("admin reset-password (email) status=%d, want 200; body=%s", rrResetEmail.Code, rrResetEmail.Body.String())
	}
	if !isRevoked(kResetEmail) {
		t.Fatal("expected all keys revoked on AdminResetPassword (send_email: true)")
	}

	// 4c. Empty expires_at ("") is rejected with 400 invalid_expiry instead of minting never-expiring key.
	reqEmptyExp := withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys", bytes.NewBufferString(`{"name":"Empty Exp","scopes":["activities:upload"],"expires_at":""}`)), targetAdminID, false)
	rrEmptyExp := httptest.NewRecorder()
	h.CreateMyAPIKey(rrEmptyExp, reqEmptyExp)
	if rrEmptyExp.Code != http.StatusBadRequest {
		t.Fatalf("empty expires_at status=%d, want 400; body=%s", rrEmptyExp.Code, rrEmptyExp.Body.String())
	}

	// 4d. Nonexistent target user returns 404 user_not_found on admin API-key and set-admin endpoints.
	missingID := uuid.NewString()
	for _, tc := range []struct {
		name string
		call func() *httptest.ResponseRecorder
	}{
		{
			name: "AdminListUserAPIKeys",
			call: func() *httptest.ResponseRecorder {
				req := withChiParams(withSessionUser(httptest.NewRequest(http.MethodGet, "/api/v1/admin/users/"+missingID+"/api-keys", nil), adminActorID, true), "id", missingID)
				rr := httptest.NewRecorder()
				h.AdminListUserAPIKeys(rr, req)
				return rr
			},
		},
		{
			name: "AdminRevokeAllUserAPIKeys",
			call: func() *httptest.ResponseRecorder {
				req := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+missingID+"/revoke-api-keys", nil), adminActorID, true), "id", missingID)
				rr := httptest.NewRecorder()
				h.AdminRevokeAllUserAPIKeys(rr, req)
				return rr
			},
		},
		{
			name: "AdminSetUserAdmin",
			call: func() *httptest.ResponseRecorder {
				req := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+missingID+"/set-admin", bytes.NewBufferString(`{"is_admin":true}`)), adminActorID, true), "id", missingID)
				rr := httptest.NewRecorder()
				h.AdminSetUserAdmin(rr, req)
				return rr
			},
		},
	} {
		rr := tc.call()
		if rr.Code != http.StatusNotFound {
			t.Fatalf("%s unknown user status=%d, want 404; body=%s", tc.name, rr.Code, rr.Body.String())
		}
	}

	// 4e. AdminListUserAPIKeys returns active_count across all pages.
	reqListAdmin := withChiParams(withSessionUser(httptest.NewRequest(http.MethodGet, "/api/v1/admin/users/"+targetAdminID+"/api-keys?limit=1&offset=0", nil), adminActorID, true), "id", targetAdminID)
	rrListAdmin := httptest.NewRecorder()
	h.AdminListUserAPIKeys(rrListAdmin, reqListAdmin)
	if rrListAdmin.Code != http.StatusOK {
		t.Fatalf("AdminListUserAPIKeys status=%d, want 200", rrListAdmin.Code)
	}
	var listResp struct {
		Total       int `json:"total"`
		ActiveCount int `json:"active_count"`
	}
	if err := json.Unmarshal(rrListAdmin.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode AdminListUserAPIKeys: %v", err)
	}
	if listResp.Total != 3 || listResp.ActiveCount != 1 {
		t.Fatalf("total=%d active_count=%d, want total=3 active_count=1", listResp.Total, listResp.ActiveCount)
	}

	// 5. CleanupExpiredTokens scrubs last_used_ip older than 90 days and preserves recent IPs.
	kOldIP := insertKey(targetAdminID, "old-ip", []string{"activities:read"}, nil)
	kFreshIP := insertKey(targetAdminID, "fresh-ip", []string{"activities:read"}, nil)
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE user_api_keys SET last_used_at = NOW() - INTERVAL '91 days', last_used_ip = '192.0.2.1'::inet WHERE id = $1`, kOldIP); err != nil {
		t.Fatalf("seed old ip: %v", err)
	}
	if _, err := db.Pool.Exec(context.Background(),
		`UPDATE user_api_keys SET last_used_at = NOW() - INTERVAL '10 days', last_used_ip = '192.0.2.2'::inet WHERE id = $1`, kFreshIP); err != nil {
		t.Fatalf("seed fresh ip: %v", err)
	}
	if err := db.CleanupExpiredTokens(context.Background()); err != nil {
		t.Fatalf("CleanupExpiredTokens: %v", err)
	}
	var oldIP, freshIP *string
	_ = db.Pool.QueryRow(context.Background(), `SELECT host(last_used_ip) FROM user_api_keys WHERE id = $1`, kOldIP).Scan(&oldIP)
	_ = db.Pool.QueryRow(context.Background(), `SELECT host(last_used_ip) FROM user_api_keys WHERE id = $1`, kFreshIP).Scan(&freshIP)
	if oldIP != nil {
		t.Fatalf("expected >90d last_used_ip scrubbed to NULL, got %q", *oldIP)
	}
	if freshIP == nil || *freshIP != "192.0.2.2" {
		t.Fatalf("expected 10d last_used_ip preserved as 192.0.2.2, got %v", freshIP)
	}
}

func TestAdminSetUserAdmin_ConcurrentLastAdminNoDeadlock(t *testing.T) {
	h, db := apiKeyTestHandler(t, nil)

	// Temporarily ensure only our two fresh admins are active admins during this test.
	// Snapshot any pre-existing active admins and restore them on cleanup.
	var prevAdmins []string
	rows, err := db.Pool.Query(context.Background(),
		`SELECT id::text FROM users WHERE is_admin = true AND is_active = true AND deleted_at IS NULL`)
	if err != nil {
		t.Fatalf("snapshot active admins: %v", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan admin id: %v", err)
		}
		prevAdmins = append(prevAdmins, id)
	}
	rows.Close()
	if len(prevAdmins) > 0 {
		if _, err := db.Pool.Exec(context.Background(),
			`UPDATE users SET is_admin = false WHERE id = ANY($1::uuid[])`, prevAdmins); err != nil {
			t.Fatalf("pause existing admins: %v", err)
		}
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(),
				`UPDATE users SET is_admin = true WHERE id = ANY($1::uuid[])`, prevAdmins)
		})
	}

	adminA, _ := insertAPIKeyTestUser(t, db, true)
	adminB, _ := insertAPIKeyTestUser(t, db, true)

	// Run 5 rounds of concurrent mutual demotions (adminA demotes adminB while adminB demotes adminA).
	for round := range 5 {
		if round > 0 {
			if _, err := db.Pool.Exec(context.Background(),
				`UPDATE users SET is_admin = true WHERE id IN ($1, $2)`, adminA, adminB); err != nil {
				t.Fatalf("reset admins round %d: %v", round, err)
			}
		}

		start := make(chan struct{})
		codes := make([]int, 2)
		bodies := make([]string, 2)
		var wg sync.WaitGroup
		wg.Add(2)

		runDemote := func(idx int, actorID, targetID string) {
			defer wg.Done()
			<-start
			req := withChiParams(
				withSessionUser(
					httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+targetID+"/set-admin", bytes.NewBufferString(`{"is_admin":false}`)),
					actorID, true,
				),
				"id", targetID,
			)
			rr := httptest.NewRecorder()
			h.AdminSetUserAdmin(rr, req)
			codes[idx] = rr.Code
			bodies[idx] = rr.Body.String()
		}

		go runDemote(0, adminA, adminB)
		go runDemote(1, adminB, adminA)
		close(start)
		wg.Wait()

		okCount := 0
		lastAdminCount := 0
		for i, code := range codes {
			switch code {
			case http.StatusOK:
				okCount++
			case http.StatusBadRequest:
				if strings.Contains(bodies[i], "last_admin") {
					lastAdminCount++
				}
			default:
				t.Fatalf("round %d: unexpected status %d body=%s (deadlock/500 must not happen)", round, code, bodies[i])
			}
		}
		if okCount != 1 || lastAdminCount != 1 {
			t.Fatalf("round %d: got ok=%d last_admin=%d (codes=%v bodies=%v), want 1 ok and 1 last_admin",
				round, okCount, lastAdminCount, codes, bodies)
		}
	}
}
