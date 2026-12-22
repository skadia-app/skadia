package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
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
// transaction and the recompute never writes the governed totals or runs
// lift detection, so the job never queues itself again.

// streamRecomputeBatch is the number of queue rows a job claims at once;
// segment ranks, the PMC and the analytics cache are refreshed once per
// batch.
const streamRecomputeBatch = 20

// streamRecomputeBusyDelay is the pause before a job runs again after another
// recalculation of the training load curve held its lock for too long.
const streamRecomputeBusyDelay = time.Minute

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
// ranks, the PMC and the analytics cache once per batch, and records each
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
// It returns database.ErrLeaseLost when another worker took the job over,
// ctx.Err() when ctx ended (the caller releases the lease), and nil once
// the job is completed, failed or yielded, or released for a later retry
// after a transient database failure.
func (h *Handler) runStreamRecomputeJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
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
	onErr := func(err error) error { return run.Error(err, silentFail) }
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
		found, bulk, err := db.DropDerivedRecompute(runCtx, job.UserID, job.Item, database.LeaseItemCrashedError())
		if err != nil {
			return onErr(err)
		}
		record(job.Item, found, found, bulk)
		if err := run.Advance(); err != nil {
			return onErr(err)
		}
	}

	budget := newLeaseShortRun()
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
		var earliest time.Time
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
			if !res.StartedAt.IsZero() && (earliest.IsZero() || res.StartedAt.Before(earliest)) {
				earliest = res.StartedAt
			}
			if errors.Is(errs[i], pmc.ErrRecalcLockTimeout) {
				// The next activities would wait for the same lock.
				items, errs = items[:i+1], errs[:i+1]
				break
			}
		}

		if err := run.Advance(); err != nil {
			return onErr(err)
		}
		if err := h.finishStreamRecomputeBatch(runCtx, job.UserID, segments, earliest); err != nil {
			if runCtx.Err() != nil {
				return run.Stopped()
			}
			// The batch's shared results may be stale: its rows run again.
			for i := range errs {
				if errs[i] == nil {
					errs[i] = err
				}
			}
		}

		if err := run.Advance(); err != nil {
			return onErr(err)
		}
		curveBusy := false
		for i, it := range items {
			if errors.Is(errs[i], pmc.ErrRecalcLockTimeout) {
				// Another recalculation was still running. That is no fault
				// of the activity, so the row keeps its attempts.
				curveBusy = true
				continue
			}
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
	return h.recomputeStreamDerived(ctx, it.ActivityID, userID)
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

// recomputePointTotals derives from the stored streams what the activity itself
// stores: the aerobic decoupling, the power totals and their ratios. The totals
// of the device stay if they describe the points. They do not for a trimmed or
// split recording and for one with a second power channel, whose laps are also
// derived. Without a stream the values stay. The caller holds the activity's
// post-process lock.
func (h *Handler) recomputePointTotals(ctx context.Context, act *model.Activity) error {
	shown, meta, err := h.DB.GetEffectiveStreamPoints(ctx, act.ID)
	if err != nil || len(shown) == 0 {
		return err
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
	if avg != nil {
		fields["variability_index"], fields["efficiency_factor"] = nil, nil
		maps.Copy(fields, enrichment.PowerRatioFields(*avg, normalized, derefFloat(act.AvgHeartRate)))
	}
	return h.DB.UpdateEnrichmentFields(ctx, act.ID, fields)
}

// hasEditWindow reports whether the activity was trimmed or split. An entry that
// cannot be read does not keep the other values from being recalculated; a
// recompute from the file reports it (keepStoredEditWindow).
func (h *Handler) hasEditWindow(ctx context.Context, act *model.Activity) (bool, error) {
	edits, err := h.DB.ListActivityWindowEdits(ctx, act.ID, act.UserID)
	if err != nil {
		return false, err
	}
	_, edited, err := editor.ResolveWindow(edits)
	if err != nil {
		slog.Warn("stream recompute: trim or split not readable", "activity_id", act.ID, "error", err)
		return false, nil
	}
	return edited, nil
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
		// The parent's own training load still counts for its day.
		res.StartedAt = act.StartedAt
		return res, nil
	}

	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil || info == nil || info.UserID != userID {
		return res, err
	}
	if info.ImportPending || info.TotalsUnavailable {
		return res, fmt.Errorf("stream recompute inputs pending")
	}
	pending := []string{"load"}
	if act.HasGPS {
		pending = append(pending, "ascents", "intervals", "stops", "segments", "laps")
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, pending...); err != nil {
		return res, err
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
		streamSettings.PublishRuleSources = true
		streamSettings.FailOnModuleError = true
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
		if err := MatchActivitySegments(ctx, h.DB, activityID, userID, sportType, subType, act.GearID, act.StartedAt); err != nil {
			errs = append(errs, err)
		}
		if err := DetectAndStoreLaps(ctx, h.DB, activityID, userID); err != nil {
			errs = append(errs, err)
		}
	}

	if err := h.recomputePointTotals(ctx, act); err != nil {
		errs = append(errs, fmt.Errorf("totals of the points: %w", err))
	}
	if err := h.recomputeBestEffortsAndRunningForm(ctx, userID, activityID, act.SportType, true, true); err != nil {
		errs = append(errs, err)
	}
	if _, err := h.recomputeActivityTSS(ctx, userID, activityID); err != nil {
		errs = append(errs, fmt.Errorf("training load: %w", err))
	}
	res.StartedAt = act.StartedAt
	return res, errors.Join(errs...)
}
