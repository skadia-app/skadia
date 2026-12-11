package valuecheck

import "slices"

// DeviceCumulative returns the device-recorded cumulative distance aligned
// to in.Points, rebased to 0 at the first value inside the activity window.
//
// Points without a device value, outside the window, paused or duplicate
// carry the previous value. A decrease (counter restart) adds nothing and
// the count continues from the new value; a backward time jump also
// restarts the reference. The result is non-decreasing.
func DeviceCumulative(in Input) []float64 {
	out := make([]float64, len(in.Points))
	set := make([]bool, len(in.Points))
	total := 0.0
	for _, seg := range usablePoints(in) {
		var prev *float64
		for _, i := range seg {
			d := in.Points[i].DistanceM
			if d == nil {
				continue
			}
			if prev != nil && *d > *prev {
				total += *d - *prev
			}
			prev = d
			out[i] = total
			set[i] = true
		}
	}
	cur := 0.0
	for i := range out {
		if set[i] {
			cur = out[i]
		}
		out[i] = cur
	}
	return out
}

// ScaleCumulative scales a non-decreasing cumulative distance that starts at
// 0 (CleanGPSDistance.CumulativeM or DeviceCumulative) so that its final
// value equals targetM. It is used to give an activity the total of a
// recording-group sibling while keeping its own shape. ok is false when the
// input has no positive length.
func ScaleCumulative(cumM []float64, targetM float64) (scaled []float64, ok bool) {
	if len(cumM) == 0 {
		return nil, false
	}
	last := slices.Max(cumM)
	if last <= 0 {
		return nil, false
	}
	f := targetM / last
	scaled = make([]float64, len(cumM))
	for i, v := range cumM {
		scaled[i] = v * f
	}
	return scaled, true
}
