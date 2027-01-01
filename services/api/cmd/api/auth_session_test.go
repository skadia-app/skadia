package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestWebSessionTrafficDoesNotSpendCredentialLimits(t *testing.T) {
	r := buildLiveTestRouter(t, nil)
	request := func(method, path string) int {
		req := httptest.NewRequest(method, "/api/v1/auth/"+path, strings.NewReader("{}"))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	for range 24 {
		if got := request("GET", "config"); got != http.StatusOK {
			t.Fatalf("config: %d", got)
		}
		if got := request("POST", "refresh"); got != http.StatusUnauthorized {
			t.Fatalf("missing cookie: %d", got)
		}
	}
	if got := request("POST", "logout"); got != http.StatusOK {
		t.Fatalf("logout: %d", got)
	}
	for range 10 {
		if got := request("POST", "reset-password"); got == http.StatusTooManyRequests {
			t.Fatal("session traffic consumed the reset limit")
		}
	}
	if got := request("POST", "reset-password"); got != http.StatusTooManyRequests {
		t.Fatalf("reset limit: %d", got)
	}
	if got := request("POST", "logout"); got != http.StatusOK {
		t.Fatalf("logout after credential limit: %d", got)
	}
}

func TestWebRefreshLimitSurvivesRotationAndPreservesCookie(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	r := buildLiveTestRouter(t, db)
	id := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users (id, username, registration_source, is_active)
 VALUES ($1,$2,'test',true)`, id, "test_"+id[:8]); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Pool.Exec(t.Context(), "DELETE FROM users WHERE id=$1", id); err != nil {
			t.Errorf("delete user: %v", err)
		}
	}()
	newSession := func() *http.Cookie {
		token, err := auth.GenerateToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := db.CreateRefreshToken(t.Context(), id, 0, uuid.NewString(), auth.HashToken(token), "test", nil, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: auth.RefreshCookieName, Value: token}
	}
	refresh := func(cookie *http.Cookie) *http.Response {
		req := httptest.NewRequest("POST", "/api/v1/auth/refresh", nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Result()
	}
	cookie := newSession()
	for i := range 100 {
		res := refresh(cookie)
		if res.StatusCode == http.StatusTooManyRequests {
			if i < 24 || res.Header.Get("Retry-After") == "" || len(res.Cookies()) != 0 {
				t.Fatalf("unexpected throttle after %d requests", i)
			}
			if got := refresh(newSession()).StatusCode; got != http.StatusOK {
				t.Fatalf("independent session: %d", got)
			}
			if _, _, _, err := db.RotateRefreshToken(t.Context(), auth.HashToken(cookie.Value)); err != nil {
				t.Fatalf("429 consumed token: %v", err)
			}
			return
		}
		if res.StatusCode != http.StatusOK || len(res.Cookies()) != 1 {
			t.Fatalf("refresh %d: %d", i, res.StatusCode)
		}
		cookie = res.Cookies()[0]
	}
	t.Fatal("rotating the cookie bypassed the refresh limit")
}
