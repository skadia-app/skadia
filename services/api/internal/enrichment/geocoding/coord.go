package geocoding

import "math"

// roundCoordSQL rounds the SQL expression v, a lat or lng, to 3 decimal places,
// halves away from zero. The resulting grid resolution depends on latitude: 3
// decimal places correspond to approximately 75–111 m (≈111 m at the equator,
// ≈55 m at 60°N because a degree of longitude shrinks with cos(lat)).
// Privacy-disclaimer UIs should therefore quote the range ("~75–110 m"), not a
// single "~100 m" figure.
//
// OutsideZones rounds and checks a position in one statement. This is the only
// rounding: requests, cache keys and logs use its result as it is.
func roundCoordSQL(v string) string {
	return "sign(" + v + ") * floor(abs(" + v + ") * 1000 + 0.5) / 1000"
}

// cacheKey returns the integer (lat_key, lng_key) used as PK in
// reverse_geocode_cache for a rounded coordinate: thousandths of a degree.
func cacheKey(v float64) int {
	return int(math.Round(v * 1000))
}
