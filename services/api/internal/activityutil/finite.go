package activityutil

import "math"

// IsFinite reports whether v is neither NaN nor ±Inf. Text formats parse
// "NaN" and "Infinity" as floats; parsers treat such values as absent.
func IsFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// FiniteValue returns v, or 0 (an absent total) when v is not finite.
func FiniteValue(v float64) float64 {
	if !IsFinite(v) {
		return 0
	}
	return v
}

// FinitePtr returns a copy of *p, or nil when p is nil or not finite.
func FinitePtr(p *float64) *float64 {
	if p == nil || !IsFinite(*p) {
		return nil
	}
	v := *p
	return &v
}
