package enrichment

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

const reEnrichWorkers = 3

// ReEnrichBatch re-runs selected enrichment modules for a list of activities.
// Each activity is processed independently: each module does its own DELETE +
// INSERT internally. On failure the module logs the error and continues.
//
// Three parallel workers process activities concurrently. For geo modules,
// geoEnrichSem (capacity=1) ensures only one activity runs heavy PostGIS
// operations at a time — other workers load streams in the meantime.
func ReEnrichBatch(ctx context.Context, db *database.DB, events event.AnalyticsInvalidator,
	userID string, modules, activityIDs []string, jobID string, graphReader routing.GraphReader) {

	total := len(activityIDs)
	var processed, errors atomic.Int64

	// Load enrichment settings once
	var enrichSettings *model.EnrichmentSettings
	if s, err := db.GetEnrichmentSettings(ctx, userID); err == nil {
		enrichSettings = s
	}

	sem := make(chan struct{}, reEnrichWorkers)
	var wg sync.WaitGroup
	var segments database.SegmentCollector
	refreshSegments := func() {
		if err := segments.Refresh(ctx, db); err != nil {
			slog.Warn("re-enrich: refresh of the segments failed", "user_id", userID, "error", err)
		}
	}

	for _, actID := range activityIDs {
		select {
		case <-ctx.Done():
			wg.Wait()
			refreshSegments()
			_ = db.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, true, "aborted: shutdown")
			return
		case sem <- struct{}{}:
		}

		wg.Go(func() {
			defer func() { <-sem }()

			if err := reEnrichActivity(ctx, db, userID, actID, modules, enrichSettings, graphReader, &segments); err != nil {
				slog.Error("re-enrich: activity failed",
					"activity_id", actID, "error", err)
				errors.Add(1)
			} else {
				processed.Add(1)
			}

			// Progress update every 5 activities
			done := processed.Load() + errors.Load()
			if done%5 == 0 || done == int64(total) {
				_ = db.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, done)
			}
		})
	}

	wg.Wait()
	refreshSegments()

	// Finalize
	hasErrors := errors.Load() > 0
	errMsg := ""
	if hasErrors {
		errMsg = fmt.Sprintf("%d/%d activities had errors", errors.Load(), total)
	}
	_ = db.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, hasErrors, errMsg)
	_ = db.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(total))

	// Single analytics invalidation (Signatur: string, NICHT struct!)
	if events != nil {
		if err := events.PublishAnalyticsInvalidate(userID); err != nil {
			slog.Warn("re-enrich analytics invalidate failed", "user_id", userID, "error", err)
		}
	}

	slog.Info("re-enrich: batch complete",
		"user_id", userID,
		"total", total,
		"processed", processed.Load(),
		"errors", errors.Load(),
	)
}

// reEnrichActivity processes a single activity: runs the requested modules.
// Each module is self-contained — it deletes its own old data before inserting
// new data. No pre-delete step is needed here.
func reEnrichActivity(ctx context.Context, db *database.DB, userID, activityID string,
	modules []string, settings *model.EnrichmentSettings, graphReader routing.GraphReader, segments *database.SegmentCollector) error {

	// Determine which module types are requested
	hasStream := containsAny(modules, "ascents", "stops", "intervals")
	hasGeo := containsAny(modules, "summits", "settlements", "forests", "water", "borders")

	// Load stream once if needed
	var stream []EnrichmentStreamPoint
	if hasStream {
		var err error
		stream, err = getEnrichmentStream(ctx, db, userID, activityID)
		if err != nil {
			return fmt.Errorf("load stream: %w", err)
		}
	}

	// Build settings gates
	geoSettings := allGeoEnabled()
	streamSettings := allStreamEnabled()
	if settings != nil {
		geoSettings = geoSettingsFromModel(settings)
		streamSettings = streamSettingsFromModel(settings)
	}

	// KEIN separates deleteModuleData hier!
	// Jedes Modul macht intern DELETE + INSERT (stops sogar in einer TX).
	// Ein separates DELETE vor dem Modul-Aufruf wuerde bei Crash zwischen
	// DELETE und Modul-Start zu Datenverlust fuehren (alte Daten weg, neue
	// nicht da). Stattdessen: Module sind self-contained — sie loeschen
	// ihre eigenen alten Daten als ersten Schritt ihres Laufs.

	// Run stream modules — skip entirely for water-category sports (diving, swimming, etc.)
	// where altitude/speed data is meaningless underwater.
	waterSport := false
	if hasStream {
		if act, err := db.GetActivity(ctx, activityID); err == nil {
			waterSport = isWaterSport(act.SportType)
		}
	}

	if hasStream && len(stream) > 0 && !waterSport {
		// Lift detection reads the stored stream and runs before the other
		// modules (as in RunStreamEnrichment): its result is a check input,
		// so the totals are re-evaluated first, and stops, ascents and
		// intervals then read the effective stream.
		if slices.Contains(modules, "lifts") && streamSettings.EnableLiftDetection {
			// Use pre-loaded settings (avoids one SELECT per activity).
			// Activity override pointers are resolved inside detectStreamLifts
			// after GetActivity (which the core runs for sport-type gating).
			liftSettings := settings
			if liftSettings == nil {
				// Fallback: load settings inline when the bulk caller did not supply them.
				if s, err := db.GetEnrichmentSettings(ctx, userID); err == nil {
					liftSettings = s
				}
			}
			if liftSettings != nil {
				if _, err := detectStreamLifts(ctx, db, userID, activityID, stream, liftRun{segments: segments}, liftSettings); err != nil {
					slog.Warn("re-enrich: lifts failed", "activity_id", activityID, "error", err)
				}
				// Failure is already logged inside reevaluateTotalsAfterLifts.
				_, _ = reevaluateTotalsAfterLifts(ctx, db, activityID, true, false)
			}
		}

		effective, err := effectiveEnrichmentStream(ctx, db, activityID, stream)
		if err != nil {
			return fmt.Errorf("load effective stream: %w", err)
		}
		for _, m := range modules {
			switch m {
			case "stops":
				if streamSettings.EnableStopDetection {
					if err := enrichStreamStops(ctx, db, userID, activityID, effective); err != nil {
						slog.Warn("re-enrich: stops failed", "activity_id", activityID, "error", err)
					}
				}
			case "ascents":
				if streamSettings.EnableAscentDetection {
					if err := enrichStreamAscents(ctx, db, userID, activityID, effective); err != nil {
						slog.Warn("re-enrich: ascents failed", "activity_id", activityID, "error", err)
					}
				}
			case "intervals":
				if streamSettings.EnableIntervalDetection {
					if err := enrichStreamIntervals(ctx, db, userID, activityID, effective); err != nil {
						slog.Warn("re-enrich: intervals failed", "activity_id", activityID, "error", err)
					}
				}
			}
		}
	}

	// Run geo modules via RunGeoEnrichment which manages geoEnrichSem internally
	if hasGeo {
		if err := RunGeoEnrichment(ctx, db, activityID, geoSettings); err != nil {
			slog.Warn("re-enrich: geo enrichment failed", "activity_id", activityID, "error", err)
		}
		if err := db.RefreshActivityVisitedCountries(ctx, activityID); err != nil {
			slog.Warn("re-enrich: refresh visited countries failed", "activity_id", activityID, "error", err)
		}
	}

	// Surfaces — separated from RunGeoEnrichment, has its own orchestration.
	if containsAny(modules, "surfaces") {
		// Skip surface detection for virtual/indoor activities and water sports —
		// OSM road surface matching produces nonsensical results for these.
		// Gate logic is shared via ShouldEnrichSurfaces (enrichment/gates.go).
		shouldRun := false
		if act, err := db.GetActivity(ctx, activityID); err == nil {
			shouldRun = ShouldEnrichSurfaces(act)
		}
		if shouldRun {
			trackSettings := defaultSurfaceTrackAnalysisSettings()
			if settings != nil {
				// A copy: the workers of a batch share settings.
				own := *settings
				trackSettings = &own
			}
			// User explicitly requested surfaces reprocess — force both gates
			// regardless of stored preference. Mirrors handler/recompute_enrichment.go for
			// the merged surfaces+scales toggle UX (legacy split would otherwise
			// no-op silently for users with stored enable_surface_detection=false
			// or enable_difficulty_scales=false).
			trackSettings.EnableSurfaceDetection = true
			trackSettings.EnableDifficultyScales = true
			var surfStream []EnrichmentStreamPoint
			if graphReader != nil {
				if stream == nil {
					stream, _ = getEnrichmentStream(ctx, db, userID, activityID)
				}
				surfStream = stream
			}
			if err := EnrichTrackAnalysis(ctx, db, activityID, trackSettings, graphReader, surfStream); err != nil {
				slog.Warn("re-enrich: surfaces failed", "activity_id", activityID, "error", err)
			}
		}
	}

	return nil
}

// containsAny reports whether slice contains any of the given values.
func containsAny(slice []string, values ...string) bool {
	for _, v := range values {
		if slices.Contains(slice, v) {
			return true
		}
	}
	return false
}
