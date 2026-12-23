package workshop

// LegacyReference names an imported record. Kind is its source table.
type LegacyReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
