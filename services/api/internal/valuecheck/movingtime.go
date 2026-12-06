package valuecheck

import (
	"math"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// MovingMethod says how a recording moving time was derived.
type MovingMethod string

// Moving-time methods.
const (
	MovingMethodDisplacement MovingMethod = "displacement"
	MovingMethodDeviceSpeed  MovingMethod = "device_speed"
)

// MovingTimeOptions selects the moving-time inputs.
type MovingTimeOptions struct {
	// Vertical enables the vertical test; set it only for barometric (or
	// barometric-like) altitude.
	Vertical bool
	// PreferDeviceSpeed uses the device speed even when GPS fixes exist
	// (indoor and virtual activities, whose positions are not displacement).
	PreferDeviceSpeed bool
}

// MovingTimeResult is the moving time derived from the recording.
type MovingTimeResult struct {
	// Available is false without usable GPS and without device speed.
	Available bool
	Seconds   float64
	Method    MovingMethod
}

// timedPos is a sample on an interpolation track.
type timedPos struct {
	t        time.Time
	lat, lng float64
	alt      float64
}

// track is a run of samples that can be interpolated: no timer pause, no
// gap longer than gapThreshold and no backward time jump inside it.
type track []timedPos

// RecordingMovingTime derives the moving time from the recording. d must be
// CleanGPSDistance(in).
//
// With GPS (and without opt.PreferDeviceSpeed) a second is moving when,
// over a movingWindow centred on it, the displacement between the
// interpolated cleaned positions is at least movingHorizontalM, or (with
// opt.Vertical) the change of the interpolated altitude is at least
// movingVerticalM. The window is clipped to the interpolation track that
// contains the second; a second outside every track has no evidence for
// that test. Without GPS, or with opt.PreferDeviceSpeed, an interval is
// moving when the device speed (of its end sample, else of its start
// sample) exceeds deviceSpeedMovingMS. Without either input the result is
// unavailable.
//
// Only intervals between consecutive usable samples count: timer-paused
// intervals, gaps longer than gapThreshold and backward time jumps never
// count.
//
// Lift segments are counted like any other movement. This keeps the
// semantics of the importer's stream moving time
// (activityutil.CalcMovingTimeForTuple), which receives no lift ranges and
// counts every interval whose speed reaches the sport threshold, so a moving
// lift is moving time there too.
func RecordingMovingTime(in Input, d DistanceResult, opt MovingTimeOptions) MovingTimeResult {
	hasGPS := false
	for _, a := range d.Accepted {
		if a {
			hasGPS = true
			break
		}
	}
	hasSpeed := false
	for _, seg := range usablePoints(in) {
		for _, i := range seg {
			if in.Points[i].SpeedMS != nil {
				hasSpeed = true
			}
		}
	}
	switch {
	case hasSpeed && (opt.PreferDeviceSpeed || !hasGPS):
		return MovingTimeResult{Available: true, Method: MovingMethodDeviceSpeed, Seconds: movingBySpeed(in)}
	case hasGPS && !opt.PreferDeviceSpeed:
		return MovingTimeResult{Available: true, Method: MovingMethodDisplacement, Seconds: movingByDisplacement(in, d, opt.Vertical)}
	default:
		return MovingTimeResult{}
	}
}

// countedIntervals calls f for every interval between consecutive usable
// samples of a segment that may count as moving time.
func countedIntervals(in Input, seg []int, f func(a, b int)) {
	for k := 1; k < len(seg); k++ {
		a, b := seg[k-1], seg[k]
		ta, tb := in.Points[a].Time, in.Points[b].Time
		dt := tb.Sub(ta)
		if dt <= 0 || dt > gapThreshold || in.pauseBetween(ta, tb) {
			continue
		}
		f(a, b)
	}
}

func movingBySpeed(in Input) float64 {
	total := 0.0
	for _, seg := range usablePoints(in) {
		countedIntervals(in, seg, func(a, b int) {
			v := in.Points[b].SpeedMS
			if v == nil || *v < 0 {
				v = in.Points[a].SpeedMS
			}
			if v != nil && *v > deviceSpeedMovingMS {
				total += in.Points[b].Time.Sub(in.Points[a].Time).Seconds()
			}
		})
	}
	return total
}

func movingByDisplacement(in Input, d DistanceResult, vertical bool) float64 {
	total := 0.0
	half := movingWindow / 2
	for _, seg := range usablePoints(in) {
		pos := buildTracks(in, seg, func(i int) bool { return d.Accepted[i] })
		var alt []track
		if vertical {
			alt = buildTracks(in, seg, func(i int) bool { return in.Points[i].AltitudeM != nil })
		}
		moving := func(mid time.Time) bool {
			if tr, ok := findTrack(pos, mid); ok {
				p0, p1 := tr.at(mid.Add(-half)), tr.at(mid.Add(half))
				if geo.DistanceHaversine(p0.lat, p0.lng, p1.lat, p1.lng) >= movingHorizontalM {
					return true
				}
			}
			if tr, ok := findTrack(alt, mid); ok {
				if math.Abs(tr.at(mid.Add(half)).alt-tr.at(mid.Add(-half)).alt) >= movingVerticalM {
					return true
				}
			}
			return false
		}
		countedIntervals(in, seg, func(a, b int) {
			ta := in.Points[a].Time
			dt := in.Points[b].Time.Sub(ta).Seconds()
			for s := 0.0; s < dt; s++ {
				w := min(1, dt-s)
				mid := ta.Add(time.Duration((s + w/2) * float64(time.Second)))
				if moving(mid) {
					total += w
				}
			}
		})
	}
	return total
}

// buildTracks collects the samples of a segment selected by keep into
// interpolation tracks, split at timer pauses and gaps over gapThreshold.
func buildTracks(in Input, seg []int, keep func(i int) bool) []track {
	var out []track
	var cur track
	for _, i := range seg {
		if !keep(i) {
			continue
		}
		p := &in.Points[i]
		tp := timedPos{t: p.Time}
		if validPosition(p) {
			tp.lat, tp.lng = *p.Lat, *p.Lng
		}
		if p.AltitudeM != nil {
			tp.alt = *p.AltitudeM
		}
		if n := len(cur); n > 0 {
			prev := cur[n-1].t
			if tp.t.Sub(prev) > gapThreshold || in.pauseBetween(prev, tp.t) {
				out = append(out, cur)
				cur = nil
			}
		}
		cur = append(cur, tp)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// findTrack returns the track whose time span contains t. Tracks of one
// segment are in time order.
func findTrack(ts []track, t time.Time) (track, bool) {
	k := sort.Search(len(ts), func(k int) bool { return !ts[k][len(ts[k])-1].t.Before(t) })
	if k < len(ts) && !ts[k][0].t.After(t) {
		return ts[k], true
	}
	return nil, false
}

// at interpolates the track linearly at t, clamped to its time span.
func (tr track) at(t time.Time) timedPos {
	n := len(tr)
	if !t.After(tr[0].t) {
		return tr[0]
	}
	if !t.Before(tr[n-1].t) {
		return tr[n-1]
	}
	k := sort.Search(n, func(k int) bool { return tr[k].t.After(t) })
	a, b := tr[k-1], tr[k]
	f := float64(t.Sub(a.t)) / float64(b.t.Sub(a.t))
	return timedPos{
		t:   t,
		lat: a.lat + f*(b.lat-a.lat),
		lng: a.lng + f*(b.lng-a.lng),
		alt: a.alt + f*(b.alt-a.alt),
	}
}
