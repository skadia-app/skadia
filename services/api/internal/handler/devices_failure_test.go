package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// servePushDevice calls one of the three push device handlers as user.
func servePushDevice(serve http.HandlerFunc, method, user, id, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1/devices", strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), user, false), chi.RouteCtxKey, rctx))
	res := httptest.NewRecorder()
	serve(res, req)
	return res
}

// pushDeviceCalls are the three routes with a valid request each.
func pushDeviceCalls(h *Handler, user, id, token string) map[string]func() *httptest.ResponseRecorder {
	return map[string]func() *httptest.ResponseRecorder{
		"register": func() *httptest.ResponseRecorder {
			return servePushDevice(h.RegisterDevice, http.MethodPost, user, "", `{"token":"`+token+`","platform":"ios","device_name":"Synthetic phone"}`)
		},
		"list": func() *httptest.ResponseRecorder { return servePushDevice(h.ListDevices, http.MethodGet, user, "", "") },
		"remove": func() *httptest.ResponseRecorder {
			return servePushDevice(h.DeleteDevice, http.MethodDelete, user, id, "")
		},
	}
}

// An ID the database cannot read names no registration. The route answers
// like for an unknown ID and does not ask the database: the handler has none.
func TestRemovingAPushDeviceWithMalformedID(t *testing.T) {
	h := &Handler{}
	id := uuid.NewString()
	for _, malformed := range []string{"not-an-id", id[:35], "{" + id + "}", "urn:uuid:" + id} {
		res := servePushDevice(h.DeleteDevice, http.MethodDelete, uuid.NewString(), malformed, "")
		if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), "device not found") {
			t.Fatalf("%q: HTTP %d: %s", malformed, res.Code, res.Body)
		}
	}
}

// A route that cannot reach its account-bound transaction is a server error.
// It must not look like a success, an empty list or a missing registration.
func TestPushDeviceRoutesReportDatabaseFailures(t *testing.T) {
	pool, err := pgxpool.NewWithConfig(t.Context(), testdb.Open(t).Config())
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	h := &Handler{DB: &database.DB{Pool: pool}}
	for name, call := range pushDeviceCalls(h, uuid.NewString(), uuid.NewString(), "synthetic-"+uuid.NewString()) {
		t.Run(name, func(t *testing.T) {
			if res := call(); res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), "registered") ||
				strings.Contains(res.Body.String(), "not found") || strings.HasPrefix(strings.TrimSpace(res.Body.String()), "[") {
				t.Fatalf("HTTP %d: %s", res.Code, res.Body)
			}
		})
	}
}

// A right taken away from the request role is a server error on the route
// that needs it, never an empty list or a missing registration.
func TestPushDeviceRoutesReportMissingGrants(t *testing.T) {
	fixture := testdb.Open(t)
	h := &Handler{DB: &database.DB{Pool: fixture}}
	user, token := uuid.NewString(), "synthetic-"+uuid.NewString()
	if _, err := fixture.Exec(t.Context(), `INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test')`, user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := fixture.Exec(ctx, `DELETE FROM users WHERE id=$1`, user); err != nil {
			t.Error(err)
		}
	})
	var id, request string
	if err := fixture.QueryRow(t.Context(), `INSERT INTO device_tokens (user_id, token, platform) VALUES ($1, $2, 'ios')
		RETURNING id::text, public.skadia_db_role('skadia_request')::text`, user, token).Scan(&id, &request); err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{request}.Sanitize()
	calls := pushDeviceCalls(h, user, id, token)
	for _, tc := range []struct{ name, right, route string }{
		{"read column", ` SELECT (device_name) ON public.device_tokens `, "list"},
		{"remove rows", ` DELETE ON public.device_tokens `, "remove"},
		{"registration function", ` EXECUTE ON FUNCTION public.skadia_register_push_device(text, text, text) `, "register"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if _, err := fixture.Exec(ctx, `GRANT`+tc.right+`TO `+role); err != nil {
					t.Errorf("restore the right of the request role: %v", err)
				}
			}
			t.Cleanup(restore)
			if _, err := fixture.Exec(t.Context(), `REVOKE`+tc.right+`FROM `+role); err != nil {
				t.Fatal(err)
			}
			if res := calls[tc.route](); res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), "registered") ||
				strings.Contains(res.Body.String(), "not found") || strings.HasPrefix(strings.TrimSpace(res.Body.String()), "[") {
				t.Fatalf("%s without the right: HTTP %d: %s", tc.route, res.Code, res.Body)
			}
			restore()
			if res := calls[tc.route](); res.Code != http.StatusOK && res.Code != http.StatusNoContent {
				t.Fatalf("%s with the right: HTTP %d: %s", tc.route, res.Code, res.Body)
			}
		})
	}
}
