package handler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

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
