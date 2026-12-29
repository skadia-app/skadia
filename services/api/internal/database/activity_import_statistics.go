package database

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

const (
	analyzeActivityImports = "ANALYZE public.activities, public.activity_fusion_memberships, public.recording_groups, public.recording_group_members"
	statisticsDelay        = time.Second
	statisticsInterval     = 30 * time.Second
	statisticsTimeout      = 10 * time.Second
)

var errStatisticsBusy = errors.New("another activity statistics refresh is running")

// activityStatistics coalesces committed writes across accounts and requests.
// The mutex protects only the timer and state, never database work.
type activityStatistics struct {
	mu            sync.Mutex
	dirty, closed bool
	timer         *time.Timer
	running       chan struct{}
	next          time.Time
}

// ActivityImported records an insert or replacement after commit. Server
// workers refresh during long imports. Short-lived commands flush on Close.
func (db *DB) ActivityImported() {
	db.activityStats.mark(db.refreshActivityStatistics, db.workerID != "")
}

func (s *activityStatistics) mark(refresh func(context.Context) error, background bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty = true
	if background {
		s.schedule(refresh)
	}
}

func (s *activityStatistics) schedule(refresh func(context.Context) error) {
	if s.closed || !s.dirty || s.timer != nil || s.running != nil {
		return
	}
	delay := max(statisticsDelay, time.Until(s.next))
	s.timer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		s.timer = nil
		if s.closed {
			s.mu.Unlock()
			return
		}
		// A commit during the sample must schedule another pass.
		s.dirty = false
		s.running = make(chan struct{})
		s.next = time.Now().Add(statisticsInterval)
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), statisticsTimeout)
		err := refresh(ctx)
		cancel()
		if err != nil {
			slog.Warn("refresh activity statistics after import", "reason", importdiag.LogReason(err))
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		close(s.running)
		s.running = nil
		// Retry contention and later commits. Other errors stay pending for
		// the next import or shutdown without a permanent error loop.
		retry := s.dirty || errors.Is(err, errStatisticsBusy)
		s.dirty = s.dirty || err != nil
		if retry {
			s.schedule(refresh)
		}
	})
}

// close drains a running pass and any later commits within one time budget.
func (s *activityStatistics) close(refresh func(context.Context) error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
	running := s.running
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), statisticsTimeout)
	defer cancel()
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
			slog.Warn("timed out draining activity statistics refresh")
			return
		}
	}
	s.mu.Lock()
	dirty := s.dirty
	s.dirty = false
	s.mu.Unlock()
	if dirty {
		if err := refresh(ctx); err != nil {
			slog.Warn("flush activity statistics on shutdown", "reason", importdiag.LogReason(err))
		}
	}
}

func (db *DB) refreshActivityStatistics(ctx context.Context) error {
	ctx = dbaccount.System(ctx, dbaccount.Upkeep)
	for {
		err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return refreshActivityStatisticsTx(ctx, tx) })
		if !errors.Is(err, errStatisticsBusy) {
			return err
		}
		// A peer may have sampled before our commit. Retry without holding a
		// connection or making any importing request wait for its transaction.
		select {
		case <-ctx.Done():
			return errors.Join(errStatisticsBusy, ctx.Err())
		case <-time.After(statisticsDelay):
		}
	}
}

func refreshActivityStatisticsTx(ctx context.Context, tx pgx.Tx) error {
	var acquired bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended('activity_import_statistics', 0))").Scan(&acquired); err != nil {
		return err
	}
	if !acquired {
		return errStatisticsBusy
	}
	if err := dbaccount.SetLocal(ctx, tx, "lock_timeout", "250ms"); err != nil {
		return err
	}
	query := analyzeActivityImports
	if dbaccount.Bound(tx) {
		query = "SELECT public.skadia_analyze_imports()"
	}
	_, err := tx.Exec(ctx, query)
	return err
}
