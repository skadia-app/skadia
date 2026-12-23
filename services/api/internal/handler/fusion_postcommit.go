package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// Release the activity lock between stages so delete or revert can
// preempt the remaining work. Each stage reloads the merged row under
// its own lock. Group and candidate cleanup must run once outside it,
// even if the merged activity has already disappeared.
func (h *Handler) postCommitFusionCleanup(ctx context.Context, p fusionFinalizeParams) {
	cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// Runs last on every return: it can take minutes and must not use up the
	// time of the steps for the merged activity.
	defer func() {
		if err := h.reconcileGroupSportChange(ctx, p.userID, p.sportChanged, false); err != nil {
			slog.Warn("fusion-merge: reconcile group members failed", "merged_id", p.merged.ID, "error", err)
		}
	}()
	refreshSources := sync.OnceFunc(func() { h.refreshFusionSources(ctx, p) })
	defer refreshSources()

	proceed := h.rebuildFusionArtifacts(cleanupCtx, p)
	refreshSources()
	if !proceed || cleanupCtx.Err() != nil {
		return
	}
	if !h.recomputeFusionEfforts(cleanupCtx, p.userID, p.merged.ID) || cleanupCtx.Err() != nil {
		return
	}
	h.enrichFusion(cleanupCtx, p.userID, p.merged.ID)
}

func (h *Handler) refreshFusionSources(ctx context.Context, p fusionFinalizeParams) {
	crossCtx, crossCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer crossCancel()
	if err := h.DB.RefreshRecordingGroupFlagChanges(crossCtx, p.groupFlagsBefore); err != nil {
		slog.Warn("fusion-merge: refresh group gear and heatmap failed", "merged_id", p.merged.ID, "error", err)
	}
	for _, id := range p.allSourceIDs {
		if err := h.DB.DeleteFusionCandidatesForActivity(crossCtx, id); err != nil {
			slog.Warn("fusion-merge: delete cached candidates failed", "id", id, "error", err)
		}
	}
}

// scheduleFusionAnalyticsRefresh refreshes stored analytics in the background
// after a merge, a revert or a change of recording groups was committed. It is
// independent of the rebuild of a merge result's own artifacts. job names the
// operation and must be unique among the running ones.
func (h *Handler) scheduleFusionAnalyticsRefresh(userID, job string) {
	shutdown.Go("fusion-analytics-refresh:"+job, func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(bgCtx, 2*time.Minute)
		defer cancel()
		h.refreshFusionAnalytics(ctx, userID)
	})
}

// scheduleGroupAnalyticsRefresh is scheduleFusionAnalyticsRefresh for changes of
// recording groups. Call it once per operation, not per group or member.
func (h *Handler) scheduleGroupAnalyticsRefresh(userID string) {
	h.scheduleFusionAnalyticsRefresh(userID, "group:"+uuid.NewString())
}

// refreshFusionAnalytics brings stored analytics in line after a merge, a revert
// or a change of recording groups changed which recordings count. The training
// load curve is stored per day, so it would otherwise keep the previous
// selection until the next import.
func (h *Handler) refreshFusionAnalytics(ctx context.Context, userID string) {
	if h.PMC != nil {
		if err := retryFusionPMCLock(ctx, func() error {
			return h.PMC.RecalculatePMC(ctx, userID, time.Time{})
		}); err != nil {
			slog.Warn("fusion: recalculate training load failed", "user_id", userID, "error", err)
		}
	}
	if err := h.DB.InvalidateAnalyticsCache(ctx, userID); err != nil {
		slog.Warn("fusion: invalidate analytics cache failed", "user_id", userID, "error", err)
	}
	if h.AnalyticsInvalidator != nil {
		if err := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
			slog.Warn("fusion: publish analytics invalidation failed", "user_id", userID, "error", err)
		}
	}
}

// These operations do not have the upload consumer's redelivery. Retry
// only an expired contention wait, once, in the same background budget.
func retryFusionPMCLock(ctx context.Context, recalculate func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := recalculate()
	if !errors.Is(err, pmc.ErrRecalcLockTimeout) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return recalculate()
}

func (h *Handler) rebuildFusionArtifacts(ctx context.Context, p fusionFinalizeParams) bool {
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, p.merged.ID)
	if lockErr != nil {
		if ctx.Err() == nil {
			slog.Warn("fusion-merge: acquire postprocess lock failed, skipping post-commit cleanup",
				"id", p.merged.ID, "error", lockErr)
		}
		return false
	}
	defer unlockPostProcess()

	freshMerged, freshErr := h.DB.GetActivity(ctx, p.merged.ID)
	if freshErr != nil {
		if ctx.Err() == nil {
			slog.Warn("fusion-merge: reload merged activity failed, skipping post-commit cleanup",
				"id", p.merged.ID, "error", freshErr)
		}
		return false
	}
	if freshMerged == nil {
		slog.Debug("fusion-merge: post-commit cleanup skipped, merged activity already deleted",
			"id", p.merged.ID)
		return false
	}

	// Rebuild track + heatmap AFTER commit — only now can db.Pool see the new
	// merged activity and its streams.
	if freshMerged.HasGPS {
		if err := h.DB.EnsureActivityTrack(ctx, p.merged.ID); err != nil {
			if ctx.Err() == nil {
				slog.Warn("fusion-merge: ensure track failed", "error", err)
			}
		}
		if ctx.Err() != nil {
			return false
		}
		if !freshMerged.ExcludeFromHeatmap {
			if err := h.DB.RebuildHeatmapData(ctx, p.merged.ID); err != nil {
				if ctx.Err() == nil {
					slog.Warn("fusion-merge: rebuild heatmap failed", "error", err)
				}
			}
		}
		if ctx.Err() != nil {
			return false
		}
		h.DB.InvalidateTerraIncognitaCache(ctx, p.userID)
	}

	h.writeFusionMeta(ctx, freshMerged)
	return true
}

func (h *Handler) recomputeFusionEfforts(ctx context.Context, userID, mergedID string) bool {
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, mergedID)
	if lockErr != nil {
		if ctx.Err() == nil {
			slog.Warn("fusion-merge: acquire postprocess lock for efforts failed", "id", mergedID, "error", lockErr)
		}
		return false
	}
	defer unlockPostProcess()

	act, err := h.DB.GetActivity(ctx, mergedID)
	if err != nil {
		slog.Warn("fusion-merge: reload merged activity for efforts failed", "id", mergedID, "error", err)
		return false
	}
	if act == nil {
		return false
	}

	if h.BestEfforts != nil {
		info, err := h.DB.GetBestEffortActivityInfo(ctx, mergedID)
		if err != nil {
			slog.Warn("fusion-merge: get best effort info failed", "id", mergedID, "error", err)
		} else if info != nil {
			stream, _, err := h.DB.GetEffectiveStreamPoints(ctx, mergedID)
			if err != nil {
				slog.Warn("fusion-merge: get stream points for best efforts failed", "id", mergedID, "error", err)
			} else if _, err := h.BestEfforts.ComputeForActivity(ctx, *info, stream); err != nil {
				slog.Warn("fusion-merge: compute best efforts failed", "id", mergedID, "error", err)
			}
		}
	}

	// The merge copied the values of one source.
	if err := h.recomputePointTotals(ctx, act); err != nil {
		slog.Warn("fusion-merge: totals of the merged points failed", "id", mergedID, "error", err)
	}

	if err := h.RecomputeEffortsForActivity(ctx, mergedID, userID); err != nil {
		slog.Warn("fusion-merge: segment effort recompute failed",
			"activity_id", mergedID, "err", err)
	}
	return true
}

func (h *Handler) enrichFusion(ctx context.Context, userID, mergedID string) {
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, mergedID)
	if lockErr != nil {
		if ctx.Err() == nil {
			slog.Warn("fusion-merge: acquire postprocess lock for re-enrich failed", "id", mergedID, "error", lockErr)
		}
		return
	}
	defer unlockPostProcess()

	act, err := h.DB.GetActivity(ctx, mergedID)
	if err != nil {
		slog.Warn("fusion-merge: re-enrich: reload merged activity failed", "id", mergedID, "error", err)
		return
	}
	if act == nil {
		return
	}

	var gr routing.GraphReader
	if h.GraphManager != nil {
		gr = h.GraphManager.Reader()
	}
	if err := h.runFusionEnrichment(ctx, userID, mergedID, fusionEnrichmentData(act), gr); err != nil {
		slog.Warn("fusion-merge: enrichment and rules", "id", mergedID, "error", err)
	}
}

// Use the manual location only for coordinates missing from the GPS start.
// A recorded zero is valid on either axis.
func fusionEnrichmentData(act *model.Activity) *model.ActivityData {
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
// Keep failed weather unavailable while allowing independent rules to run.
func (h *Handler) runFusionEnrichment(ctx context.Context, userID, id string, data *model.ActivityData, gr routing.GraphReader) error {
	// A failed weather marker must leave the activity pending for another attempt.
	tag, err := h.DB.Pool.Exec(ctx, `UPDATE activities SET enrichment_status='running',
		rule_unavailable_sources=ARRAY(SELECT DISTINCT k FROM
			unnest(rule_unavailable_sources || ARRAY['weather']) k ORDER BY k)
		WHERE user_id=$1 AND id=$2 AND enrichment_status='pending'`, userID, id)
	if err != nil {
		return fmt.Errorf("claim fusion enrichment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if err := enrichment.RunFusionStage1(ctx, h.DB, userID, id, data, gr, h.Stage1Deps); err != nil {
		return err
	}
	weatherErr := enrichment.RefreshImportWeather(ctx, h.DB, userID, id, data, h.Stage1Deps)
	if weatherErr == nil {
		if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, "weather"); err != nil {
			return err
		}
	}
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return errors.Join(weatherErr, err)
	}
	changed, applyErr := h.applyRulesAndReconcile(ctx, id, userID, allRules, automation.Enriched,
		automation.ApplyOptions{}, activitysync.ReconcileOptions{SyncBestEfforts: true, SkipSidecar: true})
	if changed {
		publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		fresh, err := h.DB.GetActivity(publish, id)
		if err != nil {
			return errors.Join(weatherErr, applyErr, err)
		}
		if fresh != nil && fresh.UserID == userID {
			h.writeFusionMeta(publish, fresh)
		}
	}
	return errors.Join(weatherErr, applyErr)
}
