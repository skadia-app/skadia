package routing

import "github.com/skadia-app/skadia/services/api/internal/routing/graph"

// traveller is the one whose right to use a way is asked for.
type traveller uint8

const (
	onFoot traveller = iota
	byBike
	// onFootOrByBike may use what either of them may use. The distances to the
	// landmarks hold for every profile, so they must not leave out any way.
	onFootOrByBike
)

// wayUse is the answer to "may I use this way, in this direction, and how".
type wayUse uint8

const (
	wayClosed        wayUse = 0
	wayOpen          wayUse = 1
	wayToDestination wayUse = 2 // open only for those who have a destination there
	wayPushingBike   wayUse = 4 // may combine with wayToDestination
)

// useOf is the only place that interprets the access tags and one-way directions.
// The tag for the own way of travelling counts before the general access tag:
// bicycle=yes opens a way with access=private, bicycle=no closes one with access=yes.
//
// An unknown value counts as a missing one, because the tiles do not keep it.
// Customers pass like everybody else: a route cannot know who is one.
func (t traveller) useOf(tags1, tags2 uint64, mountainBike, unrideable, ignorePathBans bool) wayUse {
	highway := graph.DecodeHighway(tags1)
	// Motorways stay closed whatever their tags say.
	if highway == graph.HighwayMotorway || highway == graph.HighwayMotorwayLink {
		return wayClosed
	}
	// On a trunk road the general tag is meant for cars.
	trunk := highway == graph.HighwayTrunk || highway == graph.HighwayTrunkLink
	general := graph.DecodeAccess(tags1)
	foot := graph.DecodeFoot(tags1)
	walking := useByTags(foot, general, trunk)
	if t == onFoot {
		return walking
	}

	bicycle := graph.DecodeBicycle(tags1)
	// Never lift a closure for pedestrians. Customers count as ordinary
	// traffic elsewhere, but cannot justify an exception here.
	if t == byBike && ignorePathBans && walking == wayOpen && pathBan(tags1) &&
		foot != graph.AccessCustomers && general != graph.AccessCustomers {
		bicycle = graph.AccessUnknown
		if general == graph.AccessNo {
			general = graph.AccessUnknown
		}
	}
	riding := useByTags(bicycle, general, trunk)
	if t == onFootOrByBike {
		if walking == wayClosed && riding == wayClosed {
			return wayClosed
		}
		return wayOpen
	}
	if graph.DecodeIsReverse(tags1) && graph.DecodeOneway(tags1) && graph.DecodeOnewayBicycle(tags1) {
		return wayClosed
	}
	// The tag for bikes covers taking one aboard, so a ferry closed to bikes stays
	// closed to them where walkers may board.
	if highway == graph.HighwayFerry {
		return riding
	}
	// The stretch between a route point and the next node does not follow the one-way
	// direction. On a carriageway of a trunk road that is too dangerous, so one-way
	// trunk roads stay closed to bikes even where they are released.
	if trunk && graph.DecodeOneway(tags1) {
		return wayClosed
	}
	if bicycle == graph.AccessUnknown {
		// A general prohibition has the same effect as an explicit bicycle prohibition.
		bicycle = general
		riding = useWithoutBicycleTag(tags1, mountainBike, riding, walking)
	}
	if bicycle == graph.AccessNo || unrideable && riding != wayClosed {
		if trunk || walking == wayClosed || !hasRoomToWalk(highway, tags1, tags2) {
			return wayClosed
		}
		return pushingUse(riding, walking)
	}
	return riding
}

// pathBan is the complete list of ways on which a plain ban can be
// ignored. New kinds, unknown kinds and all roads stay outside this list.
func pathBan(tags1 uint64) bool {
	if !graph.DecodePlainBan(tags1) {
		return false
	}
	switch graph.DecodeHighway(tags1) {
	case graph.HighwayPath, graph.HighwayTrack, graph.HighwayFootway, graph.HighwayBridleway, graph.HighwayCycleway:
		return true
	}
	return false
}

// Only mountain bikes infer rideability from a trail rating (including S0).
// The rating cannot override a closure or an explicit bicycle tag.
func useWithoutBicycleTag(tags1 uint64, mountainBike bool, riding, walking wayUse) wayUse {
	switch graph.DecodeHighway(tags1) {
	case graph.HighwayFootway, graph.HighwayPedestrian, graph.HighwayBridleway:
		if walking == wayClosed || riding == wayClosed {
			return wayClosed
		}
		if !mountainBike || graph.DecodeMtbScale(tags1) == 0 {
			return pushingUse(riding, walking)
		}
	}
	return riding
}

// Pushing does not cancel a destination restriction on either mode.
func pushingUse(riding, walking wayUse) wayUse {
	return wayPushingBike | ((riding | walking) & wayToDestination)
}

func useByTags(own, general uint8, onlyIfReleased bool) wayUse {
	if onlyIfReleased && own != graph.AccessYes && own != graph.AccessDesignated && own != graph.AccessPermissive {
		return wayClosed
	}
	decisive := own
	if own == graph.AccessUnknown {
		decisive = general
	}
	switch decisive {
	case graph.AccessNo, graph.AccessPrivate:
		return wayClosed
	case graph.AccessDestination:
		return wayToDestination
	default:
		return wayOpen
	}
}

// hasRoomToWalk reports whether a bike can be pushed along a way that is open on
// foot. A main road closed to bikes is often a fast road or a tunnel, so it needs
// a sidewalk or an explicit release for walkers.
func hasRoomToWalk(highway uint8, tags1, tags2 uint64) bool {
	if highway > graph.HighwayTertiaryLink || graph.DecodeFoot(tags1) != graph.AccessUnknown {
		return true
	}
	sidewalk := graph.DecodeSidewalk(tags2)
	return sidewalk != 0 && sidewalk != graph.SidewalkNo
}
