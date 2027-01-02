package routing

import "github.com/skadia-app/skadia/services/api/internal/routing/graph"

// A bike rating describes rideability more directly than a walking grade.
// It supersedes both the walking ceiling and the associated preference.
// Neither grade can make a via ferrata rideable.
func (c *preparedEdgeCosts) difficulty(hw uint8, tags1, tags2 uint64) (sac, mtb, visibility uint8, blocked bool) {
	if hw == graph.HighwaySteps && !c.allowSteps || hw == graph.HighwayViaFerrata && c.blocksViaFerrata(tags2) {
		return 0, 0, 0, true
	}
	sac, mtb = graph.DecodeSacScale(tags1), graph.DecodeMtbScale(tags1)
	if c.traveller == byBike {
		if graph.DecodeViaFerrataScale(tags2) != 0 {
			return 0, 0, 0, true
		}
		// Walking grades on forest roads describe the walking itinerary.
		// Bike grades still apply to every way, including a track.
		if mtb != 0 || hw == graph.HighwayTrack {
			sac = 0
		}
	}
	visibility = graph.DecodeTrailVisibility(tags2)
	// S0 is stored as 1, with zero reserved for an absent rating.
	blocked = ExceedsDifficulty(c.maxSac, int(sac)) || ExceedsDifficulty(c.maxMtb, int(mtb)-1) ||
		c.maxVisibility > 0 && int(visibility) > c.maxVisibility
	return
}
