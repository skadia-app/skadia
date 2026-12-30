package enrichment

import (
	"context"
	"errors"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// RunImportGeo runs geo-enrichment (summits, settlements, forests, water,
// borders, surfaces).
// It must be called AFTER activity_tracks has been written (Phase 1 InsertTrack),
// because every geo query reads from activity_tracks.track_full.
// This is a separate function from RunStage1 so that the import path (service.go)
// can defer geo work to Phase 2 while still running scalar enrichment in Phase 0.
func RunImportGeo(ctx context.Context, db *database.DB, userID, activityID string, sportType string, isVirtual bool, graphReader routing.GraphReader) error {
	if settled, err := SettlePlacesWithoutPositions(ctx, db, userID, activityID); err != nil || settled {
		return err
	}
	enrichSettings, settingsErr := db.GetEnrichmentSettings(ctx, userID)
	if settingsErr != nil {
		return settingsErr
	}

	geoSettings := allGeoEnabled()
	if enrichSettings != nil {
		geoSettings = geoSettingsFromModel(enrichSettings)
	}

	if !isVirtual {
		geoSettings.RuleUserID = userID
	}
	geoErr := RunGeoEnrichment(ctx, db, activityID, geoSettings)

	// Skip surface detection for virtual/indoor activities and water sports —
	// OSM road surface matching produces nonsensical results for these.
	skipSurfaces := isVirtual || isWaterSport(sportType)
	if !skipSurfaces {
		trackSettings := enrichSettings
		if trackSettings == nil {
			trackSettings = defaultSurfaceTrackAnalysisSettings()
		}
		var surfStream []EnrichmentStreamPoint
		if graphReader != nil {
			var err error
			surfStream, err = getEnrichmentStream(ctx, db, userID, activityID)
			if err != nil {
				return errors.Join(geoErr, err)
			}
		}
		if err := EnrichTrackAnalysis(ctx, db, activityID, trackSettings, graphReader, surfStream); err != nil {
			return errors.Join(geoErr, err)
		}
		if trackSettings.EnableSurfaceDetection {
			return errors.Join(geoErr, db.SetRuleSourcesUnavailable(ctx, userID, activityID, false, "surfaces"))
		}
	}
	return geoErr
}

// GoNativeModules lists enrichment modules that run in Go SQL (not via ML service).
// Read-only — do not modify at runtime.
var GoNativeModules = map[string]bool{
	"summits": true, "settlements": true, "forests": true,
	"water": true, "borders": true, "surfaces": true,
	"stops": true, "ascents": true, "intervals": true,
	"lifts": true,
}

// enableDEMEnrichment controls whether Open-Meteo elevation correction is applied.
// Disabled until a local DEM solution (e.g. SRTM tiles) is available.
// The Open-Meteo elevation API rate-limits aggressively under any sustained load.
const enableDEMEnrichment = false

func correctStage1DEM(ctx context.Context, activityID string, data *model.ActivityData) {
	// DEM elevation correction via Open-Meteo (best effort, before reverse
	// geocoding). Disabled (enableDEMEnrichment). It writes no
	// elevation_source: that mirror belongs to the totals write path
	// (database.ApplyActivityTotalsTx). Enabling this block requires storing
	// the dem elevation decision for the corrected altitude through that
	// path; without it the DEM altitude would sit under a device mirror and
	// the check would treat it as recorded altitude.
	if !enableDEMEnrichment || !data.HasGPS || len(data.Streams) == 0 {
		return
	}

	// Collect the coordinates from the streams.
	demLats := make([]float64, 0, len(data.Streams))
	demLngs := make([]float64, 0, len(data.Streams))
	demIndices := make([]int, 0, len(data.Streams))
	for i, s := range data.Streams {
		if s.Lat != nil && s.Lng != nil {
			demLats = append(demLats, *s.Lat)
			demLngs = append(demLngs, *s.Lng)
			demIndices = append(demIndices, i)
		}
	}
	if len(demLats) == 0 {
		return
	}
	demElevs, err := FetchDEMElevations(ctx, demLats, demLngs)
	if err != nil {
		slog.Warn("DEM elevation fetch failed (non-fatal)", "activity_id", activityID, "err", err)
		return
	}
	// Altitude pointer slice for applyDEMCorrectionToStreams.
	altPtrs := make([]*float64, len(data.Streams))
	for i := range data.Streams {
		altPtrs[i] = data.Streams[i].AltitudeM
	}
	applyDEMCorrectionToStreams(altPtrs, demElevs, demIndices)
	// Write the corrected values back.
	for i := range data.Streams {
		data.Streams[i].AltitudeM = altPtrs[i]
	}
}

func runStage1TrackEnrichment(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, skipStreamEnrichment bool, graphReader routing.GraphReader, skipGeo bool) {
	var enrichSettings *model.EnrichmentSettings
	if s, err := db.GetEnrichmentSettings(ctx, userID); err != nil {
		slog.Warn("stage1: could not load enrichment settings, running all geo modules",
			"user_id", userID, "error", err)
	} else {
		enrichSettings = s
	}

	geoSettings := allGeoEnabled()
	if enrichSettings != nil {
		geoSettings = geoSettingsFromModel(enrichSettings)
	}

	// Geo enrichment (peaks, settlements, forests, water, borders) — Go SQL, no NATS.
	// Skipped when caller sets skipGeo (e.g. scoped recompute without geo checkbox).
	if skipGeo {
		return
	}
	if data.HasGPS {
		if err := RunGeoEnrichment(ctx, db, activityID, geoSettings); err != nil {
			slog.Warn("stage1: geo enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
		}
	}

	if !skipStreamEnrichment {
		streamSettings := allStreamEnabled()
		if enrichSettings != nil {
			streamSettings = streamSettingsFromModel(enrichSettings)
		}
		if err := RunStreamEnrichment(ctx, db, userID, activityID, streamSettings); err != nil {
			slog.Warn("stage1: stream enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
		}
	}

	// Surface matching requires GPS track data and is skipped for virtual
	// activities and water sports.
	if !data.HasGPS || data.IsVirtual || isWaterSport(data.SportType) {
		return
	}
	trackSettings := enrichSettings
	if trackSettings == nil {
		trackSettings = defaultSurfaceTrackAnalysisSettings()
	}
	var surfStream []EnrichmentStreamPoint
	if !skipStreamEnrichment && graphReader != nil {
		surfStream, _ = getEnrichmentStream(ctx, db, userID, activityID)
	}
	if err := EnrichTrackAnalysis(ctx, db, activityID, trackSettings, graphReader, surfStream); err != nil {
		slog.Warn("stage1: surfaces enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
	}
}
