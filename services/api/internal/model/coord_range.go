package model

// CoordRange is a part of a line, given by the indices of its first and last
// point. Neighbouring ranges share a point.
type CoordRange struct {
	From int `json:"from"`
	To   int `json:"to"`
}
