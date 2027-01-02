package model

// SharedMapSummary says how much of the owner's map others may see.
type SharedMapSummary struct {
	Total  int `json:"total"`  // trips on the owner's map with the filters
	Shared int `json:"shared"` // those of them that others may see
}
