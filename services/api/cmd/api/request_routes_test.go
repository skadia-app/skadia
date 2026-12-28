package main

import (
	"crypto/sha256"
	"fmt"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestRequestRoutes(t *testing.T) {
	pool, sw := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: sw}
	fixture := testdb.Open(t)
	ctx := t.Context()
	cfg := &config.Config{JWTSecretBytes: []byte(strings.Repeat("x", 32)), JWTSecret: strings.Repeat("ab", 32)}
	st := settings.NewStoreForTest(map[string]string{"auth.api_keys_enabled": "true"})
	rl := middleware.NewRateLimiter(ctx)
	a := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, ctx)
	r := buildRouter(cfg, db, st, rl, a, &handler.Handler{DB: db, Settings: st}, analyticshandler.NewHandler(nil, nil), ctx)
	id := uuid.NewString()
	token, err := auth.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	key := middleware.APITokenPrefix + token
	if _, err := fixture.Exec(ctx, `INSERT INTO users (id,username,is_admin,email_verified,is_active) VALUES ($1,$2,true,true,true)`, id, "test-"+id); err != nil {
		t.Fatal(err)
	}
	defer fixture.Exec(ctx, "DELETE FROM users WHERE id=$1", id)
	if _, err := fixture.Exec(ctx, `INSERT INTO user_api_keys(user_id,name,key_prefix,key_hash,scopes) VALUES ($1,'route',$2,$3,'{routes:read}')`, id, key[:12], fmt.Sprintf("%x", sha256.Sum256([]byte(key)))); err != nil {
		t.Fatal(err)
	}
	jwt, err := auth.IssueJWT(id, true, true, false, cfg.JWTSecretBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, bearer string
		status       int
	}{
		{"sports/taxonomy", "", 200}, {"target-places?link_token=sample", "", 200}, {"target-places", jwt, 200}, {"target-places", "invalid", 401},
		{"auth/sessions", "", 401}, {"auth/sessions", jwt, 200}, {"admin/users", jwt, 200}, {"target-places", key, 200}, {"admin/users", key, 403},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/"+c.path, nil)
		if c.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+c.bearer)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.path, rec.Code, c.status)
		}
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond * 10) {
		var touched bool
		if err := fixture.QueryRow(ctx, "SELECT last_used_at IS NOT NULL FROM user_api_keys WHERE user_id=$1", id).Scan(&touched); err != nil {
			t.Fatal(err)
		}
		if touched {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing key usage")
		}
	}
}
