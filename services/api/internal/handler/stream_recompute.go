package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// The stream-only recompute: when an effective value of an activity changes,
// the change queues the activity (activity_derived_recompute_queue, in the
// same transaction) and AfterTotalsChange inserts the user's
// stream_recompute lease job. The job recomputes every result derived from
// the stored streams through the effective loaders: stops, climbs and
// intervals, segment efforts and their ranks, detected laps, best efforts
// and running form, TSS and the PMC, aerobic decoupling. It needs no original
// file.
//
// A change of a check input of the governed totals (group membership,
// sport, lifts, device rules) queues a re-check in the same way (the row's
// recheck_totals); the job runs it first (database.RecheckQueuedTotals) and
// recomputes the derived results only when the row asks for them or the
// re-check changed the totals. The re-check records that in its own
// transaction and the recompute never runs lift detection, so the job never
// queues itself again. It checks the totals only when it removes lifts left over
// in an activity without GPS.
//
// A trim, a split or a merge also asks for a rebuild of the track and of what
// follows from it (rebuildTrackResults), including the lifts. That request ends only when
// the whole recompute succeeded, and what the lifts queue does not renew it.

// streamRecomputeBatch is the number of queue rows a job claims at once;
// segment counts, the PMC and the analytics cache are refreshed once per
// batch.
const streamRecomputeBatch = 20

// streamRecomputeBusyDelay is the pause before a job runs again after another
// recalculation of the training load curve held its lock for too long.
const streamRecomputeBusyDelay = time.Minute

// streamRecomputeFaultHook injects errors into the job in tests; nil in
// production. Stage "recheck" runs before a queued re-check of the totals,
// stage "step" before each activity's recompute, stage "rebuilt" after the
// rebuild of its track results.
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

// record counts one finished queue row.
func (c *streamRecomputeCounts) record(failed, dropped, bulk bool) {
	c.Processed++
	if failed {
		c.Failed++
	}
	if dropped {
		c.Dropped++
		if !bulk {
			c.DroppedNonBulk++
		}
	}
}

// runStreamRecomputeJob runs a claimed stream_recompute job: it drains the
// user's queue in batches of streamRecomputeBatch (non-bulk rows first),
// re-checks the totals of each activity that asks for it
// (database.RecheckQueuedTotals), recomputes each activity whose derived
// results are due (recomputeStreamDerived), refreshes segment
// counts, the PMC and the analytics cache once per batch, and records each
// row's outcome. A row that fails is retried by a later run, up to the
// queue's attempt limit; a panic in a row counts as its failure, and a row
// the workers' process died on repeatedly (LeaseJob.Crashed) is dropped.
// The lease is checked before every write; once it is lost the job stops
// and the remaining rows stay queued for the worker that took it over.
//
// A run is bounded (leaseShortRun): once its budget is spent it finishes
// the activities it processed and yields the job, so the short-job slot
// goes to the job that has waited longest, of any user, before this queue
// continues.
//
// Before the queue it calculates the meters of the lift rides that are due
// (database.ClaimLiftMeters), which can add rows to the queue.
//
// It returns database.ErrLeaseLost when another worker took the job over,
// ctx.Err() when ctx ended (the caller releases the lease), and nil once
// the job is completed, failed or yielded, or released for a later retry
// after a transient database failure.
func (h *Handler) runStreamRecomputeJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	db := h.DB
	// A failed job leaves its rows queued; the sweep starts the next one.
	// Notifying each of them would repeat every tick.
	fail := func(msg string) error { return h.failUserLeaseJob(ctx, job, workerID, msg) }
	if problem := userLeaseJobProblem(job); problem != "" {
		return fail(problem)
	}

	cursor := job.Cursor
	counts := streamRecomputeCountsFromMetadata(job.Metadata)
	metadata := func() []byte {
		c := counts
		b, _ := json.Marshal(streamRecomputeMetadata{StreamRecompute: &c})
		return b
	}
	run := db.StartLeaseRun(ctx, job, workerID, ttl, func() database.LeaseState {
		return database.LeaseState{Cursor: cursor, Progress: counts.Processed, Metadata: metadata()}
	})
	defer run.Close()
	runCtx := run.Ctx()
	onErr := func(err error) error { return run.Error(err, silentLeaseJob) }
	record := func(activityID string, failed, dropped, bulk bool) {
		run.Lock()
		cursor = activityID
		counts.record(failed, dropped, bulk)
		run.Unlock()
	}

	if job.Crashed() {
		if job.Item == "" {
			// The process ended outside a row (a batch's shared refresh);
			// the sweep starts the next job.
			return fail(database.LeaseItemCrashedError())
		}
		found, dropped, bulk, err := db.DropDerivedRecompute(runCtx, job.UserID, job.Item, database.LeaseItemCrashedError())
		if err != nil {
			return onErr(err)
		}
		record(job.Item, found, dropped, bulk)
		if err := run.Advance(); err != nil {
			return onErr(err)
		}
	}

	budget := newLeaseShortRun()
	for !budget.spent() {
		activityID, err := db.ClaimLiftMeters(runCtx, job.UserID)
		if err != nil {
			return onErr(err)
		}
		if activityID == "" {
			break
		}
		if _, err := run.Begin(activityID); err != nil {
			return onErr(err)
		}
		err = database.RecoverLeaseItem(job, activityID, func() error {
			return db.RecomputeLiftMeters(runCtx, job.UserID, activityID)
		})
		budget.items++
		if runCtx.Err() != nil {
			return run.Stopped()
		}
		if err != nil {
			// The claim makes it due again later.
			slog.Warn("stream_recompute job: lift meters failed",
				"job_id", job.ID, "user_id", job.UserID, "activity_id", activityID, "error", err)
		}
		if err := run.Advance(); err != nil {
			return onErr(err)
		}
	}
	// failedHere: rows that failed in this run (not claimed again by it);
	// keptFailures: those of them still queued.
	var failedHere []string
	keptFailures := 0
	for !budget.spent() {
		if runCtx.Err() != nil {
			return run.Stopped()
		}
		items, err := db.ClaimDerivedRecompute(runCtx, job.UserID, streamRecomputeBatch, failedHere)
		if err != nil {
			return onErr(err)
		}
		if len(items) == 0 {
			break
		}

		segments := map[string]struct{}{}
		curve := false
		errs := make([]error, len(items))
		for i, it := range items {
			if i > 0 && budget.spent() {
				// The rest stays queued for the next run.
				items, errs = items[:i], errs[:i]
				break
			}
			// Lease check before the step's writes.
			if _, err := run.Begin(it.ActivityID); err != nil {
				return onErr(err)
			}
			var res streamDerivedResult
			errs[i] = database.RecoverLeaseItem(job, it.ActivityID, func() error {
				var err error
				res, err = h.streamRecomputeItem(runCtx, job.UserID, it)
				return err
			})
			budget.items++
			if runCtx.Err() != nil {
				return run.Stopped()
			}
			for _, s := range res.SegmentIDs {
				segments[s] = struct{}{}
			}
			curve = curve || res.Curve
			if errors.Is(errs[i], pmc.ErrRecalcLockTimeout) {
				// The next activities would wait for the same lock.
				items, errs = items[:i+1], errs[:i+1]
				break
			}
		}

		if err := run.Advance(); err != nil {
			return onErr(err)
		}
		if err := errors.Join(h.refreshCrossActivityResults(runCtx, job.UserID, slices.Sorted(maps.Keys(segments)), curve)...); err != nil {
			if runCtx.Err() != nil {
				return run.Stopped()
			}
			// The batch's shared results may be stale: its rows run again.
			for i := range errs {
				errs[i] = cmp.Or(errs[i], err)
			}
		}

		if err := run.Advance(); err != nil {
			return onErr(err)
		}
		curveBusy := false
		for i, it := range items {
			errText, counts := recomputeOutcome(errs[i])
			if !counts {
				curveBusy = true
				continue
			}
			if errText != "" {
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
			record(it.ActivityID, errText != "", dropped, it.Bulk)
		}
		if err := run.Advance(); err != nil {
			return onErr(err)
		}
		if curveBusy {
			slog.Warn("stream_recompute job: training load curve is busy, retrying later",
				"job_id", job.ID, "user_id", job.UserID, "retry_in", streamRecomputeBusyDelay)
			return run.RetryLater(streamRecomputeBusyDelay)
		}
	}
	if budget.spent() {
		// Rows may be left: give the slot to the job that waited longest.
		return run.Yield()
	}

	run.Lock()
	c, meta := counts, metadata()
	run.Unlock()
	completion := database.LeaseJobCompletion{
		Metadata: meta,
		// A recompute after a change is silent; rows given up notify
		// unless only batch runs had queued them.
		Notify: database.CompleteJobOptions{
			SuppressSuccessNotification: true,
			SuppressFailureNotification: c.DroppedNonBulk == 0,
		},
	}
	if c.Dropped > 0 {
		completion.Failed = true
		completion.Error = fmt.Sprintf("%d activities could not be recomputed", c.Dropped)
	}
	if err := run.Complete(completion); err != nil {
		return err
	}

	h.restartQueuedLeaseJob(ctx, database.JobTypeStreamRecompute, job.UserID, keptFailures,
		db.CountDerivedRecompute, db.InsertStreamRecomputeJob)
	return nil
}

// recomputeOutcome returns the error text to record for a computed queue row,
// empty for success. counts is false if the row keeps its attempts, because only
// another recalculation of the training load curve was still running. That is no
// fault of the activity.
func recomputeOutcome(err error) (errText string, counts bool) {
	switch {
	case err == nil:
		return "", true
	case errors.Is(err, pmc.ErrRecalcLockTimeout):
		return "", false
	}
	return publicerr.Text(err), true
}

// streamRecomputeItem runs one claimed queue row: the queued re-check of
// the totals first, then the derived recompute when the row asks for it or
// the re-check changed the totals.
func (h *Handler) streamRecomputeItem(ctx context.Context, userID string, it database.DerivedRecomputeItem) (streamDerivedResult, error) {
	derive := it.RecomputeDerived
	if it.RecheckTotals {
		err := streamRecomputeFault("recheck", it.ActivityID)
		if err == nil {
			derive, err = h.DB.RecheckQueuedTotals(ctx, it)
		}
		if err != nil {
			return streamDerivedResult{}, err
		}
	}
	if !derive {
		return streamDerivedResult{}, nil
	}
	return h.recomputeStreamDerived(ctx, it, userID)
}

// wakeLeaseJobs wakes this process's lease runner when it runs.
func (h *Handler) wakeLeaseJobs() {
	if r := leaseRunner; r != nil {
		r.wake()
	}
}

// restartQueuedLeaseJob runs after a queue-draining lease job of jobType
// completed: a row queued after the job's last claim found the job still
// running and inserted none, so a non-empty queue (count) starts the
// user's next job (insert). keptFailures rows failed in the completed run
// and wait for the next tick; newer rows wake the runner. A failure is
// logged only: the sweep restores the job.
func (h *Handler) restartQueuedLeaseJob(ctx context.Context, jobType, userID string, keptFailures int,
	count func(context.Context, string) (int64, error), insert func(context.Context, string) (bool, error)) {
	bg := context.WithoutCancel(ctx)
	n, err := count(bg, userID)
	if err != nil {
		slog.Warn(jobType+" job: queue re-check failed; the sweep restores the job", "user_id", userID, "error", err)
		return
	}
	if n == 0 {
		return
	}
	started, err := insert(bg, userID)
	if err != nil {
		slog.Warn(jobType+" job: re-enqueue failed; the sweep restores the job", "user_id", userID, "error", err)
		return
	}
	if started && n > int64(keptFailures) {
		h.wakeLeaseJobs()
	}
}

// refreshCrossActivityResults refreshes the stored results that span
// activities: the counts of the segments, the training load curve (with curve)
// and the analytics cache. A failed one does not hold back the others.
func (h *Handler) refreshCrossActivityResults(ctx context.Context, userID string, segmentIDs []string, curve bool) []error {
	var errs []error
	for _, id := range segmentIDs {
		if err := h.DB.UpdateSegmentCounts(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("segment counts %s: %w", id, err))
		}
	}
	if h.PMC != nil && curve {
		if err := h.PMC.RecalculatePMC(ctx, userID, time.Time{}); err != nil {
			errs = append(errs, fmt.Errorf("recalculate PMC: %w", err))
		}
	}
	if err := h.DB.InvalidateAnalyticsCache(ctx, userID); err != nil {
		errs = append(errs, fmt.Errorf("invalidate analytics cache: %w", err))
	}
	if len(errs) > 1 {
		// A busy curve alone is no failure (recomputeOutcome), but must not hide one.
		errs = slices.DeleteFunc(errs, func(err error) bool { return errors.Is(err, pmc.ErrRecalcLockTimeout) })
	}
	return errs
}

// streamDerivedResult is what a batch needs from one recomputed activity.
type streamDerivedResult struct {
	// SegmentIDs had active efforts of the activity before the recompute.
	SegmentIDs []string
	// Curve: the training load curve is due, because the activity's load
	// counts for its day.
	Curve bool
	// Load: the training load was computed and stored.
	Load bool
}

// recomputePointTotals derives from the stored streams what the activity itself
// stores: the aerobic decoupling, the power totals and their ratios. The totals
// of the device stay if they describe the points. They do not for a trimmed or
// split recording and for one with a second power channel, whose laps are also
// derived. Without a stream the values stay, except for the ratios of a merged
// activity, whose totals can come from several recordings. The caller holds the
// activity's post-process lock.
func (h *Handler) recomputePointTotals(ctx context.Context, act *model.Activity) error {
	shown, meta, err := h.DB.GetEffectiveStreamPoints(ctx, act.ID)
	if err != nil {
		return err
	}
	if len(shown) == 0 {
		return h.recomputeStoredPowerRatios(ctx, act, meta.Sources.Merged)
	}
	edited, err := h.hasEditWindow(ctx, act)
	if err != nil {
		return err
	}
	fields := map[string]any{"aerobic_decoupling": enrichment.AerobicDecoupling(shown)}
	avg, normalized := act.AvgPowerW, derefFloat(act.NormalizedPowerW)
	if edited || activityutil.HasDeveloperPower(shown) {
		// The points outside the window matter as well: they show whether there
		// was a power meter (editor.Window.FillPower), and the laps cover them.
		recording, err := h.DB.GetStreamPoints(ctx, act.ID)
		if err != nil {
			return err
		}
		window := editor.Window{From: &shown[0].Time, To: &shown[len(shown)-1].Time}
		window.FillPower(recording, meta.Sources.RecordingKind)
		secondChannel := activityutil.HasDeveloperPower(recording)
		if totals, ok := pmc.PowerTotalsOf(window.Filter(recording)); ok {
			avg, normalized = &totals.AvgW, totals.NormalizedW
			fields["avg_power_w"], fields["max_power_w"], fields["normalized_power_w"] = totals.AvgW, totals.MaxW, nilIfZero(normalized)
			if meta.Sources.Merged { // imports store no minimum
				fields["min_power_w"] = nilIfZero(totals.MinW)
			}
		}
		if secondChannel {
			if err := h.storeLapPower(ctx, act.ID, recording); err != nil {
				return err
			}
		}
	}
	if avg != nil || meta.Sources.Merged {
		fields["variability_index"], fields["efficiency_factor"] = nil, nil
		maps.Copy(fields, enrichment.PowerRatioFields(derefFloat(avg), normalized, derefFloat(act.AvgHeartRate)))
	}
	return h.DB.UpdateEnrichmentFields(ctx, act.ID, fields)
}

// recomputeStoredPowerRatios renews the ratios of the stored power totals of a
// merged activity without points. Those of any other activity stay.
func (h *Handler) recomputeStoredPowerRatios(ctx context.Context, act *model.Activity, merged bool) error {
	if !merged {
		return nil
	}
	fields := map[string]any{"variability_index": nil, "efficiency_factor": nil}
	maps.Copy(fields, enrichment.PowerRatioFields(derefFloat(act.AvgPowerW), derefFloat(act.NormalizedPowerW), derefFloat(act.AvgHeartRate)))
	return h.DB.UpdateEnrichmentFields(ctx, act.ID, fields)
}

// hasEditWindow reports whether the activity was trimmed or split. An entry that
// cannot be read does not keep the other values from being recalculated; a
// recompute from the file reports it (keepStoredEditWindow).
func (h *Handler) hasEditWindow(ctx context.Context, act *model.Activity) (bool, error) {
	_, edited, err := database.ActivityEditWindow(ctx, h.DB.Pool, act.ID, act.UserID)
	if errors.Is(err, editor.ErrInvalidEditWindow) {
		slog.Warn("stream recompute: trim or split not readable", "activity_id", act.ID, "error", err)
		return false, nil
	}
	return edited, err
}

// storeLapPower derives the power of the laps from recording, the whole stored
// recording with filled power: trims and splits keep all laps.
func (h *Handler) storeLapPower(ctx context.Context, activityID string, recording []model.StreamPoint) error {
	return h.DB.UpdateLapPower(ctx, activityID, func(start, end time.Time) (avg, highest, normalized *int) {
		lap := pmc.LapPower(recording, start, end)
		return positiveWatts(lap.AvgW), positiveWatts(float64(lap.MaxW)), positiveWatts(lap.NormalizedW)
	})
}

// recomputeStreamDerived recomputes the results derived from an activity's
// stored streams through the effective loaders, under the activity's
// post-process lock. It loads no file, so it works without a stored
// original. A deleted activity and one of another user need nothing, a
// multisport parent only what it lacks from its legs and its own training load.
// Only an item with RebuildTrackAt first rebuilds the track and what follows
// from it, including the lifts (rebuildTrackResults); any other never runs lift
// detection and checks the governed totals only after removing lifts left over
// in an activity without GPS.
func (h *Handler) recomputeStreamDerived(ctx context.Context, it database.DerivedRecomputeItem, userID string) (streamDerivedResult, error) {
	var res streamDerivedResult
	activityID := it.ActivityID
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
	res, err = h.recomputeStreamDerivedLocked(ctx, it, userID)
	if err == nil && it.RebuildTrackAt != nil {
		// Under the lock: without map data a recompute that still finds the
		// request takes the new results for those of the earlier course and
		// removes them.
		err = h.DB.FinishTrackRebuild(ctx, it)
	}
	return res, err
}

// recomputeStreamDerivedLocked lets a caller keep the post-process lock across
// related changes to the activity and its derived results.
func (h *Handler) recomputeStreamDerivedLocked(ctx context.Context, it database.DerivedRecomputeItem, userID string) (streamDerivedResult, error) {
	var res streamDerivedResult
	activityID := it.ActivityID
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
		return res, h.recomputeParent(ctx, activityID, userID)
	}

	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil || info == nil || info.UserID != userID {
		return res, err
	}
	if act.ImportPendingHash != nil || info.TotalsUnavailable {
		return res, fmt.Errorf("stream recompute inputs pending")
	}
	mapData, err := h.hasMapData(ctx)
	if err != nil {
		return res, err
	}
	var errs []error
	if it.RebuildTrackAt != nil {
		var err error
		act, res.SegmentIDs, err = h.rebuildTrackResults(ctx, it, userID, mapData)
		if act == nil {
			return res, err
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("rebuild of the track results: %w", err))
		}
		if err := streamRecomputeFault("rebuilt", activityID); err != nil {
			return res, err
		}
	}
	segments, moduleErrs, err := h.recomputeFromPoints(ctx, act, it.Bulk, mapData)
	if err != nil {
		return res, err
	}
	res.SegmentIDs = append(res.SegmentIDs, segments...)
	errs = append(errs, moduleErrs...)

	errs = append(errs, h.recomputePointSummaries(ctx, act, &res)...)
	return res, errors.Join(errs...)
}

// Refresh the summaries even if one of the point detectors failed. Report
// each failure so the caller can retry the whole recording.
func (h *Handler) recomputePointSummaries(ctx context.Context, act *model.Activity, res *streamDerivedResult) []error {
	userID, activityID := act.UserID, act.ID
	var errs []error
	if err := h.recomputePointTotals(ctx, act); err != nil {
		errs = append(errs, fmt.Errorf("totals of the points: %w", err))
	}
	if err := h.recomputeBestEffortsAndRunningForm(ctx, userID, activityID, act.SportType, true, true); err != nil {
		errs = append(errs, err)
	}
	if h.PMC != nil {
		if err := h.PMC.ComputeStoredTSS(ctx, userID, activityID); err != nil {
			errs = append(errs, fmt.Errorf("training load: %w", err))
		} else {
			res.Load = true
		}
	}
	res.Curve = true
	return errs
}

// recomputeFromPoints detects climbs, stops, intervals, segment efforts and laps
// again. It returns the segments the activity had efforts on and the errors of
// single results; err means that nothing was recomputed. Without map data the
// stops stay as they are.
func (h *Handler) recomputeFromPoints(ctx context.Context, act *model.Activity, bulk, mapData bool) (segmentIDs []string, moduleErrs []error, err error) {
	activityID, userID := act.ID, act.UserID
	// The load is not marked: the stored one goes on counting until the new
	// one replaces it, also if no attempt succeeds. After a change of the
	// values it is closer to the truth than a day without load.
	pending := []string{"segments", "laps"}
	if mapData || !act.HasGPS { // without GPS they are settled
		pending = append(pending, "stops")
	}
	if act.HasGPS {
		pending = append(pending, "ascents", "intervals")
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, pending...); err != nil {
		return nil, nil, err
	}
	userSettings, err := h.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		return nil, nil, fmt.Errorf("load enrichment settings: %w", err)
	}
	streamSettings := enrichment.AllStreamEnabled()
	if userSettings != nil {
		streamSettings = enrichment.StreamSettingsFromModel(userSettings)
	}
	if !act.HasGPS {
		// A detection that does not run must not block a source for good.
		if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, streamSettings.PointSources(act.SportType)...); err != nil {
			return nil, nil, err
		}
	}
	// Lifts are a check input, not a derived result: running them
	// would re-evaluate the totals and could queue this recompute again.
	// Only a rebuild of the track runs them, once.
	streamSettings.EnableLiftDetection = false
	streamSettings.EnableStopDetection = streamSettings.EnableStopDetection && mapData
	// Lifts left over in an activity without GPS are removed. What follows from
	// the totals is recomputed below.
	streamSettings.DerivedFollows = true
	streamSettings.Bulk = bulk
	streamSettings.PublishRuleSources = true
	streamSettings.FailOnModuleError = true
	streamSettings.SkipGearRefresh = true
	streamSettings.ForceDisableOSMSnap = !mapData
	// Without GPS the enrichment already removes the efforts.
	segmentIDs, err = h.DB.GetAffectedSegmentIDs(ctx, activityID, false)
	if err != nil {
		moduleErrs = append(moduleErrs, err)
	}
	if err := enrichment.RunStreamEnrichment(ctx, h.DB, userID, activityID, streamSettings); err != nil {
		moduleErrs = append(moduleErrs, fmt.Errorf("stream enrichment: %w", err))
	}
	if err := MatchActivitySegments(ctx, h.DB, activityID, userID); err != nil {
		moduleErrs = append(moduleErrs, err)
	}
	if err := DetectAndStoreLaps(ctx, h.DB, activityID, userID); err != nil {
		moduleErrs = append(moduleErrs, err)
	}
	return segmentIDs, moduleErrs, nil
}

// recomputeParent gives a multisport parent the values and the time zone it
// lacks from its legs, and renews its training load. An import computes no load,
// so only a parent that has one gets a new one. The training load curve is not
// due: it counts the load of the legs, on their own days.
// The caller holds the activity's post-process lock.
func (h *Handler) recomputeParent(ctx context.Context, activityID, userID string) error {
	if err := h.DB.CompleteParentMetrics(ctx, activityID); err != nil {
		return fmt.Errorf("complete parent metrics: %w", err)
	}
	loaded, err := h.DB.HasTrainingLoad(ctx, userID, activityID)
	if err != nil || !loaded || h.PMC == nil {
		return err
	}
	if err := h.PMC.ComputeStoredTSS(ctx, userID, activityID); err != nil {
		return fmt.Errorf("training load: %w", err)
	}
	return nil
}
