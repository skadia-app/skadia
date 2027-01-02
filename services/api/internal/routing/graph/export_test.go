package graph

// ApplyDetails lets the tests of this package ask the router what it makes of
// the details of a way.
func (t *RawTags) ApplyDetails(d map[string]string) { t.applyDetails(d) }
