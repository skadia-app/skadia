package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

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

	runBestEfforts := r.scope.doBestEfforts || changes.BestEfforts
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
func (h *Handler) recomputeDerivedFromStoredStreams(ctx context.Context, activityID, userID, sportType string, hasGPS bool) error {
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
