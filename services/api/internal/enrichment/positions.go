package enrichment

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// positionSources are the rule sources whose results need positions.
var positionSources = []string{"stops", "summits", "borders", "surfaces", "laps", "segments", "lift"}

// placeSources are those of the detections that compare the track with map data.
var placeSources = []string{"summits", "borders", "surfaces"}

// detectionTarget loads the activity a detection is to run for, nil if the user
// has no such activity. A multisport parent has no recording of its own: what its
// legs have is unknown there, so no detection may say that it has none.
func detectionTarget(ctx context.Context, db *database.DB, userID, activityID string) (act *model.Activity, parent bool, err error) {
	act, err = db.GetActivity(ctx, activityID)
	if err != nil || act == nil || act.UserID != userID {
		return nil, false, err
	}
	parent, err = db.IsMultisportParent(ctx, activityID)
	return act, parent, err
}

// SettleWithoutPositions is the first step of a detection that needs positions
// and feeds the given rule sources. It reports whether there is nothing to
// detect. For an activity without GPS it then has removed the results of the
// detection, which can come from an earlier recording, and made the sources
// available. Lifts are not among them: only RunStreamEnrichment removes them,
// because the totals follow from them.
func SettleWithoutPositions(ctx context.Context, db *database.DB, userID, activityID string, sources ...string) (settled bool, err error) {
	if slices.Contains(sources, "lift") {
		return false, errors.New("lifts are removed by the stream enrichment only")
	}
	act, parent, err := detectionTarget(ctx, db, userID, activityID)
	if err != nil {
		return false, err
	}
	if act == nil || parent {
		return true, nil
	}
	if act.HasGPS {
		return false, nil
	}
	return true, settleWithoutPositions(ctx, db, userID, activityID, StreamEnrichmentSettings{PublishRuleSources: true}, sources)
}

// SettlePlacesWithoutPositions is SettleWithoutPositions for places and surfaces.
func SettlePlacesWithoutPositions(ctx context.Context, db *database.DB, userID, activityID string) (settled bool, err error) {
	return SettleWithoutPositions(ctx, db, userID, activityID, placeSources...)
}

// settleWithoutPositions removes what feeds the given sources (positionSources)
// from an activity without GPS. It is certain that there is nothing to detect,
// whatever the sport and the settings. What cannot be removed keeps its sources
// unavailable and does not hold back the others.
func settleWithoutPositions(ctx context.Context, db *database.DB, userID, activityID string, settings StreamEnrichmentSettings, sources []string) error {
	var ready, tables []string
	var errs []error
	for _, source := range sources {
		if source != "segments" && source != "lift" {
			tables = append(tables, source)
		}
	}
	if len(tables) > 0 {
		cleared, err := db.ClearPositionResults(ctx, userID, activityID, tables...)
		if err == nil && !cleared {
			return nil // Deleted or replaced by a recording with GPS meanwhile.
		}
		if err != nil {
			errs = append(errs, err)
		} else {
			ready = append(ready, tables...)
		}
	}
	if slices.Contains(sources, "segments") {
		if err := db.RetireActivitySegments(ctx, userID, activityID); err != nil {
			errs = append(errs, err)
		} else {
			ready = append(ready, "segments")
		}
	}
	if slices.Contains(sources, "lift") {
		// A caller that recomputes what follows from the totals decides on
		// their sources itself.
		lifts := settings
		lifts.PublishRuleSources = settings.PublishRuleSources && !settings.DerivedFollows
		if err := ClearLifts(ctx, db, userID, activityID, lifts); err != nil {
			errs = append(errs, fmt.Errorf("remove lifts: %w", err))
		} else {
			ready = append(ready, "lift")
		}
	}
	return errors.Join(append(errs, publishDetections(ctx, db, userID, activityID, settings, ready...))...)
}

// PointSources returns the rule sources of the detections that also run without
// GPS, as far as the settings and the sport allow them. What does not run leaves
// its source as it is.
func (s StreamEnrichmentSettings) PointSources(sportType string) []string {
	var sources []string
	if isWaterSport(sportType) {
		return sources
	}
	if s.EnableAscentDetection {
		sources = append(sources, "ascents")
	}
	if s.EnableIntervalDetection {
		sources = append(sources, "intervals")
	}
	return sources
}

// isWaterSport tells whether a sport has no stream detection: altitude and speed
// mean nothing or are zero in and under water.
func isWaterSport(sportType string) bool {
	def, ok := sport.GetSportDef(sportType)
	return ok && def.CategoryKey == "water"
}

// settleWithoutPoints removes the climbs and intervals of an activity without
// GPS and without any stored point. There is nothing to detect them in.
func settleWithoutPoints(ctx context.Context, db *database.DB, userID, activityID string, settings StreamEnrichmentSettings) error {
	if err := db.ClearPointResults(ctx, userID, activityID); err != nil {
		return err
	}
	return publishDetections(ctx, db, userID, activityID, settings, "ascents", "intervals")
}

func publishDetections(ctx context.Context, db *database.DB, userID, activityID string, settings StreamEnrichmentSettings, sources ...string) error {
	if !settings.PublishRuleSources || len(sources) == 0 {
		return nil
	}
	return db.SetRuleSourcesUnavailable(ctx, userID, activityID, false, sources...)
}
