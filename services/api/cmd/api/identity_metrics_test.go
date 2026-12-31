package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/observability"
)

func TestAccountMetrics(t *testing.T) {
	pool, accounts := strict.OpenProbe(t, dbaccount.Report, map[string]uint64{"missing identity": 2})
	for range 2 {
		if err := pool.Ping(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(accountMetrics{accounts})
	rec := httptest.NewRecorder()
	observability.NewMetricsHandler(registry).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if line := `skadia_database_identity_reports_total{reason="missing identity"} 2`; !strings.Contains(rec.Body.String(), line+"\n") {
		t.Errorf("%s is missing in:\n%s", line, rec.Body)
	}
}
