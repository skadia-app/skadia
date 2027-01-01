package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
)

func TestCoverageOverlaysRequireSignIn(t *testing.T) {
	router := buildLiveTestRouter(t, nil)
	session, err := auth.IssueJWT(uuid.NewString(), false, true, false, 0, []byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/api/v1/coverage/info", "/api/v1/coverage/tiles/forest/10/535/362.png"} {
		for _, tc := range []struct {
			name, credential string
			status           int
		}{
			{"anonymous", "", http.StatusUnauthorized},
			// The test router has no coverage grids, so 503 shows that the handler was reached.
			{"session", session, http.StatusServiceUnavailable},
		} {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if tc.credential != "" {
					req.Header.Set("Authorization", "Bearer "+tc.credential)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.status, rec.Body.String())
				}
			})
		}
	}
}
