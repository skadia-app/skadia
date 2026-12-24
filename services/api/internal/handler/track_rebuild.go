package handler

import (
	"context"
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// rebuildTrackResults renews what follows from the part of the recording the
// activity shows: the track, the heatmap, the places, the surfaces and the
// lifts. Results that no later step replaces are removed first, because they
// can come from points that are no longer shown. Without a track that is all.
// Lifts the user confirmed stay confirmed if the detection finds them again.
//
// The caller holds the activity's post-process lock and recalculates the other
// derived results afterwards, also after an error. It gets the activity as it
// is now and the segments that had efforts before.
func (h *Handler) rebuildTrackResults(ctx context.Context, it database.DerivedRecomputeItem, userID string) (*model.Activity, []string, error) {
	activityID := it.ActivityID
	r := activityRecompute{h: h, activityID: activityID, userID: userID, bulk: it.Bulk}
	segments, err := h.DB.GetAffectedSegmentIDs(ctx, activityID, true)
	if err != nil {
		return nil, nil, err
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true,
		"geo", "summits", "borders", "surfaces", "ascents", "intervals", "stops", "segments", "laps"); err != nil {
		return nil, segments, err
	}
	if err := h.DB.RebuildShownTrack(ctx, activityID, userID); err != nil {
		return nil, segments, fmt.Errorf("rebuild track: %w", err)
	}
	if err := h.DB.ClearTrackResults(ctx, userID, activityID); err != nil {
		return nil, segments, err
	}
	act, err := r.reload(ctx)
	if err != nil {
		return nil, segments, fmt.Errorf("reload activity: %w", err)
	}

	var errs []error
	step := func(name string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	step("heatmap", h.DB.RebuildActivityHeatmapAtomic(ctx, userID, activityID))
	step("lifts", r.rebuildLifts(ctx, act))
	if !act.HasGPS {
		err := h.DB.RetireActivitySegments(ctx, userID, activityID)
		if err == nil {
			err = r.markSourcesReady(ctx, "segments", "laps")
		}
		step("segments", err)
	}

	err = enrichment.RefreshImportLocations(ctx, h.DB, userID, activityID, storedEnrichmentData(act), h.Stage1Deps)
	if err == nil {
		err = r.markSourcesReady(ctx, "geo")
	}
	step("locations", err)
	if act.HasGPS {
		var gr routing.GraphReader
		if h.GraphManager != nil {
			gr = h.GraphManager.Reader()
		}
		step("places", enrichment.RunImportGeo(ctx, h.DB, userID, activityID, act.SportType, act.IsVirtual, gr))
	}
	step("countries", h.DB.RefreshActivityVisitedCountries(ctx, activityID))
	return act, segments, errors.Join(errs...)
}

// rebuildLifts detects the lifts again and checks the totals against them. It
// leaves the "totals" rule source alone: a crash in between must not block the
// next attempt.
func (r *activityRecompute) rebuildLifts(ctx context.Context, act *model.Activity) error {
	// The lifts outside the shown part are gone, whether or not a detection follows.
	if err := r.h.DB.RecomputeLiftStats(ctx, r.userID, r.activityID); err != nil {
		return err
	}
	settings, err := r.h.DB.GetEnrichmentSettings(ctx, r.userID)
	if err != nil {
		return err
	}
	if act.HasGPS && settings.EnableLiftDetection {
		return enrichment.RunStreamEnrichment(ctx, r.h.DB, r.userID, r.activityID, enrichment.StreamEnrichmentSettings{
			EnableLiftDetection: true,
			ForceDisableOSMSnap: r.h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyOSMLiftSnap) != "",
			FailOnModuleError:   true,
			ReplaceLifts:        true,
			DerivedFollows:      true,
			Bulk:                r.bulk,
		})
	}
	_, err = r.h.DB.ApplyActivityTotals(ctx, r.activityID, database.TotalsOptions{
		ExistingOnly: true, Bulk: r.bulk, DerivedFollows: true,
	})
	return err
}
