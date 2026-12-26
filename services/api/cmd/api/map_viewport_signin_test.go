package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestMapViewportLiveSessionAndCacheContract(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	username := "test_view_" + userID[:8]
	email := username + "@example.test"
	const password = "synthetic map viewport session fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users(id,username,email,password_hash,registration_source,email_verified,is_active) VALUES($1,$2,$3,$4,'test',true,true)`, userID, username, email, hash); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Error(err)
		}
	})
	key := "ska_" + strings.Repeat("M", 43)
	sum := sha256.Sum256([]byte(key))
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO user_api_keys(user_id,name,key_prefix,key_hash,scopes,expires_at) VALUES($1,'synthetic profile key',$2,$3,$4,$5)`, userID, key[:12], hex.EncodeToString(sum[:]), []string{middleware.ScopeProfileRead}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	router := buildLiveTestRouter(t, db)
	call := func(method, path, body, credential string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if credential != "" {
			req.Header.Set("Authorization", "Bearer "+credential)
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}
	payload, _ := json.Marshal(map[string]string{"email": email, "password": password})
	login := call(http.MethodPost, "/api/v1/auth/login", string(payload), "")
	if login.Code != http.StatusOK {
		t.Fatalf("login status=%d", login.Code)
	}
	var session struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &session); err != nil || session.Token == "" {
		t.Fatal("login returned no session")
	}
	for _, request := range []struct{ method, path, body, want string }{
		{http.MethodGet, "map-viewport", "", ""},
		{http.MethodPut, "map-viewport", "null", ""},
		{http.MethodGet, "sport-colors", "", "{}"},
		{http.MethodPatch, "sport-colors", `{"colors":{"hiking":"#123456"}}`, `{"hiking":"#123456"}`},
	} {
		for _, tc := range []struct {
			name, credential string
			status           int
		}{{"anonymous", "", 401}, {"profile_key", key, 403}, {"session", session.Token, 200}} {
			t.Run(request.path+"_"+request.method+"_"+tc.name, func(t *testing.T) {
				rr := call(request.method, "/api/v1/settings/"+request.path, request.body, tc.credential)
				if rr.Code != tc.status {
					t.Fatalf("status=%d,want%d", rr.Code, tc.status)
				}
				if request.want != "" && rr.Code == http.StatusOK && strings.TrimSpace(rr.Body.String()) != request.want {
					t.Fatalf("unexpected palette: %s", rr.Body)
				}
				if rr.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("private preference response can be cached")
				}
			})
		}
	}
	// An ordinary profile key remains valid for /me, without exposing session preferences.
	me := call(http.MethodGet, "/api/v1/me", "", key)
	if me.Code != http.StatusOK || strings.Contains(me.Body.String(), "map_viewport") || strings.Contains(me.Body.String(), "sport_colors") {
		t.Fatal("profile key contract changed")
	}
	// The API default also covers authentication failures on other routes.
	other := call(http.MethodGet, "/api/v1/settings/limits", "", "")
	if other.Code != http.StatusUnauthorized || other.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("limits: got %d, Cache-Control %q, want 401, no-store", other.Code, other.Header().Get("Cache-Control"))
	}
}
