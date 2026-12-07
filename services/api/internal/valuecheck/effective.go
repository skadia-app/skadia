package valuecheck

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
)

// EffectiveOptions selects the derivation of the effective per-point values.
type EffectiveOptions struct {
	// Distance is the effective distance source: SourceFile, SourceGPS or
	// SourceGroup.
	Distance Source
	// GroupTargetM is the total a SourceGroup distance is scaled to (the
	// decision's applied value).
	GroupTargetM float64
	// AltitudeIsDEM marks altitude rewritten from the elevation model.
	AltitudeIsDEM bool
	// DeriveGrade derives the per-point grade (the
	// distance is not the file value, or the elevation is dem).
	DeriveGrade bool
	// SpeedWindow is the per-point speed window; <= 0 selects
	// activityutil.DefaultSpeedSmoothingWindow.
	SpeedWindow int
}

// EffectivePoints are the effective per-point values, aligned to
// Input.Points.
type EffectivePoints struct {
	// CumulativeM is the effective cumulative distance; nil for a file
	// distance and when OK is false.
	CumulativeM []float64
	// SpeedMS is the per-point speed over CumulativeM; nil when
	// CumulativeM is nil.
	SpeedMS []*float64
	// GradePct is the per-point grade; nil when DeriveGrade is false, and
	// for a grade over the device distance of a stream without any device
	// distance.
	GradePct []*float64
	// TotalM is the maximum of CumulativeM (0 when CumulativeM is nil).
	TotalM float64
	// OK is false when the requested distance source cannot be derived: a
	// gps distance without any usable fix, a group distance without a
	// positive own length. The distance fields are then nil and the caller
	// keeps the stored values; a requested grade follows the file rule.
	OK bool
}

// DeriveEffective derives the effective per-point distance, speed and
// grade of one activity.
//
//   - gps: the cleaned GPS cumulative distance with the motion options of
//     the check (MotionOptionsForInput), so TotalM equals the gps
//     candidate of Check exactly; speed over it with its stop windows.
//   - group: the own cumulative distance (cleaned GPS, or the device's
//     when the stream has no usable fix) scaled to GroupTargetM; speed
//     over the own distance with the cleaned stop windows, scaled by the
//     same factor.
//   - file: no distance or speed; with DeriveGrade (elevation dem) the
//     grade over the device cumulative distance.
//
// The grade is taken over the effective cumulative distance.
func DeriveEffective(in Input, opt EffectiveOptions) EffectivePoints {
	out, _ := DeriveEffectiveWithDistance(in, opt)
	return out
}

// DeriveEffectiveWithDistance is DeriveEffective that also returns the
// cleaned distance of a gps or group source: CleanGPSDistance(in,
// MotionOptionsForInput(in, opt.AltitudeIsDEM)), also when the source is
// not derivable. It is nil for a file distance. Callers that derive more
// values of the same input (RangeOptions.Distance) pass it on instead of
// cleaning again.
func DeriveEffectiveWithDistance(in Input, opt EffectiveOptions) (EffectivePoints, *DistanceResult) {
	var out EffectivePoints
	var dist *DistanceResult
	if opt.Distance == SourceGPS || opt.Distance == SourceGroup {
		d := CleanGPSDistance(in, MotionOptionsForInput(in, opt.AltitudeIsDEM))
		dist = &d
		cum, base, f := effectiveCumulative(in, d, opt.Distance, opt.GroupTargetM)
		if cum != nil {
			out.OK = true
			out.CumulativeM = cum
			out.TotalM = slices.Max(cum)
			// Speed over the unscaled base, then scaled: the peak test of
			// PointSpeeds has an absolute offset, so only this keeps the
			// group speed linear in the target, as SpeedSummary.MaxSpeedMS
			// assumes.
			out.SpeedMS = PointSpeeds(in, base, d.StopWindows, opt.SpeedWindow)
			if f != 1 {
				for _, v := range out.SpeedMS {
					if v != nil {
						*v *= f
					}
				}
			}
			if opt.DeriveGrade {
				out.GradePct = PointGrades(in, cum)
			}
			return out, dist
		}
	} else {
		out.OK = true
	}
	if opt.DeriveGrade {
		if dev := DeviceCumulative(in); len(dev) > 0 && slices.Max(dev) > 0 {
			out.GradePct = PointGrades(in, dev)
		}
	}
	return out, dist
}

// effectiveCumulative returns the cumulative distance of a gps or group
// source from the cleaned result d, or nil when it cannot be derived, with
// the unscaled base it comes from and the scale factor (cum = f × base;
// gps: base = cum, f = 1).
func effectiveCumulative(in Input, d DistanceResult, src Source, targetM float64) (cum, base []float64, f float64) {
	if src == SourceGPS {
		if d.FixCount == 0 {
			return nil, nil, 0
		}
		return d.CumulativeM, d.CumulativeM, 1
	}
	base = d.CumulativeM
	if d.FixCount == 0 {
		base = DeviceCumulative(in)
	}
	scaled, ok := ScaleCumulative(base, targetM)
	if !ok {
		return nil, nil, 0
	}
	return scaled, base, targetM / slices.Max(base)
}

// MotionOptionsForInput returns MotionOptionsFor(DeriveElevation(in,
// altitudeIsDEM)) but only detects the altitude source instead of deriving
// the whole elevation result.
func MotionOptionsForInput(in Input, altitudeIsDEM bool) MotionOptions {
	if altitudeIsDEM {
		// DEM altitude is no vertical evidence (verticalEvidence).
		return MotionOptions{}
	}
	runs := altitudeRuns(in)
	n := 0
	for _, r := range runs {
		n += len(r)
	}
	alts, dists := make([]float64, 0, n), make([]float64, 0, n)
	for _, r := range runs {
		for _, s := range r {
			alts = append(alts, s.alt)
			dists = append(dists, s.rawM)
		}
	}
	if len(alts) < 2 {
		return MotionOptions{}
	}
	return MotionOptions{Vertical: verticalEvidence(elevfilter.DetectElevationSource(alts, dists))}
}

// SpeedSummary carries the maxima the write path needs for the maximum
// speed of a non-file distance, so a cached check result plans
// it without reading the stream. Per-point speeds are linear in the scale
// of the cumulative distance, so the maximum speed of a group distance
// scaled to a target T is MaxMS × T / CumMaxM of its base.
type SpeedSummary struct {
	// GPSMaxMS is the maximum per-point speed over the cleaned GPS
	// cumulative distance (nil without any per-point speed).
	GPSMaxMS *float64 `json:"gps_max_ms,omitempty"`
	// GPSCumMaxM is the maximum of the cleaned GPS cumulative distance.
	GPSCumMaxM float64 `json:"gps_cum_max_m"`
	// DeviceMaxMS is the maximum per-point speed over the device
	// cumulative distance; only filled when the stream has no usable GPS
	// fix (the only case a group distance scales the device distance).
	DeviceMaxMS *float64 `json:"device_max_ms,omitempty"`
	// DeviceCumMaxM is the maximum of the device cumulative distance;
	// only filled when the stream has no usable GPS fix.
	DeviceCumMaxM float64 `json:"device_cum_max_m"`
}

// SummariseSpeeds returns the speed summary of a stream: the summary Check
// reports, for a check result cached without one.
func SummariseSpeeds(in Input, altitudeIsDEM bool) *SpeedSummary {
	return speedSummary(in, CleanGPSDistance(in, MotionOptionsForInput(in, altitudeIsDEM)))
}

// speedSummary derives the speed summary from the cleaned result d of the
// same input.
func speedSummary(in Input, d DistanceResult) *SpeedSummary {
	s := &SpeedSummary{}
	if len(d.CumulativeM) > 0 {
		s.GPSCumMaxM = slices.Max(d.CumulativeM)
	}
	if d.FixCount > 0 {
		s.GPSMaxMS = maxPointSpeed(in, d.CumulativeM, d.StopWindows, activityutil.DefaultSpeedSmoothingWindow)
		return s
	}
	dev := DeviceCumulative(in)
	if len(dev) > 0 {
		s.DeviceCumMaxM = slices.Max(dev)
	}
	if s.DeviceCumMaxM > 0 {
		s.DeviceMaxMS = maxPointSpeed(in, dev, d.StopWindows, activityutil.DefaultSpeedSmoothingWindow)
	}
	return s
}

// MaxSpeedMS returns the maximum per-point speed of a non-file distance
// source from the summary: gps directly, group scaled to targetM from its
// base (the cleaned GPS distance, without a usable fix the device
// distance). nil when the source has no per-point speed.
func (s *SpeedSummary) MaxSpeedMS(src Source, targetM float64) *float64 {
	switch src {
	case SourceGPS:
		if s.GPSMaxMS == nil {
			return nil
		}
		return new(*s.GPSMaxMS)
	case SourceGroup:
		// With a usable fix the device fields are empty, and without one
		// the GPS fields are: the filled pair is the base.
		mx, cum := s.GPSMaxMS, s.GPSCumMaxM
		if cum <= 0 {
			mx, cum = s.DeviceMaxMS, s.DeviceCumMaxM
		}
		if mx == nil || cum <= 0 {
			return nil
		}
		return new(*mx * (targetM / cum))
	}
	return nil
}
