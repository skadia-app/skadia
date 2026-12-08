package observability

import (
	"net/http"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// NewMetricsHandler exposes a Prometheus gatherer through the text exposition format.
func NewMetricsHandler(gatherer prometheus.Gatherer) http.Handler {
	return promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{})
}

// TaskMetrics are the metrics of the background job engine.
type TaskMetrics struct {
	RunsTotal           *prometheus.CounterVec   // label task, status
	RunDuration         *prometheus.HistogramVec // label task
	DueLag              *prometheus.HistogramVec // label task
	AliveWorkers        prometheus.Gauge
	ReapedOrphans       *prometheus.CounterVec // label table
	InstanceRunFailures *prometheus.CounterVec // label task
}

// NewTaskMetrics creates the engine metrics and registers them with reg
// (prometheus.DefaultRegisterer when nil).
func NewTaskMetrics(reg prometheus.Registerer) *TaskMetrics {
	if reg == nil {
		reg = prometheus.DefaultRegisterer
	}
	m := &TaskMetrics{
		RunsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "skadia_task_runs_total",
			Help: "Engine runs ended, by task key and final status (completed, skipped, failed, shutdown).",
		}, []string{"task", "status"}),
		RunDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "skadia_task_run_duration_seconds",
			Help:    "Duration of engine runs from claim to completion.",
			Buckets: []float64{0.1, 1, 5, 30, 60, 300, 900, 3600, 4 * 3600, 12 * 3600, 24 * 3600},
		}, []string{"task"}),
		DueLag: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "skadia_task_due_lag_seconds",
			Help:    "Delay between a schedule's due time and its claim.",
			Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 900, 3600, 6 * 3600},
		}, []string{"task"}),
		AliveWorkers: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "skadia_task_workers_alive",
			Help: "Registered API instances with a recent heartbeat, as last seen by this instance.",
		}),
		ReapedOrphans: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "skadia_task_reaped_orphans_total",
			Help: "Running job rows of dead workers ended or taken over by the reaper, by table.",
		}, []string{"table"}),
		InstanceRunFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "skadia_task_instance_run_failures_total",
			Help: "Failed runs of instance-local maintenance work, by task key.",
		}, []string{"task"}),
	}
	reg.MustRegister(m.RunsTotal, m.RunDuration, m.DueLag, m.AliveWorkers, m.ReapedOrphans, m.InstanceRunFailures)
	return m
}

// DefaultTaskMetrics returns the process-wide engine metrics registered with
// prometheus.DefaultRegisterer.
var DefaultTaskMetrics = sync.OnceValue(func() *TaskMetrics {
	return NewTaskMetrics(prometheus.DefaultRegisterer)
})
