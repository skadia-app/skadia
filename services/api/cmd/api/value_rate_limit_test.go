package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The value routes that start or cancel jobs are rate limited per user in
// the real router: once the burst is used up they answer 429 as a problem
// with code rate_limited and Retry-After; another user keeps their own
// limit.
func TestValueRoutes_RateLimitedThroughRouter(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	r := buildLiveTestRouter(t, db)
	secret := []byte(strings.Repeat("a", 32))

	newUser := func() string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(context.Background(), `
			INSERT INTO users (id, username, email, email_verified, registration_source, is_active)
			VALUES ($1, $2, $3, true, 'test', true)`,
			id, "vrl_"+id[:8], "vrl_"+id[:8]+"@example.test"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id) })
		tok, err := auth.IssueJWT(id, false, true, false, 0, secret)
		if err != nil {
			t.Fatalf("issue token: %v", err)
		}
		return tok
	}
	user, other := newUser(), newUser()

	send := func(tok, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	routes := []struct {
		path, body string
		burst      int
		retryAfter string
	}{
		{"/api/v1/activities/value-check", "{", 3, "6"},
		{"/api/v1/activities/value-decisions/bulk", "{", 3, "6"},
		{"/api/v1/value-jobs/" + uuid.NewString() + "/cancel", "", 5, "3"},
		{"/api/v1/hardware/" + uuid.NewString() + "/value-rules/apply", `{"dry_run": true}`, 5, "6"},
	}
	for _, c := range routes {
		for i := range c.burst {
			if rec := send(user, c.path, c.body); rec.Code == http.StatusTooManyRequests || rec.Code == http.StatusUnauthorized {
				t.Fatalf("%s request %d: %d %s", c.path, i+1, rec.Code, rec.Body.String())
			}
		}
		rec := send(user, c.path, c.body)
		var problem struct {
			Status int    `json:"status"`
			Code   string `json:"code"`
		}
		if rec.Code != http.StatusTooManyRequests ||
			rec.Header().Get("Content-Type") != "application/problem+json" ||
			rec.Header().Get("Retry-After") != c.retryAfter ||
			json.Unmarshal(rec.Body.Bytes(), &problem) != nil ||
			problem.Code != "rate_limited" || problem.Status != http.StatusTooManyRequests {
			t.Fatalf("%s after the burst: %d %v %s, want 429 rate_limited with Retry-After %s",
				c.path, rec.Code, rec.Header(), rec.Body.String(), c.retryAfter)
		}
		if rec := send(other, c.path, c.body); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("%s other user: 429, want the own limit", c.path)
		}
	}
}

// A map loads many tiles at once, which must not lock out the user, but a user
// cannot ask for them without end.
func TestMapLayerTiles_RateLimitedThroughRouter(t *testing.T) {
	pool := testdb.Open(t)
	r := buildLiveTestRouter(t, &database.DB{Pool: pool})
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_active)
		VALUES ($1, $2, $3, true, 'test', true)`, id, "tiles_"+id[:8], "tiles_"+id[:8]+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id) })
	tok, err := auth.IssueJWT(id, false, true, false, 0, []byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	const burst = 600
	for i := range 20 * burst {
		// Both routes share the limit.
		path := "/api/v1/map-layers/unknown/tiles/0/0/0"
		if i%2 == 1 {
			path = "/api/v1/map-layers/user/unknown/tiles/0/0/0"
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			continue
		}
		if i < burst || rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
			t.Errorf("request %d: %d, Retry-After %q", i+1, rec.Code, rec.Header().Get("Retry-After"))
		}
		return
	}
	t.Error("no limit")
}
