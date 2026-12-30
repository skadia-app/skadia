package enrichment

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// RunStage1 executes synchronous enrichment for an activity after upload.
// This includes time-of-day, intensity, round-trip detection, and autotags.
// When asyncWeather is true, the weather fetch runs in a background goroutine so it
// does not block the import path (tags are applied later by automation rules).
// When skipStreamEnrichment is true, RunStreamEnrichment is NOT called — the caller is
// responsible for calling it separately after streams have been written to the DB
// (import path: activity_streams is empty until InsertStreams completes in Phase 1).
func RunStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, asyncWeather bool, skipStreamEnrichment bool, graphReader routing.GraphReader, skipGeo bool, deps *Stage1Deps) {
	_ = runStage1(ctx, db, userID, activityID, data, asyncWeather, skipStreamEnrichment, graphReader, skipGeo, deps, stage1Standalone)
}

// RunImportStage1 prepares only the scalar data. The caller coordinates
// weather, streams and geo after the track and import rules have committed.
func RunImportStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return runStage1(ctx, db, userID, activityID, data, false, true, nil, true, deps, stage1Import)
}

// RunFusionStage1 determines light, intensity and system tags of a merged
// activity. The merge has set the time zone, and the recompute of its recording
// provides everything else; only without GPS the place names come from here,
// because a location set by hand is not part of the recording. The caller
// fetches weather synchronously before running enrichment rules.
func RunFusionStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return runStage1(ctx, db, userID, activityID, data, false, true, nil, true, deps, stage1Fusion)
}

type stage1Mode uint8

const (
	stage1Standalone stage1Mode = iota
	stage1Import
	stage1Fusion
)

func runStage1(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, asyncWeather bool, skipStreamEnrichment bool, graphReader routing.GraphReader, skipGeo bool, deps *Stage1Deps, mode stage1Mode) error {
	coordinated := mode != stage1Standalone
	weatherFetcher, geocoder := resolveStage1Deps(deps)
	fields := newStage1Fields(mode)
	var sourceErr error

	// Load user profile for HR-based calculations
	profile, profileErr := db.GetUserProfile(ctx, userID)
	if profileErr != nil {
		slog.Warn("stage1: could not load user profile", "user_id", userID, "error", profileErr)
		profile = &model.UserProfile{}
		sourceErr = profileErr
	}

	addLightFields(fields, data)

	if mode != stage1Fusion {
		if err := addStage1Timezone(ctx, db, activityID, data, fields); err != nil {
			sourceErr = errors.Join(sourceErr, err)
		}
	}
	addStage1TRIMP(fields, data, profile, mode)

	if mode != stage1Fusion {
		maps.Copy(fields, PowerRatioFields(data.AvgPowerW, data.NormalizedPowerW, data.AvgHeartRate))
	}

	if err := addStage1Decoupling(ctx, db, activityID, data, fields); err != nil {
		sourceErr = errors.Join(sourceErr, err)
	}
	if err := addStage1Intensity(ctx, db, userID, activityID, data, profile, profileErr, fields); err != nil {
		sourceErr = errors.Join(sourceErr, err)
	}
	correctStage1DEM(ctx, activityID, data)

	if mode == stage1Standalone || mode == stage1Fusion && !data.HasGPS {
		_ = addLocationFields(ctx, db, userID, data, geocoder, fields)
	}

	if mode == stage1Standalone {
		runStage1Weather(ctx, db, userID, activityID, data, asyncWeather, weatherFetcher)
	}
	addStage1Title(ctx, db, activityID, data, fields)

	customAutoTags, systemTagPlan := collectStage1AutoTags(data, fields)

	if len(fields) == 0 && len(customAutoTags) == 0 && len(systemTagPlan) == 0 {
		return sourceErr
	}

	// Atomic system-modifier-tag block. The whole sequence runs inside
	// WithSystemModifierTagSyncSuspended so:
	//  - the BEFORE UPDATE trigger does not perform Direction-B/C/D writes
	//    per row (resync repairs once at commit instead);
	//  - any failure in the middle rolls back every write — modifier flags,
	//    activities.tags and activity_tags cannot end up partially applied
	//    as they previously could under the fire-and-forget best-effort
	//    pattern.
	if err := runStage1ModifierTagBlock(ctx, db, activityID, userID, fields, customAutoTags, systemTagPlan); err != nil {
		slog.Error("stage1 modifier tag block failed", "activity_id", activityID, "error", err)
		resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = db.Pool.Exec(resetCtx,
			`UPDATE activities SET enrichment_status = 'pending' WHERE id = $1 AND enrichment_status = 'running'`,
			activityID)
		return err
	}
	if coordinated {
		return sourceErr
	}

	runStage1TrackEnrichment(ctx, db, userID, activityID, data, skipStreamEnrichment, graphReader, skipGeo)

	return sourceErr
}

func newStage1Fields(mode stage1Mode) map[string]any {
	fields := make(map[string]any)
	if mode == stage1Import {
		// Retire missing measurements from the previous recording, too.
		for _, field := range []string{"intensity", "time_of_day", "sunrise_at", "sunset_at", "efficiency_factor", "variability_index", "aerobic_decoupling"} {
			fields[field] = nil
		}
	}
	return fields
}

func addStage1Title(ctx context.Context, db *database.DB, activityID string, data *model.ActivityData, fields map[string]any) {
	// Title from source file (e.g. GPX <metadata><name> / <trk><name>)
	if data.Title != "" {
		existing, err := db.GetActivity(ctx, activityID)
		if err != nil {
			slog.Warn("stage1: load existing title state failed", "activity_id", activityID, "error", err)
		}
		if err == nil && existing != nil && !existing.TitleIsManual {
			fields["title"] = data.Title
		}
	}
}
