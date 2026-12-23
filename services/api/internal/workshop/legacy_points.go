package workshop

// LegacyPointRotation is the rotation a review point is about, as the older
// records describe it. Its settings can be used to set it up again.
type LegacyPointRotation struct {
	ID        string            `json:"id"`
	Name      string            `json:"name,omitempty"`
	MemberIDs []string          `json:"memberIds"`
	Interval  *RotationInterval `json:"interval,omitempty"`
	// PartID names the member the point is about, if it is about one.
	PartID string `json:"partId,omitempty"`
}

// LegacyUnfitPlace names a part recorded where its type does not go, such as a
// bike part on shoes. The takeover keeps the place and its usage; correcting
// one of the types or stating another place settles the point.
const LegacyUnfitPlace = "unfit_place"
