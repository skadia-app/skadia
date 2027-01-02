package graph

// wayDetails holds the tags of a way that have no column of their own. The
// import keeps them as they are; what they mean for the routing tiles is
// decided here, so that a better rule needs new tiles but no new import. Map
// data from an earlier import has none of them.
type wayDetails map[string]string

// applyDetails adds what the details say to the tags of the way.
func (t *RawTags) applyDetails(d wayDetails) {
	t.Vehicle = d["vehicle"]
	t.plainBan = t.hasPlainBan(d)
	// A way marked or built for mountain bikes is as good as a route for them.
	if d["mtb"] == "designated" || d["mtb:scale:imba"] != "" {
		t.MtbRoute = true
	}
	t.applyOneway(d)
	if d["motorroad"] == "yes" {
		// Closed by law, whatever other tags of the way release.
		t.Bicycle, t.Foot = "no", "no"
	}
}

// applyOneway works out the directions in which bikes and walkers may go. The
// direction for bikes decides about the direction of the geometry, because the
// general one only restricts cars besides them.
func (t *RawTags) applyOneway(d wayDetails) {
	t.Oneway = t.Oneway || t.OnewayReverse
	t.SingleDirection = t.Oneway && isStrictOneway(t.Highway)
	if !t.SingleDirection {
		t.applyBikeOneway(d["oneway:bicycle"], d["oneway:mtb"])
	}

	// A tile has no direction for walkers alone. Where they have one, it counts
	// for everybody, unless bikes may ride the other way, too. Then the bikes
	// keep their directions, and the way is closed to walkers.
	foot := d["oneway:foot"]
	if foot != "yes" && foot != "-1" {
		return
	}
	reverse := foot == "-1"
	against := t.OnewayBicycle && t.OnewayReverse != reverse
	bothWays := !t.OnewayBicycle && (d["oneway:bicycle"] == "no" || accessEnum[t.Bicycle] != AccessUnknown)
	if (against || bothWays) && t.openToRiding() {
		t.Foot = "no"
		return
	}
	t.Oneway, t.OnewayBicycle, t.OnewayReverse, t.SingleDirection = true, true, reverse, true
}

// applyBikeOneway follows the one-way tags for all bikes and for mountain
// bikes. The tiles know no kinds of bikes. The tag for mountain bikes therefore
// counts for all of them, but only as a restriction on a way that is free in
// both directions: nothing else may be turned or opened by it.
func (t *RawTags) applyBikeOneway(bike, mtb string) {
	if bike != "yes" && bike != "-1" && bike != "no" && !t.Oneway && mtb != "no" {
		bike = mtb
	}
	switch bike {
	case "yes", "-1":
		t.Oneway, t.OnewayBicycle, t.OnewayReverse = true, true, bike == "-1"
	case "no":
		t.OnewayBicycle = false
	}
}
