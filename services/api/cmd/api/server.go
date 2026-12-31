package main

import (
	"context"
	"log/slog"
	"net/http"
	_ "net/http/pprof"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const metricsAddrEnv = "SKADIA_METRICS_ADDR"

// detachedWorkMetric shows work that outlives the request or job that
// started it. The number tells whether a server has finished what it was
// asked to do; shutdown does not look at it and waits for a part of this
// work only.
const detachedWorkMetric = "skadia_detached_work"

var _ = promauto.NewGaugeFunc(prometheus.GaugeOpts{
	Name: detachedWorkMetric,
	Help: "Pieces of work that were started or scheduled to go on after their request or job and have not ended yet.",
}, func() float64 { return float64(dbaccount.DetachedWork()) })

func startProfiler() {
	if os.Getenv("ENABLE_PPROF") == "true" {
		go func() {
			slog.Info("pprof server listening", "addr", "127.0.0.1:6060")
			if err := http.ListenAndServe("127.0.0.1:6060", nil); err != nil {
				slog.Error("pprof server failed", "error", err)
			}
		}()
	}
}

func newAPIServer(addr string, r http.Handler) *http.Server {
	return &http.Server{
		Addr:         addr,
		Handler:      r,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 10 * time.Minute,
		IdleTimeout:  120 * time.Second,
	}
}

// servingShutdown are the steps of an orderly stop of the HTTP listener and
// the background work, in the order stopServing calls them.
type servingShutdown struct {
	stopHTTP      func(context.Context) error
	beginClosing  func(context.Context)
	drainJobs     func(time.Duration) bool
	cancelQueries func()
	finishClosing func(ctx context.Context, drained bool)
}

// Time budget of an orderly stop: docker-compose stop_grace_period is 30s.
const (
	shutdownHTTPTimeout = 5 * time.Second
	shutdownJobsTimeout = 20 * time.Second
	// Statements that hang can hold every connection of the pool. The stop
	// goes on when the cancel does not get one.
	shutdownCancelTimeout = 3 * time.Second
)

// stopServing stops the HTTP listener first and finishes in-flight requests,
// so that no handler starts a job once the task engine closes. Then the
// engine stops claiming, marks its running scheduled jobs and cancels its
// local jobs with the cause "shutdown" (they start again after the restart),
// and all background jobs are cancelled and awaited. Jobs that do not end in
// time get their queries cancelled. Last the heartbeat stops; the worker row
// is deleted only when everything drained, otherwise its lease expires once
// the process is gone. A job stamped with this worker after the row was
// deleted would look abandoned to the other instances while this process
// still writes it, hence the listener goes first.
func stopServing(s servingShutdown) (drained bool) {
	httpCtx, httpCancel := context.WithTimeout(context.Background(), shutdownHTTPTimeout)
	if err := s.stopHTTP(httpCtx); err != nil {
		slog.Error("server forced to shutdown", "error", err)
	}
	httpCancel()

	s.beginClosing(context.Background())
	drained = s.drainJobs(shutdownJobsTimeout)
	if !drained {
		slog.Warn("shutdown: background jobs did not finish, killing stale DB queries")
		s.cancelQueries()
	}
	s.finishClosing(context.Background(), drained)
	return drained
}

// staleQueryAge is how long a statement must have run to be cancelled at the
// end of a stop.
const staleQueryAge = 5 * time.Second

// cancelWorkerQueries cancels what the sessions of this process still run.
// Active DB queries from orphaned goroutines would block locks
// indefinitely. Kill them so PostgreSQL can release row-locks before
// SIGKILL arrives. Only this process's sessions: other instances and
// command-line runs that share a database login keep their queries.
func cancelWorkerQueries(pool *pgxpool.Pool, applicationName string) {
	ctx, cancel := context.WithTimeout(dbaccount.System(context.Background(), dbaccount.Jobs), shutdownCancelTimeout)
	defer cancel()
	if _, err := pool.Exec(ctx, "SELECT public.skadia_cancel_worker_queries($1, $2)", applicationName, staleQueryAge); err != nil {
		slog.Warn("failed to cancel active queries on shutdown", "error", err)
	}
}

func mountMetricsRoute(r chi.Router, handler http.Handler) {
	r.With(middleware.RequireSessionJWT(), middleware.RequireAdmin()).Get("/metrics", handler.ServeHTTP)
}

func newInternalMetricsServer(addr string, handler http.Handler) *http.Server {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", handler)
	return &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  30 * time.Second,
	}
}

func startInternalMetricsServer(srv *http.Server, exit func(int)) {
	if srv == nil {
		return
	}
	go func() {
		slog.Info("internal metrics server starting", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("internal metrics server failed", "error", err)
			exit(1)
		}
	}()
}

func stopInternalMetricsServer(metricsSrv *http.Server) {
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if metricsSrv != nil {
		if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
			slog.Error("metrics server forced to shutdown", "error", err)
		}
	}
}
