package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// segCollector accumulates segment IDs that need rank updates across concurrent
// reprocessActivity calls. When non-nil it is passed to reprocessActivity to
// defer ranking until after all workers complete.
type segCollector struct {
	m sync.Map // key: segmentID (string) → struct{}
}

// add records a segment ID for deferred ranking.
func (c *segCollector) add(segID string) { c.m.Store(segID, struct{}{}) }

// forEach iterates over all collected segment IDs.
func (c *segCollector) forEach(fn func(segID string)) {
	c.m.Range(func(k, _ any) bool {
		fn(k.(string))
		return true
	})
}

// runBulkRecompute recomputes the activities of userID that filter selects,
// with scope (nil = all), on RECOMPUTE_WORKERS workers. It reports the total
// and the progress (processed + failed) to r and keeps the message
// workshopOperations.reprocess.run.done {processed, failed, total} current,
// so that the status of a running recompute can be read on every instance.
// Segment ranks are updated once per affected segment after the workers
// finished, and one analytics invalidation is published.
//
// err is the cause of a cancelled ctx (the run stops dispatching and waits
// for the activities in work), an error listing the activities, or, when
// more than 10 % of the activities failed, a tasks.PermanentError with the
// first failures (message …run.tooManyFailures). Without activities nothing
// is reported but the total 0.
func (h *Handler) runBulkRecompute(ctx context.Context, userID string, filter database.ReprocessFilter, scope map[string]bool, r tasks.Reporter) (processed, failed int, err error) {
	ids, err := h.DB.ListActivityIDsFiltered(ctx, userID, &filter)
	if err != nil {
		return 0, 0, fmt.Errorf("list activities: %w", err)
	}
	if recomputeDevicesOnly(scope) && len(ids) != 0 {
		ids, err = h.DB.RecorderActivityIDs(ctx, userID, ids)
		if err != nil {
			return 0, 0, fmt.Errorf("list recording activities: %w", err)
		}
	}
	total := len(ids)
	r.SetTotal(int64(total))
	if total == 0 {
		return 0, 0, nil
	}

	workers := recomputeWorkerCount()
	started := time.Now()
	const (
		maxErrTexts  = 5
		messageEvery = 2 * time.Second
	)
	var (
		partial     partialRecomputes
		mu          sync.Mutex // guards the counts, errTexts and lastMessage
		reportMu    sync.Mutex // one progress write at a time, outside mu
		errTexts    []string
		lastMessage time.Time
	)
	counts := func() map[string]any {
		params := map[string]any{"processed": processed, "failed": failed, "total": total}
		partial.addTo(params)
		return params
	}

	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var coll segCollector
dispatch:
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
			break dispatch
		case sem <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-sem }()
			run := activityRecompute{h: h, activityID: id, userID: userID, bulk: true}
			rerr := run.execute(ctx, scope, 0, &coll)
			if rerr != nil {
				slog.Error("reprocess-all: activity failed", "id", id, "error", rerr)
			}
			mu.Lock()
			if rerr != nil {
				failed++
				if len(errTexts) < maxErrTexts {
					errTexts = append(errTexts, fmt.Sprintf("%s: %v", id, rerr))
				}
			} else {
				processed++
				partial.add(run.skipped)
			}
			mu.Unlock()
			// The reporter writes to the database: write outside mu, so the
			// other workers do not wait for it. A worker that finds a write
			// in progress leaves the report to the next one; the counts are
			// read under reportMu, so the writes never go back.
			if !reportMu.TryLock() {
				return
			}
			defer reportMu.Unlock()
			mu.Lock()
			done := int64(processed + failed)
			var msg map[string]any
			if now := time.Now(); now.Sub(lastMessage) >= messageEvery {
				lastMessage = now
				msg = counts()
			}
			mu.Unlock()
			r.SetProgress(done)
			if msg != nil {
				r.SetMessage(recomputeMsgDone, msg)
			}
		})
	}
	wg.Wait()
	r.SetProgress(int64(processed + failed))

	// One analytics invalidation for the whole run (per activity it was
	// suppressed with skipAnalyticsEvent).
	if h.AnalyticsInvalidator != nil {
		if perr := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); perr != nil {
			slog.Warn("analytics invalidate failed", "user_id", userID, "error", perr)
		}
	}
	if ctx.Err() != nil {
		slog.Info("reprocess-all: stopped", "user_id", userID, "total", total, "processed", processed,
			"failed", failed, "cause", context.Cause(ctx))
		return processed, failed, context.Cause(ctx)
	}

	// Deferred segment ranking: rank each affected segment exactly once,
	// regardless of how many activities matched it.
	coll.forEach(func(segID string) {
		if rerr := h.DB.UpdateSegmentEffortRanks(ctx, segID); rerr != nil {
			slog.Warn("reprocess-all: deferred segment ranking failed", "segment_id", segID, "error", rerr)
		}
		if _, err := h.DB.RebuildTargetObservationsFromSegmentEfforts(ctx, segID, 1000); err != nil {
			slog.Warn("reprocess-all: rebuild target observations failed", "segment_id", segID, "error", err)
		}
	})

	slog.Info("reprocess-all: finished", "user_id", userID, "total", total, "processed", processed,
		"failed", failed, "workers", workers, "duration", time.Since(started).Round(time.Second))

	if tooManyRecomputeFailures(failed, total) {
		r.SetMessage(recomputeMsgTooManyFailures, counts())
		summary := fmt.Sprintf("%d of %d activities failed: %s", failed, total, strings.Join(errTexts, "; "))
		if rest := failed - len(errTexts); rest > 0 {
			summary += fmt.Sprintf(" … and %d more", rest)
		}
		return processed, failed, tasks.PermanentError(errors.New(summary))
	}
	r.SetMessage(recomputeMsgDone, counts())
	return processed, failed, nil
}

// recomputeWorkerCount accepts 1–32 workers and defaults to four.
func recomputeWorkerCount() int {
	if s := os.Getenv("RECOMPUTE_WORKERS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= 32 {
			return n
		}
	}
	return 4
}
