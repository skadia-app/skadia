package handler

import "github.com/skadia-app/skadia/services/api/internal/capabilities"

// mapDataIn reports whether caps have the map data that places, surfaces and
// stops need. err means that the check failed; the caller must not go on then.
func mapDataIn(caps capabilities.Capabilities) (bool, error) {
	reason := notAvailableReason(caps, capabilities.KeyGeoPOIEnrichment)
	if reason == capabilities.ReasonCheckFailed {
		return false, &featureUnavailableError{capabilities.KeyGeoPOIEnrichment, reason}
	}
	return reason == "", nil
}
