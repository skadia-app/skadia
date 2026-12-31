package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/observability"
)

func TestMetricsShowDetachedWork(t *testing.T) {
	read := func() float64 {
		t.Helper()
		rec := httptest.NewRecorder()
		observability.NewMetricsHandler(prometheus.DefaultGatherer).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		value, ok := metricValue(rec.Body.String(), detachedWorkMetric)
		if !ok {
			t.Fatalf("no %s in the metrics", detachedWorkMetric)
		}
		return value
	}
	before, release := read(), make(chan struct{})
	dbaccount.Go(t.Context(), func(context.Context) { <-release })
	if got := read(); got != before+1 {
		t.Fatalf("%s = %v while work runs, want %v", detachedWorkMetric, got, before+1)
	}
	close(release)
	for deadline := time.Now().Add(5 * time.Second); read() != before; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not return to %v", detachedWorkMetric, before)
		}
	}
}

// metricValue reads an unlabelled sample from the text exposition format.
func metricValue(metrics, name string) (float64, bool) {
	for line := range strings.SplitSeq(metrics, "\n") {
		if rest, ok := strings.CutPrefix(line, name+" "); ok {
			value, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
			return value, err == nil
		}
	}
	return 0, false
}

func TestMountMetricsRouteRequiresAdminContext(t *testing.T) {
	router := chi.NewRouter()
	mountMetricsRoute(router, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated metrics status = %d, want 403", rec.Code)
	}

	adminReq := req.WithContext(context.WithValue(req.Context(), middleware.IsAdminKey, true))
	adminRec := httptest.NewRecorder()
	router.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusNoContent {
		t.Fatalf("admin metrics status = %d, want 204", adminRec.Code)
	}
}

func TestNewInternalMetricsServerDisabledWithoutAddr(t *testing.T) {
	if srv := newInternalMetricsServer("", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); srv != nil {
		t.Fatalf("server = %#v, want nil", srv)
	}
}

func TestNewInternalMetricsServerServesMetricsWithoutAdminMiddleware(t *testing.T) {
	srv := newInternalMetricsServer(" 127.0.0.1:0 ", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	if srv == nil {
		t.Fatal("server = nil, want configured server")
	}
	if srv.Addr != "127.0.0.1:0" {
		t.Fatalf("server addr = %q, want 127.0.0.1:0", srv.Addr)
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("internal metrics status = %d, want 204", rec.Code)
	}

	missingReq := httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil)
	missingRec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("internal non-metrics status = %d, want 404", missingRec.Code)
	}
}
