package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestDatabaseIdentityGuestFlow(t *testing.T) {
	called := 0
	handler := DatabaseIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		if userID, ok := dbaccount.Viewer(r.Context()); !ok || userID != "" {
			t.Errorf("viewer = %q, %t; want guest", userID, ok)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/public", nil))
	if called != 1 || rec.Code != http.StatusNoContent {
		t.Fatalf("handler calls = %d, status = %d", called, rec.Code)
	}
}

func TestDatabaseIdentitySignedInFlow(t *testing.T) {
	const userID = "00000000-0000-4000-9000-000000000011"
	cases := []struct {
		name        string
		method      string
		userIsAdmin bool
		isAdmin     bool
	}{
		{"session", "jwt", false, false},
		{"admin session", "jwt", true, true},
		{"scoped key", "api_key", true, false},
		{"admin scoped key", "api_key", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := 0
			viewer := DatabaseIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called++
				if got, ok := dbaccount.Viewer(r.Context()); !ok || got != userID {
					t.Errorf("viewer = %q, %t; want %q", got, ok, userID)
				}
				if GetAuthMethod(r.Context()) != tc.method || GetIsAdmin(r.Context()) != tc.isAdmin || GetUserIsAdmin(r.Context()) != tc.userIsAdmin {
					t.Error("authentication metadata changed")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			// The outer middleware provides the public default. Authentication
			// and scope middleware supply their final metadata before rebinding.
			handler := DatabaseIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := context.WithValue(r.Context(), UserIDKey, userID)
				ctx = context.WithValue(ctx, UserIsAdminKey, tc.userIsAdmin)
				ctx = context.WithValue(ctx, IsAdminKey, tc.isAdmin)
				ctx = context.WithValue(ctx, AuthMethodKey, tc.method)
				viewer.ServeHTTP(w, r.WithContext(ctx))
			}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/account", nil))
			if called != 1 || rec.Code != http.StatusNoContent {
				t.Fatalf("handler calls = %d, status = %d", called, rec.Code)
			}
		})
	}
}

func TestDatabaseIdentityAdminDecision(t *testing.T) {
	pool, _ := strict.Open(t)
	for _, tc := range []struct{ accountAdmin, allowed, want bool }{
		{true, true, true}, {true, false, false}, {false, true, false}, {false, false, false},
	} {
		ctx := context.WithValue(t.Context(), UserIDKey, "00000000-0000-4000-9000-000000000011")
		ctx = context.WithValue(ctx, UserIsAdminKey, tc.accountAdmin)
		ctx = context.WithValue(ctx, IsAdminKey, tc.allowed)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/account", nil)
		var got bool
		handler := DatabaseIdentity(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if err := pool.QueryRow(r.Context(), "SELECT current_setting('app.admin')::boolean").Scan(&got); err != nil {
				t.Fatal(err)
			}
		}))
		handler.ServeHTTP(httptest.NewRecorder(), req)
		if got != tc.want {
			t.Errorf("account admin %t, allowed %t: database admin = %t, want %t", tc.accountAdmin, tc.allowed, got, tc.want)
		}
	}
}

func TestDatabaseIdentityRetainsRequestContext(t *testing.T) {
	type requestKey struct{}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), requestKey{}, "request-value"))
	defer cancel()
	handler := DatabaseIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(requestKey{}) != "request-value" || r.Context().Done() != ctx.Done() {
			t.Error("request context was replaced")
		}
		if r.Method != http.MethodGet || r.URL.Path != "/public" {
			t.Error("request changed")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/public", nil).WithContext(ctx))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestDatabaseIdentityDevAuthRoute(t *testing.T) {
	router := chi.NewRouter()
	router.Use(DatabaseIdentity)
	called := 0
	router.Group(func(r chi.Router) {
		r.Use(DevAuthMiddleware)
		r.Use(DatabaseIdentity)
		r.Get("/account", func(w http.ResponseWriter, r *http.Request) {
			called++
			if userID, ok := dbaccount.Viewer(r.Context()); !ok || userID != GetUserID(r.Context()) || userID == "" {
				t.Errorf("viewer = %q, %t; want the signed-in development account", userID, ok)
			}
			if !GetIsAdmin(r.Context()) || !GetUserIsAdmin(r.Context()) || GetAuthMethod(r.Context()) != "jwt" {
				t.Error("development authentication metadata changed")
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/account", nil))
	if called != 1 || rec.Code != http.StatusNoContent {
		t.Fatalf("handler calls = %d, status = %d", called, rec.Code)
	}
}

func TestLinkIdentity(t *testing.T) {
	pool, _ := strict.Open(t)
	req := httptest.NewRequest(http.MethodGet, "/public?link_token=example", nil)
	DatabaseIdentity(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var digest string
		if err := pool.QueryRow(r.Context(), "SELECT current_setting('app.link_token_hash')").Scan(&digest); err != nil || digest != HashObjectAccessLinkToken("example") {
			t.Fatal(digest, err)
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
}
