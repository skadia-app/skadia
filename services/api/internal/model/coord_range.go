package model

// CoordRange is a range of coordinate indices in a sampled track.
type CoordRange struct {
	From int `json:"from"`
	To   int `json:"to"`
}
