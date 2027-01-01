package handler

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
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
