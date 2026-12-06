package database

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

type streamCopyMetrics struct {
	losslessConsolidatedTotal prometheus.Counter
	conflictsPreservedTotal   prometheus.Counter
}

func newStreamCopyMetrics(reg prometheus.Registerer) *streamCopyMetrics {
	if reg == nil {
		reg = prometheus.DefaultRegisterer
	}
	m := &streamCopyMetrics{
		losslessConsolidatedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "skadia_stream_copy_lossless_consolidated_total",
			Help: "Total extra stream rows consolidated losslessly (exact duplicates or complementary NULL merges) in copyStreams.",
		}),
		conflictsPreservedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "skadia_stream_copy_conflicts_preserved_total",
			Help: "Total conflicting timestamp groups preserved untouched by copyStreams rather than silently overwritten.",
		}),
	}
	mustRegister(reg, m.losslessConsolidatedTotal)
	mustRegister(reg, m.conflictsPreservedTotal)
	return m
}

var defaultStreamCopyMetrics = sync.OnceValue(func() *streamCopyMetrics {
	return newStreamCopyMetrics(prometheus.DefaultRegisterer)
})
