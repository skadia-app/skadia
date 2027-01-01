package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Every gear route with an ID in its path answers a malformed one like an
// unknown record, instead of passing it on to a query that fails.
func TestGearRoutesRejectMalformedIDs(t *testing.T) {
	pool := testdb.Open(t)
	router := buildLiveTestRouter(t, &database.DB{Pool: pool})
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,email,email_verified,registration_source,is_active) VALUES($1,$2,$3,true,'test',true)`, id, "gear_"+id[:8], id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
	session, err := auth.IssueJWT(id, false, true, false, 0, []byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path string) int {
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+session)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	parameter := regexp.MustCompile(`\{[^}]+\}`)
	routes := 0
	if err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/api/v1/gear/") || !parameter.MatchString(route) {
			return nil
		}
		routes++
		for _, malformed := range []string{"undefined", "urn:uuid:" + id} {
			if code := send(method, parameter.ReplaceAllString(route, malformed)); code != http.StatusNotFound {
				t.Errorf("%s %s with %q: %d", method, route, malformed, code)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if routes < 30 {
		t.Fatalf("only %d gear routes found", routes)
	}
}
