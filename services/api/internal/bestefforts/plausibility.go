package bestefforts

// paceLimit bounds the distance or ascent that is possible within a time: a
// short reserve that can be spent at any pace, plus a pace that can be
// sustained. The zero value sets no limit.
type paceLimit struct {
	reserveM    float64
	sustainedMS float64
}

// exceeded reports whether amountM within seconds is more than the limit allows.
func (l paceLimit) exceeded(amountM, seconds float64) bool {
	return l != (paceLimit{}) && amountM > l.reserveM+l.sustainedMS*seconds
}

type groupLimits struct {
	distance, elevation paceLimit
}

// The limits lie beyond the best performances under ordinary race conditions, so
// that they mostly mark what a vehicle, a lift or a faulty sensor produced. On
// the bike a short drive at the speed of ordinary traffic stays below them. They
// do not judge whether an effort fits the person. An effort beyond them is kept,
// but marked and ranked behind all others.
var (
	// The best times over 400 m to 100 km stay below 200 m plus 6.6 m/s.
	footDistance = paceLimit{reserveM: 200, sustainedMS: 6.6}
	// Hikes may contain running, but no races on a track.
	hikeDistance = paceLimit{reserveM: 200, sustainedMS: 4.7}
	// The reserve covers long descents, the pace fast groups on flat roads.
	bikeDistance = paceLimit{reserveM: 3000, sustainedMS: 17}
	// Includes swimming with fins.
	poolDistance = paceLimit{reserveM: 25, sustainedMS: 2.3}
	// Includes a strong current.
	openWaterDistance = paceLimit{reserveM: 200, sustainedMS: 4}

	// The best climbers gain about 0.6 m/s over 500 m to 1000 m. The reserve
	// covers the noise of the altitude.
	ownElevation = paceLimit{reserveM: 100, sustainedMS: 0.7}
	// A motor adds to the power of the rider.
	motorElevation = paceLimit{reserveM: 100, sustainedMS: 1.1}
)

// effortLimits has the limits of every record group.
var effortLimits = map[string]groupLimits{
	"running":          {distance: footDistance, elevation: ownElevation},
	"running_trail":    {distance: footDistance, elevation: ownElevation},
	"running_indoor":   {distance: footDistance},
	"running_virtual":  {distance: footDistance},
	"cycling":          {distance: bikeDistance, elevation: ownElevation},
	"cycling_electric": {distance: bikeDistance, elevation: motorElevation},
	"cycling_virtual":  {distance: bikeDistance},
	"hiking":           {distance: hikeDistance, elevation: ownElevation},
	"swim_pool":        {distance: poolDistance},
	"swim_ow":          {distance: openWaterDistance},
}

// implausible reports whether nobody can reach the result in its time.
func (l groupLimits) implausible(cat Category, result *EffortResult) bool {
	seconds := float64(result.ElapsedTimeS)
	switch {
	case cat.DistanceM > 0:
		return l.distance.exceeded(cat.DistanceM, seconds)
	case cat.ElevationM > 0:
		return l.elevation.exceeded(cat.ElevationM, seconds)
	case seconds <= 0:
		// The duration of the activity is unknown.
		return false
	case cat.Key == "sup_longest_distance":
		return l.distance.exceeded(result.ValueNumeric, seconds)
	case cat.Key == "sup_most_elevation", cat.Key == "sup_biggest_climb":
		return l.elevation.exceeded(result.ValueNumeric, seconds)
	}
	return false
}
