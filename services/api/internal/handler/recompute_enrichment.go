package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// Refresh rule inputs in dependency order. Direct calls to markSourcesReady
// must succeed before the next stage runs.
func (r *activityRecompute) enrichActivity(ctx context.Context, finalData *model.ActivityData, smoothWindow int) error {
	if r.scope.doGeo {
		if err := r.clearGeoData(ctx); err != nil {
			return err
		}
	}
	if r.scope.doSpeedSmooth {
		if err := r.smoothSpeed(ctx, smoothWindow); err != nil {
			return err
		}
	}
	if r.scope.doStage1 {
		if err := enrichment.RunImportStage1(ctx, r.h.DB, r.userID, r.activityID, finalData, r.h.Stage1Deps); err != nil {
			slog.Warn("reprocess scalar enrichment", "activity_id", r.activityID, "error", err)
		} else if err := r.markSourcesReady(ctx, "stage1", "light"); err != nil {
			return err
		}
	}
	if r.scope.rechecksTotals() {
		if err := r.recheckExistingTotals(ctx); err != nil {
			return err
		}
		if err := r.markSourcesReady(ctx, "totals"); err != nil {
			return err
		}
	}
	err := r.enrichFromTotals(ctx, finalData)
	if err != nil && r.scope.allScope && r.h.PMC != nil {
		// The load is marked as unavailable until it is calculated again.
		return errors.Join(err, r.h.PMC.QueueLoad(ctx, r.userID, r.activityID))
	}
	return err
}

// enrichFromTotals runs the stages that follow the rechecked totals.
func (r *activityRecompute) enrichFromTotals(ctx context.Context, finalData *model.ActivityData) error {
	var gr routing.GraphReader
	if r.h.GraphManager != nil {
		gr = r.h.GraphManager.Reader()
	}
	if r.scope.doStreamEnrichment && finalData.HasGPS {
		if err := r.enrichStreams(ctx); err != nil {
			return err
		}
	}
	if r.scope.doGeoData {
		if err := r.enrichGeo(ctx, finalData, gr); err != nil {
			return err
		}
	}
	if r.scope.doStage1 {
		if err := r.h.DB.RefreshActivityVisitedCountries(ctx, r.activityID); err != nil {
			slog.Warn("reprocess: refresh visited countries failed (non-fatal)", "id", r.activityID, "error", err)
		}
	}
	if r.scope.doAutoTitle {
		if err := r.h.refreshRecomputeTitle(ctx, r.userID, r.activityID); err != nil {
			slog.Warn("reprocess: auto title failed", "activity_id", r.activityID, "error", err)
		}
	}
	if r.scope.allScope {
		return r.refreshWeatherAndLoad(ctx, finalData)
	}
	return nil
}

func (r *activityRecompute) refreshWeatherAndLoad(ctx context.Context, finalData *model.ActivityData) error {
	if err := enrichment.RefreshImportWeather(ctx, r.h.DB, r.userID, r.activityID, finalData, r.h.Stage1Deps); err != nil {
		slog.Warn("reprocess weather failed", "activity_id", r.activityID, "error", err)
	} else if err := r.markSourcesReady(ctx, "weather"); err != nil {
		return err
	}
	if r.h.PMC != nil {
		if err := r.h.PMC.ComputeOrQueueTSS(ctx, r.userID, r.activityID); err != nil {
			slog.Warn("reprocess training load failed", "activity_id", r.activityID, "error", err)
		}
	}
	return nil
}

func (r *activityRecompute) recheckExistingTotals(ctx context.Context) error {
	_, err := r.h.DB.ApplyActivityTotals(ctx, r.activityID, database.TotalsOptions{ExistingOnly: true, Bulk: r.bulk})
	return err
}

func (r *activityRecompute) smoothSpeed(ctx context.Context, smoothWindow int) error {
	window := smoothWindow
	if window <= 0 {
		window = activityutil.DefaultSpeedSmoothingWindow
	}
	points, err := r.h.DB.GetStreamPoints(ctx, r.activityID)
	if err != nil || len(points) < 3 {
		return err
	}
	points = activityutil.SmoothSpeed(points, window)
	if err := r.h.DB.UpdateStreamSpeeds(ctx, r.activityID, points); err != nil {
		return err
	}
	slog.Info("reprocess: speed smoothing applied", "activity_id", r.activityID, "window", smoothWindow)
	// Account for the new speeds immediately, before scalar enrichment.
	return r.recheckExistingTotals(ctx)
}

func (r *activityRecompute) enrichStreams(ctx context.Context) error {
	stream := enrichment.StreamEnrichmentSettings{
		EnableStopDetection:     r.scope.doStops,
		EnableAscentDetection:   r.scope.doAscents,
		EnableIntervalDetection: r.scope.doIntervals,
		EnableLiftDetection:     r.scope.doLifts,
	}
	if r.scope.allScope {
		settings, err := r.h.DB.GetEnrichmentSettings(ctx, r.userID)
		if err != nil {
			return err
		}
		stream = enrichment.StreamSettingsFromModel(settings)
	}
	stream.ForceDisableOSMSnap = r.h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyOSMLiftSnap) != ""
	stream.FailOnModuleError = true
	stream.PublishRuleSources = true
	stream.Bulk = r.bulk
	if err := enrichment.RunStreamEnrichment(ctx, r.h.DB, r.userID, r.activityID, stream); err != nil {
		slog.Warn("reprocess stream enrichment failed", "activity_id", r.activityID, "error", err)
	}
	return nil
}

func (r *activityRecompute) enrichGeo(ctx context.Context, finalData *model.ActivityData, gr routing.GraphReader) error {
	if err := enrichment.RefreshImportLocations(ctx, r.h.DB, r.userID, r.activityID, finalData, r.h.Stage1Deps); err != nil {
		slog.Warn("reprocess location failed", "activity_id", r.activityID, "error", err)
	} else if err := r.markSourcesReady(ctx, "geo"); err != nil {
		return err
	}
	if !finalData.HasGPS {
		return nil
	}
	if r.scope.allScope {
		if err := enrichment.RunImportGeo(ctx, r.h.DB, r.userID, r.activityID, finalData.SportType, finalData.IsVirtual, gr); err != nil {
			slog.Warn("reprocess geo enrichment failed", "activity_id", r.activityID, "error", err)
		}
		return nil
	}

	userSettings, err := r.h.DB.GetEnrichmentSettings(ctx, r.userID)
	if err != nil {
		return err
	}
	geoSettings := enrichment.GeoEnrichmentSettings{
		EnableSummitDetection:     r.scope.doSummits,
		EnableSettlementDetection: r.scope.doSettlements,
		EnableForestDetection:     r.scope.doForests,
		EnableWaterDetection:      r.scope.doWater,
		EnableBorderDetection:     r.scope.doBorders,
		EnableSurfaceDetection:    r.scope.doSurfaces,
		SummitDetectionRadiusM:    userSettings.SummitDetectionRadiusM,
	}
	if !finalData.IsVirtual {
		geoSettings.RuleUserID = r.userID
	}
	if err := enrichment.RunGeoEnrichment(ctx, r.h.DB, r.activityID, geoSettings); err != nil {
		slog.Warn("reprocess: per-submodule geo enrichment failed (non-fatal)", "id", r.activityID, "error", err)
	}

	if !r.scope.doSurfaces || !enrichment.ShouldEnrichSurfacesData(finalData) {
		return nil
	}
	var surfStream []enrichment.EnrichmentStreamPoint
	if gr != nil {
		surfStream, err = enrichment.GetEnrichmentStream(ctx, r.h.DB, r.activityID)
		if err != nil {
			return err
		}
	}
	// A surface request includes difficulty scales even when an older
	// settings row has the two preferences set independently.
	userSettings.EnableSurfaceDetection = true
	userSettings.EnableDifficultyScales = true
	if err := enrichment.EnrichTrackAnalysis(ctx, r.h.DB, r.activityID, userSettings, gr, surfStream); err != nil {
		slog.Warn("reprocess: surfaces enrichment failed (non-fatal)", "id", r.activityID, "error", err)
		return nil
	}
	return r.markSourcesReady(ctx, "surfaces")
}

// Clear only the selected categories. Track analysis replaces surfaces
// atomically, so a failed run can still leave the previous result intact.
func (r *activityRecompute) clearGeoData(ctx context.Context) error {
	geoBatch := &pgx.Batch{}
	if r.scope.doSummits {
		geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category IN ('summit', 'pass')", r.activityID)
	}
	if r.scope.doForests {
		geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'forest'", r.activityID)
	}
	if r.scope.doWater {
		geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category IN ('still_water', 'flowing_water')", r.activityID)
	}
	if r.scope.doBorders {
		geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'border'", r.activityID)
	}
	if r.scope.doSettlements {
		geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'settlement'", r.activityID)
	}
	if r.scope.doLifts {
		// Keep rejected candidates as audit records for the owner.
		geoBatch.Queue(`DELETE FROM activity_lift_candidates
				WHERE activity_id = $1 AND NOT rejected_by_user
				AND EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $2)`,
			r.activityID, r.userID)
		// Detach rejected candidates before retiring the old efforts.
		geoBatch.Queue(`UPDATE activity_lift_candidates
				SET segment_effort_id = NULL
				WHERE activity_id = $1 AND rejected_by_user = true
				AND EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $2)`,
			r.activityID, r.userID)
		geoBatch.Queue(`UPDATE segment_efforts
				SET superseded_at = NOW(),
				    superseded_reason = 'admin_correction',
				    superseded_by_effort_id = NULL
				WHERE activity_id = $1
				AND superseded_at IS NULL
				AND segment_id IN (SELECT id FROM segments WHERE segment_type = 'lift')
				AND EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $2)`,
			r.activityID, r.userID)
	}
	if geoBatch.Len() > 0 {
		if err := r.h.DB.Pool.SendBatch(ctx, geoBatch).Close(); err != nil {
			return fmt.Errorf("clear selected geo data: %w", err)
		}
	}
	return nil
}
