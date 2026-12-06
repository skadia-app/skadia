package activityutil

import "math"

// IsValidGPSCoord reports whether (lat, lng) is a finite WGS-84 coordinate
// outside the (0, 0) null-island GPS spike region.
func IsValidGPSCoord(lat, lng float64) bool {
	if math.IsNaN(lat) || math.IsNaN(lng) || math.IsInf(lat, 0) || math.IsInf(lng, 0) {
		return false
	}
	if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return false
	}
	if math.Abs(lat) < 0.001 && math.Abs(lng) < 0.001 {
		return false
	}
	return true
}
