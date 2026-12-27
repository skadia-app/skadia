package handler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// The recompute of a merged recording and the steps after it have budgets of
// their own, so that a slow recompute does not cost the rules. Together they stay
// below the delay that holds the background job back meanwhile
// (database.StartFusionRecompute). If what follows takes longer still, the
// activity lock keeps the job apart. Variables for tests.
var (
	fusionRecomputeBudget = 5 * time.Minute
	fusionFollowUpBudget  = 3 * time.Minute
)

func fusionCleanupTask(mergedID string) string { return "post-commit-fusion-cleanup:" + mergedID }

// cancelFusionCleanup stops the work of this process on merged activities that
// are about to be deleted. It comes before the wait for their post-process
// locks, which that work can hold for minutes. If the deletion fails, the
// background job catches up on the recompute.
func cancelFusionCleanup(ids ...string) {
	for _, id := range ids {
		shutdown.Cancel(fusionCleanupTask(id))
	}
}

// postCommitFusionCleanup finishes a merge: it runs the recompute the merge has
// queued, so that the rules see complete values without a wait for a free job,
// and then the steps that exist only here. The outcome of the recompute is
// recorded after the rules: a repetition by the job must not run beside them.
// If the process ends before, or the work is cancelled, nothing is recorded
// and the job does the recompute.
func (h *Handler) postCommitFusionCleanup(ctx context.Context, p fusionFinalizeParams) {
	id := p.merged.ID
	// Runs last on every return: it can take minutes and must not use up the
	// time of the steps for the merged activity.
	defer func() {
		if ctx.Err() != nil {
			return
		} // The durable requests remain for the worker.
		if err := h.refreshChosenSports(ctx, p.userID, p.sportChanged, false); err != nil {
			slog.Warn("fusion-merge: reconcile group members failed", "merged_id", id, "error", err)
		}
	}()
	// Also if the merged activity is gone already.
	h.dropFusionSourceCandidates(ctx, p)

	item, load, err := h.recomputeFusionResult(ctx, p.userID, id)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		slog.Warn("fusion-merge: recompute of the merged activity failed", "id", id, "error", err)
	}
	h.finishFusionResult(ctx, p.userID, id, err == nil || load)
	if ctx.Err() != nil {
		return
	}
	recordCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var recordErr error
	if errText, counts := recomputeOutcome(err); item != nil && counts {
		_, recordErr = h.DB.FinishDerivedRecompute(recordCtx, *item, errText)
	}
	if err := errors.Join(recordErr, h.DB.EndFusionDelay(recordCtx, p.userID, id)); err != nil {
		slog.Warn("fusion-merge: record the recompute of the merged activity", "id", id, "error", err)
	}
}

func (h *Handler) dropFusionSourceCandidates(ctx context.Context, p fusionFinalizeParams) {
	crossCtx, crossCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer crossCancel()
	for _, id := range p.allSourceIDs {
		if err := h.DB.DeleteFusionCandidatesForActivity(crossCtx, id); err != nil {
			slog.Warn("fusion-merge: delete cached candidates failed", "id", id, "error", err)
		}
	}
}

// recomputeFusionResult computes the queue row of a merged activity as the
// background job would. It returns the row, nil if the job was faster and there
// is none left, and whether it stored the training load.
func (h *Handler) recomputeFusionResult(ctx context.Context, userID, id string) (item *database.DerivedRecomputeItem, load bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, fusionRecomputeBudget)
	defer cancel()
	item, err = h.DB.StartFusionRecompute(ctx, userID, id)
	if err != nil || item == nil {
		return nil, false, err
	}
	var res streamDerivedResult
	err = database.RecoverLeaseItem(&database.LeaseJob{JobType: "fusion-merge", UserID: userID}, id, func() error {
		var err error
		res, err = h.streamRecomputeItem(ctx, userID, *item)
		return err
	})
	refreshErrs := h.refreshCrossActivityResults(ctx, userID, slices.Compact(slices.Sorted(slices.Values(res.SegmentIDs))), res.Curve)
	refreshErr := errors.Join(refreshErrs...)
	if err != nil && refreshErr != nil {
		slog.Warn("fusion-merge: refresh after the recompute", "id", id, "error", refreshErr)
	}
	return item, res.Load, cmp.Or(err, refreshErr)
}

// finishFusionResult runs what is not part of the recompute: light, intensity
// and system tags, weather, the rules and the .meta companion. The activity lock
// is held until the companion is written, so that a deletion does not run beside
// it. An activity that is gone needs nothing. Without loadReady the stored load
// is still that of a source, and the rules do not see it.
func (h *Handler) finishFusionResult(ctx context.Context, userID, id string, loadReady bool) {
	stepCtx, cancel := context.WithTimeout(ctx, fusionFollowUpBudget)
	defer cancel()
	unlock, err := h.DB.AcquireActivityPostProcessLock(stepCtx, id)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("fusion-merge: lock merged activity", "id", id, "error", err)
		}
		return
	}
	defer unlock()
	act, err := h.DB.GetActivity(stepCtx, id)
	if err != nil {
		slog.Warn("fusion-merge: load merged activity", "id", id, "error", err)
		return
	}
	if act == nil || act.UserID != userID {
		return
	}
	changed, err := h.runFusionEnrichment(stepCtx, userID, id, storedEnrichmentData(act), loadReady)
	if err != nil {
		slog.Warn("fusion-merge: enrichment and rules", "id", id, "error", err)
	}
	if ctx.Err() != nil && !changed {
		// A deletion may be waiting for the lock. If it fails, the companion
		// follows with the next change of the activity.
		return
	}
	// What the rules changed stays, also if the time was up or the work was
	// cancelled meanwhile.
	metaCtx, cancelMeta := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancelMeta()
	act, err = h.DB.GetActivity(metaCtx, id)
	if err != nil {
		slog.Warn("fusion-merge: reload merged activity for its companion", "id", id, "error", err)
		return
	}
	if act != nil {
		if err := h.writeFusionMeta(metaCtx, act, false); err != nil {
			slog.Warn("fusion-merge: write companion", "id", id, "error", err)
		}
	}
}

// storedEnrichmentData returns the stored values of an activity as input of the
// enrichment. It uses the manual location only for coordinates missing from
// the GPS start. A recorded zero is valid on either axis.
func storedEnrichmentData(act *model.Activity) *model.ActivityData {
	data := &model.ActivityData{
		SportType:        act.SportType,
		SubType:          derefStr(act.SubType),
		StartedAt:        act.StartedAt,
		TimerTimeS:       act.TimerTimeS,
		IsElectric:       act.IsElectric,
		IsVirtual:        act.IsVirtual,
		IsIndoor:         act.IsIndoor,
		HasGPS:           act.HasGPS,
		DistanceM:        derefFloat(act.DistanceM),
		ElevationGainM:   derefFloat(act.ElevationGainM),
		ElevationLossM:   derefFloat(act.ElevationLossM),
		MinElevationM:    derefFloat(act.MinElevationM),
		MaxElevationM:    derefFloat(act.MaxElevationM),
		AvgSpeedMS:       derefFloat(act.AvgSpeedMS),
		MaxSpeedMS:       derefFloat(act.MaxSpeedMS),
		AvgHeartRate:     derefFloat(act.AvgHeartRate),
		AvgPowerW:        derefFloat(act.AvgPowerW),
		NormalizedPowerW: derefFloat(act.NormalizedPowerW),
		StartLat:         derefFloat(coalesceF64(act.StartLat, act.LocationLat)),
		StartLng:         derefFloat(coalesceF64(act.StartLon, act.LocationLng)),
		EndLat:           derefFloat(act.EndLat),
		EndLng:           derefFloat(act.EndLon),
	}
	if act.EndedAt != nil {
		data.EndedAt = *act.EndedAt
	}
	if act.ElapsedTimeS != nil {
		data.ElapsedTimeS = *act.ElapsedTimeS
	}
	if act.MovingTimeS != nil {
		data.MovingTimeS = *act.MovingTimeS
	}
	if act.MaxHeartRate != nil {
		data.MaxHeartRate = *act.MaxHeartRate
	}
	if act.MaxPowerW != nil {
		data.MaxPowerW = *act.MaxPowerW
	}
	return data
}

// The post-commit owner holds the activity lock across weather and rules.
// Keep failed weather unavailable while allowing independent rules to run. It
// reports whether the rules changed the activity.
func (h *Handler) runFusionEnrichment(ctx context.Context, userID, id string, data *model.ActivityData, loadReady bool) (bool, error) {
	// A failed weather marker must leave the activity pending for another attempt.
	tag, err := h.DB.Pool.Exec(ctx, `UPDATE activities SET enrichment_status='running',
		rule_unavailable_sources=ARRAY(SELECT DISTINCT k FROM
			unnest(rule_unavailable_sources || ARRAY['weather']) k ORDER BY k)
		WHERE user_id=$1 AND id=$2 AND enrichment_status='pending'`, userID, id)
	if err != nil {
		return false, fmt.Errorf("claim fusion enrichment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if err := enrichment.RunFusionStage1(ctx, h.DB, userID, id, data, h.Stage1Deps); err != nil {
		return false, err
	}
	if !data.HasGPS { // otherwise part of the rebuild of the track
		if err := h.DB.RefreshActivityVisitedCountries(ctx, id); err != nil {
			slog.Warn("fusion-merge: countries of the merged activity", "id", id, "error", err)
		}
	}
	weatherErr := enrichment.RefreshImportWeather(ctx, h.DB, userID, id, data, h.Stage1Deps)
	if weatherErr == nil {
		if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, "weather"); err != nil {
			return false, err
		}
	}
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return false, errors.Join(weatherErr, err)
	}
	// The load of a source counts until the job has computed the new one, as after
	// a trim (recomputeFromPoints). Only the rules must not read it.
	var opts automation.ApplyOptions
	if !loadReady {
		opts.Unavailable = []string{"load"}
	}
	// The caller writes the companion.
	changed, applyErr := h.applyRulesAndReconcile(ctx, id, userID, allRules, automation.Enriched,
		opts, activitysync.ReconcileOptions{SyncBestEfforts: true, SkipSidecar: true})
	return changed, errors.Join(weatherErr, applyErr)
}
