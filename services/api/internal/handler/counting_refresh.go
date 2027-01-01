package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// The refresh after a change of what counts: an exclusion was switched, a
// recording became the primary of its group, was merged, moved in time,
// deleted, and so on. Triggers record each change in counting_changes within
// its own transaction, whatever code made it; one counting_refresh job per
// user works through them and refreshes what is stored: heatmap rows, gear
// totals, segment counts, the training load curve and the analytics cache.
// Deleting and restoring an account also changes the numbers of the objects it
// wrote about and of the collections its objects are in.

const (
	// countingRefreshBatch is the number of changes a job handles at once.
	// The steps that span activities run once per batch.
	countingRefreshBatch = 500
	// countingRefreshAttempts is how often a batch is tried before its
	// changes are given up, countingRefreshPassingAttempts while one of its
	// errors may pass on its own.
	countingRefreshAttempts        = 3
	countingRefreshPassingAttempts = 10
	// countingRefreshRetryDelay is the pause before another attempt. It
	// doubles with each failed one up to countingRefreshMaxRetryDelay.
	countingRefreshRetryDelay    = time.Minute
	countingRefreshMaxRetryDelay = 10 * time.Minute
)

// countingRefreshState is the job's metadata under "counting_refresh".
type countingRefreshState struct {
	// Processed counts the changes handled so far.
	Processed int64 `json:"processed"`
	// Attempts counts the failed attempts of the current batch.
	Attempts int `json:"attempts,omitempty"`
	// Skipped are the steps of the current batch on which the workers'
	// process kept dying.
	Skipped []string `json:"skipped,omitempty"`
}

// retryAfter counts a failed attempt with the errors of its steps and returns
// the pause before the next one; again is false when the batch is given up. A
// busy curve or a file changed by a concurrent edit is no failure of the batch.
func (s *countingRefreshState) retryAfter(failed []error) (delay time.Duration, again bool) {
	limit := countingRefreshAttempts
	for _, err := range failed {
		if errors.Is(err, pmc.ErrRecalcLockTimeout) || errors.Is(err, errCompanionChanged) {
			return countingRefreshRetryDelay, true
		}
		if database.IsTransientDBError(err) {
			limit = countingRefreshPassingAttempts
		}
	}
	s.Attempts++
	if s.Attempts >= limit {
		return 0, false
	}
	return min(countingRefreshRetryDelay<<(s.Attempts-1), countingRefreshMaxRetryDelay), true
}

type countingRefreshMetadata struct {
	CountingRefresh countingRefreshState `json:"counting_refresh"`
}

// runCountingRefreshJob runs a claimed counting_refresh job. A batch's changes
// are deleted after everything they affect was refreshed, so a job that stops
// half-way repeats the batch; every step brings its result to the current
// state and may run again. A run is bounded like the other short jobs
// (leaseShortRun). See runStreamRecomputeJob for the returned errors.
func (h *Handler) runCountingRefreshJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	fail := func(msg string) error { return h.failUserLeaseJob(ctx, job, workerID, msg) }
	if problem := userLeaseJobProblem(job); problem != "" {
		return fail(problem)
	}
	var meta countingRefreshMetadata
	if err := json.Unmarshal(job.Metadata, &meta); err != nil {
		return fail("invalid metadata")
	}
	state := meta.CountingRefresh
	leaseState := func() database.LeaseState {
		b, _ := json.Marshal(countingRefreshMetadata{CountingRefresh: state})
		return database.LeaseState{Progress: state.Processed, Metadata: b}
	}
	run := h.DB.StartLeaseRun(ctx, job, workerID, ttl, leaseState)
	defer run.Close()
	onErr := func(err error) error { return run.Error(err, silentLeaseJob) }

	if job.Crashed() {
		if job.Item == "" {
			return fail(database.LeaseItemCrashedError())
		}
		run.Lock()
		state.Skipped = append(state.Skipped, job.Item)
		run.Unlock()
		slog.Error("counting_refresh job: step skipped", "job_id", job.ID, "user_id", job.UserID,
			"item", job.Item, "error", database.LeaseItemCrashedError())
	}

	steps := &countingRun{h: h, run: run, job: job, state: &state}
	budget := newLeaseShortRun()
	for !budget.spent() {
		if run.Ctx().Err() != nil {
			return run.Stopped()
		}
		batch, err := h.DB.LoadCountingBatch(run.Ctx(), job.UserID, countingRefreshBatch)
		if err != nil {
			return onErr(err)
		}
		if batch.Changes() == 0 {
			break
		}
		err = steps.refresh(batch)
		if run.Ctx().Err() != nil {
			return run.Stopped()
		}
		if err != nil {
			return onErr(err)
		}
		if failed := steps.failed; len(failed) > 0 {
			run.Lock()
			delay, again := state.retryAfter(failed)
			attempts := state.Attempts
			run.Unlock()
			logAttrs := []any{"job_id", job.ID, "user_id", job.UserID, "changes", batch.Changes(), "attempts", attempts, "error", errors.Join(failed...)}
			if again {
				slog.Warn("counting_refresh job: refresh failed, retrying later", append(logAttrs, "retry_in", delay)...)
				if err := run.Advance(); err != nil {
					return onErr(err)
				}
				return run.RetryLater(delay)
			}
			slog.Error("counting_refresh job: refresh failed permanently, changes dropped", logAttrs...)
		}
		if err := h.DB.FinishCountingBatch(run.Ctx(), batch); err != nil {
			return onErr(err)
		}
		run.Lock()
		state.Processed += int64(batch.Changes())
		state.Attempts, state.Skipped = 0, nil
		run.Unlock()
		budget.items += batch.Changes()
		if err := run.Advance(); err != nil {
			return onErr(err)
		}
	}
	if budget.spent() {
		// Changes may be left: give the slot to the job that waited longest.
		return run.Yield()
	}

	if err := run.Complete(database.LeaseJobCompletion{Metadata: leaseState().Metadata, Notify: silentLeaseJob}); err != nil {
		return err
	}
	h.restartQueuedLeaseJob(ctx, database.JobTypeCountingRefresh, job.UserID, 0,
		h.DB.CountCountingChanges, h.DB.InsertCountingRefreshJob)
	return nil
}

// countingRun refreshes the batches of one run of the job.
type countingRun struct {
	h     *Handler
	run   *database.LeaseRun
	job   *database.LeaseJob
	state *countingRefreshState
	// failed holds the errors of the current batch's steps. A failed step does
	// not hold back the others.
	failed []error
}

// step runs fn as the item in progress, unless the workers' process kept dying
// on it. A panic counts as its failure. err is set when the job cannot go on.
func (c *countingRun) step(item string, fn func() []error) (err error) {
	if slices.Contains(c.state.Skipped, item) {
		return nil
	}
	if _, err := c.run.Begin(item); err != nil {
		return err
	}
	if err := database.RecoverLeaseItem(c.job, item, func() error {
		c.failed = append(c.failed, fn()...)
		return nil
	}); err != nil {
		c.failed = append(c.failed, err)
	}
	return nil
}

// refresh refreshes what the changes of batch affect.
func (c *countingRun) refresh(batch database.CountingBatch) error {
	ctx, userID, db := c.run.Ctx(), c.job.UserID, c.h.DB
	c.failed = nil
	for _, id := range batch.CompanionActivities {
		if err := c.step("companion "+id, func() []error {
			return wrapStep("companion of "+id, c.h.writeActivityMetaCompanion(ctx, userID, id))
		}); err != nil {
			return err
		}
	}
	// An exclusion can change the explored area without changing a single
	// stored line. Invalidate once per batch, even when no rebuild follows.
	if err := db.InvalidateTerraIncognitaCacheErr(ctx, userID); err != nil {
		c.failed = append(c.failed, err)
	}
	stale, err := db.StaleHeatmapActivities(ctx, userID, batch.ActivityIDs)
	if err != nil {
		c.failed = append(c.failed, err)
	}
	for _, id := range stale {
		if err := c.step(id, func() []error {
			return wrapStep("heatmap rows of "+id, db.RebuildActivityHeatmapAtomic(ctx, userID, id))
		}); err != nil {
			return err
		}
	}
	if err := c.step("gear", func() []error {
		return wrapStep("refresh gear usage", db.RefreshCountingGear(ctx, userID, batch))
	}); err != nil {
		return err
	}
	// Both clear the analytics cache, so it is empty even without the other.
	// The step is stored with the job under the name of what it wrote at first.
	if err := c.step("ranks", func() []error {
		return c.h.refreshCrossActivityResults(ctx, userID, batch.SegmentIDs, false)
	}); err != nil {
		return err
	}
	for _, summary := range batch.Summaries {
		if err := c.step("summary "+summary.String(), func() []error {
			return wrapStep("summary of "+summary.String(), db.RefreshCountingSummary(ctx, summary))
		}); err != nil {
			return err
		}
	}
	if batch.CurveDue {
		if err := c.step("curve", func() []error {
			return c.h.refreshCrossActivityResults(ctx, userID, nil, true)
		}); err != nil {
			return err
		}
	}
	if c.h.AnalyticsInvalidator != nil {
		if err := c.h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
			slog.Warn("counting_refresh job: publish analytics invalidation failed", "user_id", userID, "error", err)
		}
	}
	return nil
}

func wrapStep(what string, err error) []error {
	if err == nil {
		return nil
	}
	return []error{fmt.Errorf("%s: %w", what, err)}
}
