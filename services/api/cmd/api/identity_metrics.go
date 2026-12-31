package main

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

var accountReportsDesc = prometheus.NewDesc("skadia_database_identity_reports_total",
	"Database work that was refused, or let through with a report, by reason.", []string{"reason"}, nil)

// accountMetrics shows the counters of the identity checks. The reasons are
// fixed texts: they name no account and no query.
type accountMetrics struct{ accounts *dbaccount.Switch }

func (accountMetrics) Describe(ch chan<- *prometheus.Desc) { ch <- accountReportsDesc }

func (m accountMetrics) Collect(ch chan<- prometheus.Metric) {
	for reason, count := range m.accounts.ReportCounts() {
		ch <- prometheus.MustNewConstMetric(accountReportsDesc, prometheus.CounterValue, float64(count), reason)
	}
}
