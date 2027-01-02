package graph

// wayDetails holds the tags of a way that have no column of their own. The
// import keeps them as they are; what they mean for the routing tiles is
// decided here, so that a better rule needs new tiles but no new import. Map
// data from an earlier import has none of them.
type wayDetails map[string]string

// applyDetails adds what the details say to the tags of the way.
func (t *RawTags) applyDetails(d wayDetails) {
	t.Vehicle = d["vehicle"]
	if d["motorroad"] == "yes" {
		// Closed by law, whatever other tags of the way release.
		t.Bicycle, t.Foot = "no", "no"
	}
}
