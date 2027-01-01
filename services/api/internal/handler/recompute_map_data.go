package handler

import (
	"context"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// Places, surfaces and stops come from comparing the track with map data. The
// rule for whoever calculates a stored activity again:
//
//   - Without map data nobody calculates them. An empty result would replace a
//     stored one and pass for "there is nothing".
//   - Then results of another course of the track do not stay either: a trim, a
//     split or a merge asks for a rebuild, and whoever comes first, the rebuild
//     (ClearTrackResults) or somebody who builds a title or runs rules
//     (discardOutdatedMapResults), removes them all and leaves their rule sources
//     open. With map data the rebuild replaces them, and nobody removes them
//     before.
//   - Otherwise they stay as they are, also after smoothing single positions.

// hasMapData reports whether this server has the map data these results need.
// err means that the check failed; the caller must not go on then.
func (h *Handler) hasMapData(ctx context.Context) (bool, error) {
	return mapDataIn(h.detectCapabilitiesForGate(ctx))
}

func mapDataIn(caps capabilities.Capabilities) (bool, error) {
	reason := notAvailableReason(caps, capabilities.KeyGeoPOIEnrichment)
	if reason == capabilities.ReasonCheckFailed {
		return false, &featureUnavailableError{capabilities.KeyGeoPOIEnrichment, reason}
	}
	return reason == "", nil
}

// areasWithMapData returns the areas whose map data is in place right now.
// hasMapData is the rule for the server, but its answer can be a minute old and
// does not say where the data is. Work that follows a change of the map data
// asks here as well:
//
//   - A recompute after a map update, which areas still have theirs
//     (boxesWithMapData). planRecompute has asked hasMapData before. An old "no
//     map data" cannot cost it the event of a first import: the run is due ten
//     minutes after the first report at the earliest (tasks.EmitEvent).
//   - A backfill (activityBackfillReady): right after a removal an old answer
//     would let it replace results with empty ones.
func (h *Handler) areasWithMapData(ctx context.Context) ([]geodata.Area, error) {
	areas, err := geodata.ListAreas(dbaccount.System(ctx, dbaccount.Maps), h.DB.Pool)
	if err != nil {
		return nil, fmt.Errorf("list areas with map data: %w", err)
	}
	return slices.DeleteFunc(areas, func(a geodata.Area) bool { return !a.MapDataAvailable() }), nil
}

// discardOutdatedMapResults applies the second rule before a title is built or
// rules run. The caller holds the activity's post-process lock.
func (h *Handler) discardOutdatedMapResults(ctx context.Context, userID, activityID string, noMapData bool) error {
	if !noMapData {
		return nil
	}
	return h.DB.DiscardOutdatedMapResults(ctx, userID, activityID)
}

// refreshPlaces finds the places and surfaces of an activity again. Without map
// data it only settles an activity without GPS, which has none.
func (h *Handler) refreshPlaces(ctx context.Context, userID, activityID, sportType string, isVirtual, mapData bool) error {
	if !mapData {
		_, err := enrichment.SettlePlacesWithoutPositions(ctx, h.DB, userID, activityID)
		return err
	}
	return enrichment.RunImportGeo(ctx, h.DB, userID, activityID, sportType, isVirtual, h.TrackSources())
}
