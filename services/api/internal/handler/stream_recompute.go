package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
)

// The stream-only recompute: when an effective value of an activity changes,
// the change queues the activity (activity_derived_recompute_queue, in the
// same transaction) and AfterTotalsChange inserts the user's
// stream_recompute lease job. The job recomputes every result derived from
// the stored streams through the effective loaders: stops, climbs and
// intervals, segment efforts and their ranks, detected laps, best efforts
// and running form, TSS and the PMC. It needs no original file.
//
// A change of a check input of the governed totals (group membership,
// sport, lifts, device rules) queues a re-check in the same way (the row's
// recheck_totals); the job runs it first (database.RecheckQueuedTotals) and
// recomputes the derived results only when the row asks for them or the
// re-check changed the totals. The re-check records that in its own
// transaction and the recompute never writes the governed totals or runs
// lift detection, so the job never queues itself again.

// streamRecomputeBatch is the number of queue rows a job claims at once;
// segment ranks, the PMC and the analytics cache are refreshed once per
// batch.
const streamRecomputeBatch = 20

// streamRecomputeFaultHook injects errors into the job in tests; nil in
// production. Stage "recheck" runs before a queued re-check of the totals,
// stage "step" before each activity's recompute.
var streamRecomputeFaultHook func(stage, activityID string) error

func streamRecomputeFault(stage, activityID string) error {
	if streamRecomputeFaultHook == nil {
		return nil
	}
	return streamRecomputeFaultHook(stage, activityID)
}

// streamRecomputeCounts is the job's metadata under "stream_recompute".
type streamRecomputeCounts struct {
	// Processed counts the finished queue rows (successes and failures).
	Processed int64 `json:"processed"`
	// Failed counts the failed attempts.
	Failed int64 `json:"failed"`
	// Dropped counts the rows given up after their last attempt;
	// DroppedNonBulk those of them that a single change had queued.
	Dropped        int64 `json:"dropped"`
	DroppedNonBulk int64 `json:"dropped_non_bulk"`
}

type streamRecomputeMetadata struct {
	StreamRecompute *streamRecomputeCounts `json:"stream_recompute"`
}

func streamRecomputeCountsFromMetadata(meta []byte) streamRecomputeCounts {
	var m streamRecomputeMetadata
	if len(meta) == 0 || json.Unmarshal(meta, &m) != nil || m.StreamRecompute == nil {
		return streamRecomputeCounts{}
	}
	return *m.StreamRecompute
}

// streamRecomputeLease holds the job's progress and renews its lease. The
// job loop and the heartbeat share it; mu serialises the renewals.
type streamRecomputeLease struct {
	db       *database.DB
	job      *database.LeaseJob
	workerID string
	ttl      time.Duration

	mu       sync.Mutex
	cursor   string
	counts   streamRecomputeCounts
	retries  *int
	lastSeen time.Time
}

func (l *streamRecomputeLease) metadataLocked() []byte {
	c := l.counts
	b, _ := json.Marshal(streamRecomputeMetadata{StreamRecompute: &c})
	return b
}

// advance stores cursor, progress and counts and renews the lease;
// database.ErrLeaseLost when another worker holds the job now.
func (l *streamRecomputeLease) advance(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.db.AdvanceLeaseJobMetadata(ctx, l.job.ID, l.workerID, l.cursor, l.counts.Processed, l.metadataLocked(), l.ttl)
	if err == nil {
		*l.retries = 0
		l.lastSeen = time.Now()
	}
	return err
}

// record counts one finished queue row.
func (l *streamRecomputeLease) record(activityID string, failed, dropped, bulk bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cursor = activityID
	l.counts.Processed++
	if failed {
		l.counts.Failed++
	}
	if dropped {
		l.counts.Dropped++
		if !bulk {
			l.counts.DroppedNonBulk++
		}
	}
}

func (l *streamRecomputeLease) snapshot() (streamRecomputeCounts, []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts, l.metadataLocked()
}

// heartbeat renews the lease every third of its length while a long step
// runs; it cancels the run when the lease is lost.
func (l *streamRecomputeLease) heartbeat(ctx context.Context, cancel context.CancelCauseFunc) {
	t := time.NewTicker(max(l.ttl/3, time.Second))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		l.mu.Lock()
		due := time.Since(l.lastSeen) >= l.ttl/3
		l.mu.Unlock()
		if !due {
			continue
		}
		if err := l.advance(ctx); err != nil {
			if errors.Is(err, database.ErrLeaseLost) {
				cancel(database.ErrLeaseLost)
				return
			}
			if ctx.Err() == nil {
				slog.Warn("stream_recompute job: lease renewal failed", "job_id", l.job.ID, "error", err)
			}
		}
	}
}

// runStreamRecomputeJob runs a claimed stream_recompute job: it drains the
// user's queue in batches of streamRecomputeBatch (non-bulk rows first),
// re-checks the totals of each activity that asks for it
// (database.RecheckQueuedTotals), recomputes each activity whose derived
// results are due (recomputeStreamDerived), refreshes segment
// ranks, the PMC and the analytics cache once per batch, and records each
// row's outcome. A row that fails is retried by the next run, up to the
// queue's attempt limit. The lease is checked before every write; once it
// is lost the job stops and the remaining rows stay queued for the worker
// that took it over.
//
// It returns database.ErrLeaseLost when another worker took the job over,
// ctx.Err() when ctx ended (the caller releases the lease), and nil once
// the job is completed or failed, or released for a later retry after a
// transient database failure.
func (h *Handler) runStreamRecomputeJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	db := h.DB
	// A failed job leaves its rows queued; the sweep starts the next one.
	// Notifying each of them would repeat every tick.
	silentFail := database.CompleteJobOptions{SuppressSuccessNotification: true, SuppressFailureNotification: true}
	fail := func(msg string) error {
		slog.Error("stream_recompute job failed", "job_id", job.ID, "user_id", job.UserID, "error", msg)
		return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, database.LeaseJobCompletion{Failed: true, Error: msg, Notify: silentFail})
	}
	var params database.StreamRecomputeJobParams
	if err := json.Unmarshal(job.Params, &params); err != nil {
		return fail("invalid params")
	}
	if params.UserID != "" && params.UserID != job.UserID {
		return fail("params user does not match the job user")
	}
	if _, err := uuid.Parse(job.UserID); err != nil {
		return fail("invalid user")
	}

	retries := database.LeaseJobRetries(job.Metadata)
	lease := &streamRecomputeLease{
		db: db, job: job, workerID: workerID, ttl: ttl,
		cursor:   job.Cursor,
		counts:   streamRecomputeCountsFromMetadata(job.Metadata),
		retries:  &retries,
		lastSeen: time.Now(),
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	var hb sync.WaitGroup
	hb.Go(func() { lease.heartbeat(runCtx, cancel) })
	defer func() {
		cancel(nil)
		hb.Wait()
	}()

	// stop maps an ended run: a lost lease or the caller's ctx.
	stop := func() error {
		if errors.Is(context.Cause(runCtx), database.ErrLeaseLost) {
			return database.ErrLeaseLost
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return runCtx.Err()
	}
	onErr := func(err error) error {
		if runCtx.Err() != nil {
			return stop()
		}
		lease.mu.Lock()
		defer lease.mu.Unlock()
		return db.LeaseJobLoopError(ctx, job, workerID, &retries, err, silentFail)
	}

	// failedHere: rows that failed in this run (not claimed again by it);
	// keptFailures: those of them still queued.
	var failedHere []string
	keptFailures := 0
	for {
		if runCtx.Err() != nil {
			return stop()
		}
		items, err := db.ClaimDerivedRecompute(runCtx, job.UserID, streamRecomputeBatch, failedHere)
		if err != nil {
			return onErr(err)
		}
		if len(items) == 0 {
			break
		}

		segments := map[string]struct{}{}
		var earliest time.Time
		errs := make([]error, len(items))
		for i, it := range items {
			// Lease check before the step's writes.
			if err := lease.advance(runCtx); err != nil {
				return onErr(err)
			}
			derive := it.RecomputeDerived
			if it.RecheckTotals {
				err := streamRecomputeFault("recheck", it.ActivityID)
				if err == nil {
					derive, err = db.RecheckQueuedTotals(runCtx, it)
				}
				if runCtx.Err() != nil {
					return stop()
				}
				if err != nil {
					errs[i] = err
					continue
				}
			}
			if !derive {
				continue
			}
			res, err := h.recomputeStreamDerived(runCtx, it.ActivityID, job.UserID)
			if runCtx.Err() != nil {
				return stop()
			}
			errs[i] = err
			for _, s := range res.SegmentIDs {
				segments[s] = struct{}{}
			}
			if !res.StartedAt.IsZero() && (earliest.IsZero() || res.StartedAt.Before(earliest)) {
				earliest = res.StartedAt
			}
		}

		if err := lease.advance(runCtx); err != nil {
			return onErr(err)
		}
		if err := h.finishStreamRecomputeBatch(runCtx, job.UserID, segments, earliest); err != nil {
			if runCtx.Err() != nil {
				return stop()
			}
			// The batch's shared results may be stale: its rows run again.
			for i := range errs {
				if errs[i] == nil {
					errs[i] = err
				}
			}
		}

		if err := lease.advance(runCtx); err != nil {
			return onErr(err)
		}
		for i, it := range items {
			errText := ""
			if errs[i] != nil {
				errText = errs[i].Error()
				failedHere = append(failedHere, it.ActivityID)
				slog.Warn("stream_recompute job: activity failed",
					"job_id", job.ID, "user_id", job.UserID, "activity_id", it.ActivityID,
					"attempt", it.Attempts+1, "error", errs[i])
			}
			dropped, err := db.FinishDerivedRecompute(runCtx, it, errText)
			if err != nil {
				return onErr(err)
			}
			if errText != "" && !dropped {
				keptFailures++
			}
			lease.record(it.ActivityID, errText != "", dropped, it.Bulk)
		}
		if err := lease.advance(runCtx); err != nil {
			return onErr(err)
		}
	}

	counts, meta := lease.snapshot()
	completion := database.LeaseJobCompletion{
		Metadata: meta,
		// A recompute after a change is silent; rows given up notify
		// unless only batch runs had queued them.
		Notify: database.CompleteJobOptions{
			SuppressSuccessNotification: true,
			SuppressFailureNotification: counts.DroppedNonBulk == 0,
		},
	}
	if counts.Dropped > 0 {
		completion.Failed = true
		completion.Error = fmt.Sprintf("%d activities could not be recomputed", counts.Dropped)
	}
	bg := context.WithoutCancel(ctx)
	if err := db.CompleteLeaseJob(bg, job.ID, workerID, completion); err != nil {
		return err
	}

	// A row queued after the last claim found this job still running and
	// inserted none: start the next job (Ruling R45). Rows that failed in
	// this run wait for the next tick; newer rows wake the runner.
	n, err := db.CountDerivedRecompute(bg, job.UserID)
	if err != nil {
		slog.Warn("stream_recompute job: queue re-check failed; the sweep restores the job", "user_id", job.UserID, "error", err)
		return nil
	}
	if n == 0 {
		return nil
	}
	started, err := db.InsertStreamRecomputeJob(bg, job.UserID)
	if err != nil {
		slog.Warn("stream_recompute job: re-enqueue failed; the sweep restores the job", "user_id", job.UserID, "error", err)
		return nil
	}
	if started && n > int64(keptFailures) {
		h.wakeLeaseJobs()
	}
	return nil
}

// wakeLeaseJobs wakes this process's lease runner when it runs.
func (h *Handler) wakeLeaseJobs() {
	if r := leaseRunner; r != nil {
		r.wake()
	}
}

// finishStreamRecomputeBatch refreshes what spans the activities of a batch:
// the ranks of the segments that had efforts of them, the PMC from the
// earliest start on and the analytics cache.
func (h *Handler) finishStreamRecomputeBatch(ctx context.Context, userID string, segments map[string]struct{}, earliest time.Time) error {
	var errs []error
	ids := make([]string, 0, len(segments))
	for id := range segments {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if err := h.DB.UpdateSegmentEffortRanks(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("segment ranks %s: %w", id, err))
		}
	}
	if h.PMC != nil && !earliest.IsZero() {
		if err := h.PMC.RecalculatePMC(ctx, userID, earliest); err != nil {
			errs = append(errs, fmt.Errorf("recalculate PMC: %w", err))
		}
	}
	if err := h.DB.InvalidateAnalyticsCache(ctx, userID); err != nil {
		errs = append(errs, fmt.Errorf("invalidate analytics cache: %w", err))
	}
	return errors.Join(errs...)
}

// streamDerivedResult is what a batch needs from one recomputed activity.
type streamDerivedResult struct {
	// SegmentIDs had active efforts of the activity before the recompute.
	SegmentIDs []string
	// StartedAt is the activity's start (zero when nothing was recomputed).
	StartedAt time.Time
}

// recomputeStreamDerived recomputes the results derived from an activity's
// stored streams through the effective loaders, under the activity's
// post-process lock. It loads no file, so it works without a stored
// original. A deleted activity, one of another user and a multisport
// parent need nothing. It never writes the governed totals and never runs
// lift detection.
func (h *Handler) recomputeStreamDerived(ctx context.Context, activityID, userID string) (streamDerivedResult, error) {
	var res streamDerivedResult
	if err := streamRecomputeFault("step", activityID); err != nil {
		return res, err
	}
	// The lock first: a delete or reprocess holding it finishes before the
	// activity is read.
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		return res, err
	}
	defer unlock()

	act, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		return res, fmt.Errorf("load activity: %w", err)
	}
	if act == nil || act.UserID != userID {
		return res, nil
	}
	parent, err := h.DB.IsMultisportParent(ctx, activityID)
	if err != nil {
		return res, err
	}
	if parent {
		return res, nil
	}

	var errs []error
	if act.HasGPS {
		userSettings, err := h.DB.GetEnrichmentSettings(ctx, userID)
		if err != nil {
			return res, fmt.Errorf("load enrichment settings: %w", err)
		}
		streamSettings := enrichment.AllStreamEnabled()
		if userSettings != nil {
			streamSettings = enrichment.StreamSettingsFromModel(userSettings)
		}
		// Lifts are a check input, not a derived result: running them
		// would re-evaluate the totals and could queue this recompute again.
		streamSettings.EnableLiftDetection = false
		streamSettings.SkipGearRefresh = true
		streamSettings.ForceDisableOSMSnap = h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyOSMLiftSnap) != ""
		if err := enrichment.RunStreamEnrichment(ctx, h.DB, userID, activityID, streamSettings); err != nil {
			errs = append(errs, fmt.Errorf("stream enrichment: %w", err))
		}

		affected, err := h.DB.GetAffectedSegmentIDs(ctx, activityID)
		if err != nil {
			errs = append(errs, err)
		}
		res.SegmentIDs = affected
		sportType, subType := segmentMatchSportTupleForReprocess(nil, act)
		MatchActivitySegments(ctx, h.DB, activityID, userID, sportType, subType, act.GearID, act.StartedAt)
		if err := DetectAndStoreLaps(ctx, h.DB, activityID, userID); err != nil {
			errs = append(errs, err)
		}
	}

	if err := h.recomputeBestEffortsAndRunningForm(ctx, activityID, act.SportType, true, true); err != nil {
		errs = append(errs, err)
	}
	if _, err := h.recomputeActivityTSS(ctx, userID, activityID); err != nil {
		errs = append(errs, fmt.Errorf("training load: %w", err))
	}
	res.StartedAt = act.StartedAt
	return res, errors.Join(errs...)
}
