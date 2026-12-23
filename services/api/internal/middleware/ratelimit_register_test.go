package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestRateLimitRegisterNamesCodeAndWaitingTime(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	h := middleware.RateLimitRegister(&middleware.RateLimiter{})(next)
	var got *httptest.ResponseRecorder
	for range 4 {
		got = httptest.NewRecorder()
		h.ServeHTTP(got, httptest.NewRequest(http.MethodPost, "/", nil))
	}
	if got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") != "1200" ||
		!strings.Contains(got.Body.String(), `"too_many_requests"`) {
		t.Fatalf("limited response = %d, %q, %s", got.Code, got.Header().Get("Retry-After"), got.Body)
	}
}
