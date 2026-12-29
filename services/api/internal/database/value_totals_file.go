package database

import (
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// FileTotals are the totals an importer or editor produced for an
// activity: the file values of the governed metrics. A nil value is absent.
// Empty origins are filled by model.TotalsOrigins.OrDefault from the
// activity's original file format; platform-linked importers pass origins
// already defaulted with platformLinked = true.
type FileTotals struct {
	DistanceM, ElevationGainM, ElevationLossM, MovingTimeS, AvgSpeedMS, MaxSpeedMS *float64
	Origins                                                                        model.TotalsOrigins
	// Only, when non-empty, limits the replaced file values to these
	// metrics; the others keep their stored file values. The speeds belong
	// to MetricDistance.
	Only []valuecheck.Metric
}

// SetWindowDistance sets the distance and speeds of an edit window with origin
// edited. All of them are values, also 0 m for a window without movement. Only
// a speed of 0 next to a covered distance says that the points carry none.
func (f *FileTotals) SetWindowDistance(distanceM, avgSpeedMS, maxSpeedMS float64) {
	speed := func(v float64) *float64 {
		if v == 0 && distanceM > 0 {
			return nil
		}
		return &v
	}
	f.DistanceM, f.AvgSpeedMS, f.MaxSpeedMS = &distanceM, speed(avgSpeedMS), speed(maxSpeedMS)
	f.Origins.Distance = model.OriginEdited
}

// finite returns a copy of f whose NaN and ±Inf values are absent, so a
// non-finite parsed total never becomes a stored file value.
func (f *FileTotals) finite() *FileTotals {
	fin := func(v *float64) *float64 {
		if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
			return nil
		}
		return v
	}
	out := *f
	out.DistanceM, out.ElevationGainM, out.ElevationLossM = fin(f.DistanceM), fin(f.ElevationGainM), fin(f.ElevationLossM)
	out.MovingTimeS, out.AvgSpeedMS, out.MaxSpeedMS = fin(f.MovingTimeS), fin(f.AvgSpeedMS), fin(f.MaxSpeedMS)
	return &out
}

// fileMetric holds the file value(s) of one metric. Origin "" means the
// value is unknown (not absent): the effective column is then left alone
// when the file value applies.
type fileMetric struct {
	Value, Loss *float64
	Origin      model.TotalsOrigin
	// Changed: the file value or origin differs from the stored row.
	Changed bool
}

func (f fileMetric) known() bool { return f.Origin != "" }

// totalsFile holds the file values after merging the stored and the new
// ones.
type totalsFile struct {
	Distance, Elevation, MovingTime fileMetric
	// AvgSpeedMS and MaxSpeedMS belong to the distance file values.
	AvgSpeedMS, MaxSpeedMS *float64
	// MovingTimeIsElapsedFallback: the file moving time is checked as
	// absent.
	MovingTimeIsElapsedFallback bool
}

func (f *totalsFile) metric(m valuecheck.Metric) *fileMetric {
	switch m {
	case valuecheck.MetricDistance:
		return &f.Distance
	case valuecheck.MetricElevation:
		return &f.Elevation
	default:
		return &f.MovingTime
	}
}

// mergeFile merges new file values into the state: replace (default) or
// fill only what is not stored. Empty origins come from def; a non-finite
// value counts as absent. Each metric is marked Changed when its file value
// or origin differs afterwards.
func (st *totalsState) mergeFile(f *FileTotals, fillMissing bool, def model.TotalsOrigins) {
	if f == nil {
		return
	}
	f = f.finite()
	o := f.Origins
	if o.Distance == "" {
		o.Distance = def.Distance
	}
	if o.Elevation == "" {
		o.Elevation = def.Elevation
	}
	if o.MovingTime == "" {
		o.MovingTime = def.MovingTime
	}
	// A stored zero counts as missing when filling: older writers stored 0
	// for an absent total, and enrichment has always treated 0 as unset.
	missing := func(p *float64) bool { return p == nil || *p == 0 }
	set := func(dst *fileMetric, val, loss *float64, origin model.TotalsOrigin) {
		before := *dst
		if fillMissing {
			valueMissing := missing(dst.Value)
			if valueMissing && val != nil {
				dst.Value, dst.Origin = val, origin
			}
			if missing(dst.Loss) && loss != nil {
				dst.Loss = loss
				if valueMissing && val == nil {
					dst.Origin = origin
				}
			}
		} else {
			dst.Value, dst.Loss, dst.Origin = val, loss, origin
		}
		dst.Changed = !floatPtrEqual(before.Value, dst.Value) || !floatPtrEqual(before.Loss, dst.Loss) || before.Origin != dst.Origin
	}
	touches := func(m valuecheck.Metric) bool { return len(f.Only) == 0 || slices.Contains(f.Only, m) }
	if touches(valuecheck.MetricDistance) {
		set(&st.File.Distance, f.DistanceM, nil, o.Distance)
		if fillMissing {
			if missing(st.File.AvgSpeedMS) && f.AvgSpeedMS != nil {
				st.File.AvgSpeedMS = f.AvgSpeedMS
			}
			if missing(st.File.MaxSpeedMS) && f.MaxSpeedMS != nil {
				st.File.MaxSpeedMS = f.MaxSpeedMS
			}
		} else {
			st.File.AvgSpeedMS, st.File.MaxSpeedMS = f.AvgSpeedMS, f.MaxSpeedMS
		}
	}
	if touches(valuecheck.MetricElevation) {
		set(&st.File.Elevation, f.ElevationGainM, f.ElevationLossM, o.Elevation)
	}
	if touches(valuecheck.MetricMovingTime) {
		mtMissing := missing(st.File.MovingTime.Value)
		set(&st.File.MovingTime, f.MovingTimeS, nil, o.MovingTime)
		// The elapsed-time flag follows the moving time it describes.
		if !fillMissing || (mtMissing && f.MovingTimeS != nil) {
			st.File.MovingTimeIsElapsedFallback = f.Origins.MovingTimeIsElapsedFallback && f.MovingTimeS != nil
		}
	}
}

// checkFile returns the file values the check judges. A moving time that
// fell back to the elapsed time is passed as absent (verdict unknown). A
// moving time a parser derived or a platform reported is marked
// (valuecheck.FileValues.MovingTimeDerived): equal to the elapsed time, the
// check treats it as absent too. Elevation totals a platform reported
// without the original file are marked (valuecheck.FileValues.
// ElevationPlatform): they raise no elevation hint.
func (st *totalsState) checkFile() valuecheck.FileValues {
	mtOrigin := st.File.MovingTime.Origin
	fv := valuecheck.FileValues{
		DistanceM:         st.File.Distance.Value,
		ElevationGainM:    st.File.Elevation.Value,
		ElevationLossM:    st.File.Elevation.Loss,
		MovingTimeS:       st.File.MovingTime.Value,
		MovingTimeDerived: mtOrigin == model.OriginParserDerived || mtOrigin == model.OriginPlatform,
		ElevationPlatform: st.File.Elevation.Origin == model.OriginPlatform,
	}
	if st.File.MovingTimeIsElapsedFallback {
		fv.MovingTimeS = nil
	}
	return fv
}
