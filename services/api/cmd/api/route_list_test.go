package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

var updateRouteList = flag.Bool("update", false, "rewrite testdata/routes.txt from the live router")

const routeListPath = "testdata/routes.txt"

// TestRouteList pins every route with its method and the access it demands, so
// that a lost route or a lost access check shows up as a changed line. After an
// intended change run
//
//	go test ./cmd/api -run TestRouteList -update
//
// and check the diff of testdata/routes.txt. It does not check handlers, rate
// limits, the password-change gate, RequireRecordIDs or the API key policy,
// which has its own tests.
func TestRouteList(t *testing.T) {
	type entry struct{ access, route string }
	var entries []entry
	if err := chi.Walk(buildLiveTestRouter(t, nil), func(method, route string, _ http.Handler, chain ...func(http.Handler) http.Handler) error {
		entries = append(entries, entry{routeAccess(t, chain, method, len(entries)), fmt.Sprintf("%-6s %s", method, route)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.route, b.route) })
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = fmt.Sprintf("%-13s %s", e.access, e.route)
	}
	if *updateRouteList {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(routeListPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := os.ReadFile(routeListPath)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(string(saved)), "\n")
	for _, line := range want {
		if !slices.Contains(lines, line) {
			t.Errorf("missing or changed: %s", line)
		}
	}
	for _, line := range lines {
		if !slices.Contains(want, line) {
			t.Errorf("not in %s: %s", routeListPath, line)
		}
	}
	if t.Failed() {
		t.Log("after an intended change: go test ./cmd/api -run TestRouteList -update")
	}
}

// routeAccess runs only the middleware chain of a route, never its handler:
//
//	none           looks at no credentials
//	optional       rejects only unusable credentials
//	required       rejects a request without credentials
//	session        also rejects API keys
//	admin          also rejects a signed-in user without admin rights
//	admin+session  both
//
// Its own client address and user per route keep the rate limits out.
func routeAccess(t *testing.T, chain chi.Middlewares, method string, n int) string {
	t.Helper()
	probe := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	send := func(h http.Handler, header, value string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/", nil)
		req.RemoteAddr = fmt.Sprintf("10.0.%d.%d:1", n/256, n%256)
		if header != "" {
			req.Header.Set(header, value)
		}
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, chi.NewRouteContext())
		if header == "X-API-Key" {
			ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	route := chain.Handler(probe)
	if send(route, "", "").Code != http.StatusUnauthorized {
		if send(route, "Authorization", "malformed").Code == http.StatusUnauthorized {
			return "optional"
		}
		return "none"
	}

	user, err := auth.IssueJWT(fmt.Sprintf("00000000-0000-0000-0000-%012d", n), false, true, false, 0, []byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	admin := send(route, "Authorization", "Bearer "+user).Code == http.StatusForbidden
	// One middleware at a time: checking an API key needs the database, so the
	// whole chain would stop there before a later session check.
	session := slices.ContainsFunc(chain, func(mw func(http.Handler) http.Handler) bool {
		rec := send(mw(probe), "X-API-Key", "ska_"+strings.Repeat("a", 43))
		return rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "session_auth_required")
	})
	switch {
	case admin && session:
		return "admin+session"
	case admin:
		return "admin"
	case session:
		return "session"
	default:
		return "required"
	}
}
