package graph

// bicycleAccess returns the access of bikes on a way, or AccessUnknown where
// the general access decides. Two values of the tag have a meaning of their
// own besides those in accessEnum:
//
//   - "dismount": riding is not allowed, walking next to the bike is. That is
//     what "no" means to the access rule on a way open to walkers.
//   - "use_sidepath": a cycle path runs alongside and has to be used. The road
//     still counts as open to the destination, because its cycle path may be
//     missing in the map data or may not be connected to it. A way made for
//     walkers or horses has no lane for bikes that the sign could be about, so
//     there the value counts as a missing tag.
//
// Neither of them opens a private way, not even for pushing the bike.
func bicycleAccess(t *RawTags) uint8 {
	general := accessEnum[t.Access]
	switch t.Bicycle {
	case "dismount":
		if general == AccessPrivate {
			return AccessPrivate
		}
		return AccessNo
	case "use_sidepath":
		if general == AccessNo || general == AccessPrivate || isWalkersWay(t.Highway) {
			return AccessUnknown
		}
		return AccessDestination
	default:
		return accessEnum[t.Bicycle]
	}
}

// isWalkersWay reports the kinds of way where bikes need a release of their own.
func isWalkersWay(highway string) bool {
	switch highwayEnum[highway] {
	case HighwayFootway, HighwayPedestrian, HighwayBridleway:
		return true
	default:
		return false
	}
}
