package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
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

// The three push device routes behind the real router and sign-in, served
// from a pool whose idle sessions cannot reach the device table.
func TestPushDevicesAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	restricted, checkIdle := accountProfileReadTestPool(t, db.Pool)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"}
	st := settings.NewStoreForTest(map[string]string{"auth.api_keys_enabled": "true", "app.url": cfg.AppURL})
	rl := middleware.NewRateLimiter(t.Context())
	// Sign-in uses the normal pool; the device routes must work through the
	// restricted handler pool.
	router := buildRouter(cfg, db, st, rl, auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context()),
		&handler.Handler{DB: &database.DB{Pool: restricted}, Settings: st}, analyticshandler.NewHandler(db, nil), t.Context())
	var direct bool
	if err := restricted.QueryRow(t.Context(), `SELECT has_any_column_privilege(current_user,'public.device_tokens','SELECT,INSERT,UPDATE')
		OR has_table_privilege(current_user,'public.device_tokens','DELETE')
		OR has_function_privilege(current_user,'public.skadia_register_push_device(text,text,text)','EXECUTE')`).Scan(&direct); err != nil || direct {
		t.Fatalf("idle restricted pool has direct push device access: %v (%v)", direct, err)
	}
	request := bestEffortsWebRequest(func(t *testing.T, method, path, jwt, key string, payload any, status int) []byte {
		t.Helper()
		var body []byte
		if payload != nil {
			var err error
			if body, err = json.Marshal(payload); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s: got HTTP %d, want %d: %s", method, path, res.Code, status, res.Body)
		}
		checkIdle(t)
		return res.Body.Bytes()
	})
	hash, err := argon2id.CreateHash(bestEffortsFixturePassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	a, tokenA := bestEffortsWebLogin(t, db, request, hash)
	b, tokenB := bestEffortsWebLogin(t, db, request, hash)
	_, tokenEmpty := bestEffortsWebLogin(t, db, request, hash)

	type device struct {
		ID         string     `json:"id"`
		UserID     string     `json:"user_id"`
		Token      string     `json:"token"`
		Platform   string     `json:"platform"`
		DeviceName *string    `json:"device_name"`
		CreatedAt  time.Time  `json:"created_at"`
		LastUsedAt *time.Time `json:"last_used_at"`
	}
	list := func(jwt, account string, want ...string) []device {
		t.Helper()
		body := request(t, http.MethodGet, "/api/v1/devices", jwt, "", nil, http.StatusOK)
		var devices []device
		// A missing registration list is an empty array, as before.
		if err := json.Unmarshal(body, &devices); err != nil || devices == nil || len(devices) != len(want) {
			t.Fatalf("device list, want %d entries: %s (%v)", len(want), body, err)
		}
		for i, d := range devices {
			if d.UserID != account || d.Token != want[i] {
				t.Fatalf("device list entry %d belongs to another account or token: %s", i, body)
			}
		}
		return devices
	}
	register := func(jwt string, payload map[string]any) {
		t.Helper()
		body := request(t, http.MethodPost, "/api/v1/devices/register", jwt, "", payload, http.StatusOK)
		// The answer is the same for every registration.
		if strings.TrimSpace(string(body)) != `{"status":"registered"}` {
			t.Fatalf("registration answer changed: %s", body)
		}
	}
	token, second := "synthetic-"+uuid.NewString(), "synthetic-"+uuid.NewString()

	register(tokenA, map[string]any{"token": token, "platform": "ios", "device_name": "First phone"})
	first := list(tokenA, a, token)[0]
	if first.Platform != "ios" || first.DeviceName == nil || *first.DeviceName != "First phone" ||
		first.ID == "" || first.CreatedAt.IsZero() || first.LastUsedAt == nil {
		t.Fatalf("listed registration: %+v", first)
	}
	// The seven response fields stay as they are.
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(request(t, http.MethodGet, "/api/v1/devices", tokenA, "", nil, http.StatusOK), &raw); err != nil || len(raw) != 1 || len(raw[0]) != 7 {
		t.Fatalf("device list fields changed: %v (%v)", raw, err)
	}
	// The same account again keeps its registration, without a device name too.
	register(tokenA, map[string]any{"token": token, "platform": "android"})
	renewed := list(tokenA, a, token)[0]
	if renewed.ID != first.ID || !renewed.CreatedAt.Equal(first.CreatedAt) || renewed.Platform != "ios" ||
		renewed.DeviceName == nil || *renewed.DeviceName != "" {
		t.Fatalf("renewed registration: %+v", renewed)
	}

	// Another account signs in on the device: the registration belongs to the
	// account that signed in last.
	register(tokenB, map[string]any{"token": token, "platform": "android", "device_name": "Other phone"})
	taken := list(tokenB, b, token)[0]
	if taken.ID == first.ID || taken.Platform != "android" || taken.CreatedAt.Before(first.CreatedAt) ||
		taken.DeviceName == nil || *taken.DeviceName != "Other phone" {
		t.Fatalf("registration of the other account: %+v", taken)
	}
	list(tokenA, a)
	// Removing reaches own registrations only; both unknown IDs answer alike.
	missing := request(t, http.MethodDelete, "/api/v1/devices/"+uuid.NewString(), tokenA, "", nil, http.StatusNotFound)
	for _, id := range []string{first.ID, taken.ID} {
		body := request(t, http.MethodDelete, "/api/v1/devices/"+id, tokenA, "", nil, http.StatusNotFound)
		if !bytes.Equal(normalizeProblemPath(t, body), normalizeProblemPath(t, missing)) {
			t.Fatalf("removing another account's registration answers differently: %s / %s", body, missing)
		}
	}
	list(tokenB, b, token)

	// Account after account on the same connection.
	register(tokenA, map[string]any{"token": second, "platform": "ios", "device_name": "Second phone"})
	for _, tc := range []struct{ jwt, account, token string }{{tokenA, a, second}, {tokenB, b, token}, {tokenA, a, second}} {
		list(tc.jwt, tc.account, tc.token)
	}
	list(tokenEmpty, "")

	// Input checks and their answers are unchanged.
	request(t, http.MethodPost, "/api/v1/devices/register", tokenA, "", map[string]any{"token": "", "platform": "ios"}, http.StatusBadRequest)
	request(t, http.MethodPost, "/api/v1/devices/register", tokenA, "", map[string]any{"token": token, "platform": "desktop"}, http.StatusBadRequest)
	// A malformed ID is answered like an unknown one.
	request(t, http.MethodDelete, "/api/v1/devices/not-an-id", tokenA, "", nil, http.StatusNotFound)
	list(tokenB, b, token)
	for _, path := range []string{"/api/v1/devices", "/api/v1/devices/register"} {
		method := http.MethodGet
		if strings.HasSuffix(path, "register") {
			method = http.MethodPost
		}
		request(t, method, path, "", "", map[string]any{"token": token, "platform": "ios"}, http.StatusUnauthorized)
	}

	request(t, http.MethodDelete, "/api/v1/devices/"+taken.ID, tokenB, "", nil, http.StatusNoContent)
	request(t, http.MethodDelete, "/api/v1/devices/"+taken.ID, tokenB, "", nil, http.StatusNotFound)
	list(tokenB, b)
	list(tokenA, a, second)
}

// normalizeProblemPath removes the request path from a problem response, so
// that answers for different IDs can be compared.
func normalizeProblemPath(t *testing.T, body []byte) []byte {
	t.Helper()
	var problem map[string]any
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("not a problem response: %s", body)
	}
	delete(problem, "instance")
	normalized, err := json.Marshal(problem)
	if err != nil {
		t.Fatal(err)
	}
	return normalized
}
