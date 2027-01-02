package graph

import "cmp"

// bicycleAccess returns the access of bikes on a way, or AccessUnknown where
// the general access decides. Two values of the tag have a meaning of their
// own besides those in accessEnum:
//
//   - "dismount": riding is not allowed, walking next to the bike is. That is
//     what "no" means to the access rule on a way open to walkers.
//     On a ferry it means taking the bike aboard, which is all a bike does there,
//     so it is as open as to walkers.
//   - "use_sidepath": a cycle path runs alongside and has to be used. The road
//     still counts as open to the destination, because its cycle path may be
//     missing in the map data or may not be connected to it. A way made for
//     walkers or horses has no lane for bikes that the sign could be about, so
//     there the value counts as a missing tag.
//
// Neither of them opens a private way, not even for pushing the bike.
//
// Without a value for bikes that is understood, the tag for all vehicles can
// close the way. It never opens one: "vehicle=yes" says nothing about bikes
// that the general access would not say, too.
func bicycleAccess(t *RawTags) uint8 {
	closed := AccessNo
	if t.Access == "private" || t.Vehicle == "private" {
		closed = AccessPrivate
	}
	own := accessEnum[t.Bicycle]
	switch {
	case own != AccessUnknown:
		return own
	case t.Bicycle == "dismount" && t.Highway == "ferry" && closed == AccessNo:
		return cmp.Or(accessEnum[t.Foot], accessEnum[t.Access], AccessYes)
	case t.Bicycle == "dismount", isClosure(t.Vehicle):
		return closed
	case t.Bicycle == "use_sidepath" && !isClosure(t.Access) && !isWalkersWay(t.Highway):
		return AccessDestination
	default:
		return AccessUnknown
	}
}

// hasPlainBan records only an effective, unambiguous "no". Check before
// packing: private vehicle access can disappear behind bicycle=no, and
// dismount and motor roads would become indistinguishable from bans.
func (t *RawTags) hasPlainBan(d wayDetails) bool {
	if d["ban_candidate"] != "1" || d["motorroad"] != "" && d["motorroad"] != "no" || t.ViaFerrataScale != "" {
		return false
	}
	// A direction for walkers can replace the direction for a closed
	// path in applyOneway. The original bike direction is then lost.
	if d["oneway:foot"] == "yes" || d["oneway:foot"] == "-1" {
		return false
	}
	for _, v := range [...]string{t.Access, t.Vehicle, t.Bicycle, t.Foot} {
		switch accessEnum[v] {
		case AccessPrivate, AccessCustomers, AccessDestination:
			return false
		case AccessUnknown:
			if v != "" {
				return false
			}
		}
	}
	if t.SacScale != "" && sacScaleEnum[t.SacScale] == 0 || t.MtbScale != "" && ParseMtbScale(t.MtbScale) == 0 ||
		t.MtbScaleUphill != "" && ParseMtbScale(t.MtbScaleUphill) == 0 || t.Smoothness != "" && smoothnessEnum[t.Smoothness] == 0 ||
		t.TrailVisibility != "" && trailVisibilityEnum[t.TrailVisibility] == 0 {
		return false
	}
	return !t.openToRiding()
}

// openToRiding reports whether the access tags let bikes ride on the way.
func (t *RawTags) openToRiding() bool {
	switch bicycleAccess(t) {
	case AccessNo, AccessPrivate:
		return false
	case AccessUnknown:
		return !isClosure(t.Access)
	default:
		return true
	}
}

// isClosure reports an access value that closes the way.
func isClosure(value string) bool { return value == "no" || value == "private" }

// isWalkersWay reports the kinds of way where bikes need a release of their own.
func isWalkersWay(highway string) bool {
	switch highwayEnum[highway] {
	case HighwayFootway, HighwayPedestrian, HighwayBridleway:
		return true
	default:
		return false
	}
}
