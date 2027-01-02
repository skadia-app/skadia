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
	wayClosed wayUse = iota
	wayOpen
	wayToDestination // open only for those who have a destination there
	wayPushingBike   // closed for riding, but open on foot
)

// useOf is the only place that interprets the access tags and one-way directions.
// The tag for the own way of travelling counts before the general access tag:
// bicycle=yes opens a way with access=private, bicycle=no closes one with access=yes.
//
// An unknown value counts as a missing one, because the tiles do not keep it.
// Customers pass like everybody else: a route cannot know who is one.
func (t traveller) useOf(tags1, tags2 uint64) wayUse {
	highway := graph.DecodeHighway(tags1)
	// Motorways stay closed whatever their tags say. Ferries are stored without a kind.
	if highway <= graph.HighwayMotorwayLink {
		return wayClosed
	}
	// On a trunk road the general tag is meant for cars.
	trunk := highway == graph.HighwayTrunk || highway == graph.HighwayTrunkLink
	general := graph.DecodeAccess(tags1)
	walking := useByTags(graph.DecodeFoot(tags1), general, trunk)
	if t == onFoot {
		return walking
	}

	bicycle := graph.DecodeBicycle(tags1)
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
	// The stretch between a route point and the next node does not follow the one-way
	// direction. On a carriageway of a trunk road that is too dangerous, so one-way
	// trunk roads stay closed to bikes even where they are released.
	if trunk && graph.DecodeOneway(tags1) {
		return wayClosed
	}
	if bicycle == graph.AccessNo && walking != wayClosed && !trunk && hasRoomToWalk(highway, tags1, tags2) {
		return wayPushingBike
	}
	return riding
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
