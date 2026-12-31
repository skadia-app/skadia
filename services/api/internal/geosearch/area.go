package geosearch

import "context"

// Area says where a result lies, so results of the same name can be told
// apart. Local results carry the administrative areas of the map data;
// online results carry what the online service returns, including postcode
// and, for a named building or point of interest, its street address.
type Area struct {
	Locality     string `json:"locality,omitempty"`
	Municipality string `json:"municipality,omitempty"`
	District     string `json:"district,omitempty"`
	State        string `json:"state,omitempty"`
	CountryCode  string `json:"country_code,omitempty"`
	Country      string `json:"country,omitempty"`
	Postcode     string `json:"postcode,omitempty"`
	Street       string `json:"street,omitempty"`
	Housenumber  string `json:"housenumber,omitempty"`
}

// AreaPoint is a point to describe. Street asks for the nearest settlement as
// locality, so a street shows the village it runs through.
type AreaPoint struct {
	Point
	Street bool
}

// LocalityCandidate is a settlement that a locality typed after a comma or a
// postcode can mean.
type LocalityCandidate struct {
	Name       string
	Subtype    string
	Lat, Lng   float64
	Population int64
	OsmID      int64
	DistanceM  *float64 // from the original search reference to the settlement geometry
	Object     MapObject
}

// LocalityCandidates are the settlements found for a locality name.
type LocalityCandidates struct {
	// Places are the settlements of the name.
	Places []LocalityCandidate
	// Exact reports whether Places have exactly the typed name; otherwise
	// they are the places of the only name that starts with it.
	Exact bool
	// Ambiguous reports that no settlement has the name and several names
	// start with it, so the locality cannot be resolved.
	Ambiguous bool
}

// AreaResolver looks up administrative areas for the search. It reads the
// boundary data, which the role of the search queries may not be allowed to
// read, so it runs on its own connection. Results of the search do not
// depend on it: without a resolver, or when it fails, results carry no area
// and a locality stays unresolved.
type AreaResolver interface {
	// LocalityCandidates returns the settlements named name (case
	// insensitive), or, when there are none, the settlements of the only
	// name that starts with name.
	LocalityCandidates(ctx context.Context, name string, near *Point) (LocalityCandidates, error)
	// LocalityArea returns the area the places cover, as WKB in EPSG:4326:
	// per place its municipality of the same name, or a circle around it.
	LocalityArea(ctx context.Context, places []LocalityCandidate) ([]byte, error)
	// Areas describes each point; the result has one entry per point, nil
	// when nothing is known about it.
	Areas(ctx context.Context, points []AreaPoint) ([]*Area, error)
	// CountryCode returns the ISO 3166-1 alpha-2 code of the country
	// containing p, or "" when unknown.
	CountryCode(ctx context.Context, p Point) (string, error)
}
