package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// Match against the stored activity first. Rules may change its sport or
// totals, so all dependent outputs use the refreshed row after those rules.
func (r *activityRecompute) reconcileActivity(ctx context.Context, finalData *model.ActivityData) error {
	activity, err := r.reload(ctx)
	if err != nil {
		return err
	}
	if r.scope.doSegments {
		matchCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		sportType, subType := segmentMatchSportTupleForReprocess(nil, activity)
		segmentErr := matchActivitySegments(matchCtx, r.h.DB, r.activityID, r.userID, sportType, subType, activity.GearID, activity.StartedAt, r.segments)
		lapErr := DetectAndStoreLaps(matchCtx, r.h.DB, r.activityID, r.userID)
		cancel()
		if err := errors.Join(segmentErr, lapErr); err != nil {
			slog.Warn("reprocess matching failed", "activity_id", r.activityID, "error", err)
		}
	}

	var changes database.RuleChanges
	var reconcileErrs []error
	if r.scope.doTags {
		beforeTags := activity
		tagsChanged, tagsErr := r.h.reprocessTags(ctx, r.activityID, r.userID, &changes)
		if tagsErr != nil {
			if !tagsChanged {
				return fmt.Errorf("recompute rules: %w", tagsErr)
			}
			reconcileErrs = append(reconcileErrs, fmt.Errorf("recompute rules: %w", tagsErr))
		}
		activity, err = r.reload(ctx)
		if err != nil {
			reconcileErrs = append(reconcileErrs, err)
			return errors.Join(reconcileErrs...)
		}
		if changes.Totals || activitysync.ValueCheckInputChanged(beforeTags, activity) {
			if _, reErr := r.h.DB.ApplyActivityTotals(ctx, r.activityID, database.TotalsOptions{}); reErr != nil {
				slog.Warn("reprocess tags: apply activity totals failed", "activity_id", r.activityID, "error", reErr)
				reconcileErrs = append(reconcileErrs, fmt.Errorf("apply activity totals: %w", reErr))
			}
			// Always reload after ApplyActivityTotals when a value-check input
			// changed so downstream steps never observe stale totals.
			if refreshed, rErr := r.reload(ctx); rErr != nil {
				reconcileErrs = append(reconcileErrs, fmt.Errorf("reload activity after totals: %w", rErr))
			} else {
				activity = refreshed
			}
		}
		// Include changes visible only in the before/after snapshots as well
		// as actions recorded by the rule engine under its own row locks.
		changes.BestEfforts = changes.BestEfforts || activitysync.BestEffortInputChanged(beforeTags, activity)
		changes.RunningForm = changes.RunningForm || activitysync.RunningFormInputChanged(beforeTags, activity)
	}

	// A later rule may have failed after earlier actions committed. Still
	// reconcile those actions before returning the combined error.
	if err := r.refreshOutputs(ctx, finalData, activity, changes); err != nil {
		reconcileErrs = append(reconcileErrs, err)
	}
	if err := errors.Join(reconcileErrs...); err != nil {
		return err
	}
	if !r.bulk {
		r.publishRecomputedActivity(finalData.SportType, activity.HasGPS)
	}
	return nil
}

func (r *activityRecompute) refreshOutputs(ctx context.Context, finalData *model.ActivityData, activity *model.Activity, changes database.RuleChanges) error {
	finalData.SportType, finalData.SubType = segmentMatchSportTupleForReprocess(nil, activity)
	finalData.IsIndoor, finalData.IsElectric = activity.IsIndoor, activity.IsElectric
	finalData.IsVirtual, finalData.IsCommute = activity.IsVirtual, activity.IsCommute
	if activity.DistanceM != nil {
		finalData.DistanceM = *activity.DistanceM
	}
	if activity.ElevationGainM != nil {
		finalData.ElevationGainM = *activity.ElevationGainM
	}

	var reconcileErrs []error
	if r.scope.doStreams || r.scope.doTags || r.scope.doSportType {
		if err := r.h.DB.RebuildActivityHeatmapAtomic(ctx, r.userID, r.activityID); err != nil {
			reconcileErrs = append(reconcileErrs, fmt.Errorf("rebuild activity heatmap: %w", err))
		}
	}
	if r.h.ShadowFS != nil && activity.FileID != nil && *activity.FileID != "" {
		if err := sidecar.WriteMetaCompanionErr(ctx, r.h.ShadowFS, r.h.DB, r.userID, r.activityID, *activity.FileID, finalData, activity); err != nil {
			slog.Warn("reprocess: write .meta sidecar failed", "activity_id", r.activityID, "file_id", *activity.FileID, "error", err)
			reconcileErrs = append(reconcileErrs, fmt.Errorf("write .meta sidecar: %w", err))
		}
	}

	// Longest duration reads elapsed time, independently of moving time.
	runBestEfforts := r.scope.writesMetrics() || r.scope.doBestEfforts || changes.BestEfforts
	runRunningForm := r.scope.doRunningForm || changes.RunningForm
	if (runBestEfforts && r.h.BestEfforts != nil) || runRunningForm {
		if err := r.h.recomputeBestEffortsAndRunningForm(ctx, r.userID, r.activityID, finalData.SportType, runBestEfforts, runRunningForm); err != nil {
			reconcileErrs = append(reconcileErrs, err)
		}
	}

	if r.scope.doStage1 || r.scope.doTags {
		if err := r.h.refreshActivityFilePath(ctx, r.userID, r.activityID, ""); err != nil {
			slog.Warn("reprocess: refresh activity file path failed", "activity_id", r.activityID, "error", err)
			reconcileErrs = append(reconcileErrs, fmt.Errorf("refresh activity file path: %w", err))
		}
	}
	return errors.Join(reconcileErrs...)
}

// A bulk run publishes a single invalidation after all workers finish.
func (r *activityRecompute) publishRecomputedActivity(sportType string, hasGPS bool) {
	if r.h.ActivityUploadedPublisher == nil {
		return
	}
	evt := event.ActivityUploadedEvent{
		ActivityID: r.activityID,
		UserID:     r.userID,
		SportType:  sportType,
		HasGPS:     hasGPS,
	}
	if err := r.h.ActivityUploadedPublisher.PublishActivityUploaded(evt); err != nil {
		slog.Error("reprocess: event publish failed", "id", r.activityID, "error", err)
	}
	if r.h.AnalyticsInvalidator != nil {
		if err := r.h.AnalyticsInvalidator.PublishAnalyticsInvalidate(r.userID); err != nil {
			slog.Warn("reprocess: analytics invalidate failed", "user_id", r.userID, "error", err)
		}
	}
}

// reprocessTags re-evaluates automation rules for an activity directly because
// reprocessActivity owns the bundled heatmap/sidecar/best-efforts end phase.
// Returns changed=true whenever at least one rule action mutated the activity,
// including when a later action fails.
func (h *Handler) reprocessTags(ctx context.Context, activityID, userID string, changes *database.RuleChanges) (bool, error) {
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("list rules: %w", err)
	}
	changed, err := automation.ApplyRulesToActivityWithOptions(ctx, h.DB, activityID, userID, allRules, automation.Recompute, automation.ApplyOptions{Changes: changes})
	if err != nil {
		if errors.Is(err, automation.ErrRulesEnginePaused) {
			slog.Warn("reprocess tags skipped because rules engine is paused", "activity_id", activityID, "error", err)
			return false, nil
		}
		return changed, err
	}
	return changed, nil
}

// recomputeBestEffortsAndRunningForm delegates to the shared reconciler so
// eligibility checks, lock-safe cleanup, best-effort replacement, and running
// form transitions stay identical across recompute and mutation paths.
func (h *Handler) recomputeBestEffortsAndRunningForm(
	ctx context.Context,
	userID, activityID, sportType string,
	doBestEfforts, doRunningForm bool,
) error {
	return h.activitySync().ReconcileBestEffortsAndRunningForm(ctx, userID, activityID, sportType, doBestEfforts, doRunningForm)
}

// recomputeDerivedFromStoredStreams recomputes only the derived consumers that
// read directly from activity_streams (Best Efforts, GPS Stream Enrichment,
// and Running Form). It intentionally does NOT recalculate session summary
// metrics from the stream (the governed totals are re-evaluated only through
// the lift step of RunStreamEnrichment; callers that rewrote the stream
// re-evaluate them before) and does NOT rebuild activity_tracks or heatmap
// data.
//
// Callers MUST invoke this outside WithActivityStreamsLock so no nested
// transaction or lock re-entry occurs.
func (h *Handler) recomputeDerivedFromStoredStreams(ctx context.Context, activityID, userID, sportType string, hasGPS bool, segments *database.SegmentCollector) error {
	var errs []error
	// Stream enrichment first: its lift detection re-evaluates the totals,
	// which the best efforts below read through the effective stream.
	if hasGPS {
		streamSettings := enrichment.AllStreamEnabled()
		if userSettings, err := h.DB.GetEnrichmentSettings(ctx, userID); err == nil && userSettings != nil {
			streamSettings = enrichment.StreamSettingsFromModel(userSettings)
		}
		streamSettings.SkipGearRefresh = true
		// The stream dedup job runs over many activities.
		streamSettings.Bulk = true
		streamSettings.Segments = segments
		streamSettings.ForceDisableOSMSnap = h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyOSMLiftSnap) != ""
		if err := enrichment.RunStreamEnrichment(ctx, h.DB, userID, activityID, streamSettings); err != nil {
			slog.Warn("stream dedup: stream enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
			errs = append(errs, fmt.Errorf("stream enrichment: %w", err))
		}
	}

	if err := h.recomputeBestEffortsAndRunningForm(ctx, userID, activityID, sportType, true, true); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
