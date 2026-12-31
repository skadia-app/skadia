package model

import (
	"maps"
	"slices"
)

// ActivityVisibilityLevels lists the values of Activity.Visibility, narrowest
// first.
var ActivityVisibilityLevels = []string{"private", "bekannte", "instanz", "federation", "public"}

// UnknownVisibilityOrigin in Activity.ManualFields: nobody recorded whether
// the user or a rule set the visibility.
const UnknownVisibilityOrigin = "unknown_visibility"

// NarrowestVisibility returns the narrowest of the given values of
// Activity.Visibility. An unknown value counts as private.
func NarrowestVisibility(first string, others ...string) string {
	level := visibilityLevel(first)
	for _, v := range others {
		level = min(level, visibilityLevel(v))
	}
	return ActivityVisibilityLevels[level]
}

func visibilityLevel(visibility string) int {
	return max(0, slices.Index(ActivityVisibilityLevels, visibility))
}

// CombineDataVisibility merges two Activity.DataVisibility maps: a value
// hidden in either stays hidden.
func CombineDataVisibility(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	maps.Copy(out, a)
	for key, visible := range b {
		if out[key] != false {
			out[key] = visible
		}
	}
	return out
}
