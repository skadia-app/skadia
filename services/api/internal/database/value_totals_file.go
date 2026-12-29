package database

import (
	"cmp"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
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
		if v == nil || !activityutil.IsFinite(*v) {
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

// A stored zero counts as missing when filling: older writers stored 0
// for an absent total, and enrichment has always treated 0 as unset.
func missingFileValue(p *float64) bool { return p == nil || *p == 0 }

func takesFileValue(old, incoming *float64, fillMissing bool) bool {
	return !fillMissing || (missingFileValue(old) && incoming != nil)
}

func (dst *fileMetric) merge(val, loss *float64, origin model.TotalsOrigin, fillMissing bool) {
	before := *dst
	if takesFileValue(dst.Value, val, fillMissing) {
		dst.Value, dst.Origin = val, origin
	}
	if takesFileValue(dst.Loss, loss, fillMissing) {
		dst.Loss = loss
		if missingFileValue(before.Value) && val == nil {
			dst.Origin = origin
		}
	}
	dst.Changed = !floatPtrEqual(before.Value, dst.Value) || !floatPtrEqual(before.Loss, dst.Loss) || before.Origin != dst.Origin
}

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

// mergeFile merges new file values into the stored totals: replace (default) or
// fill only what is not stored. Empty origins come from def; a non-finite
// value counts as absent. Each metric is marked Changed when its file value
// or origin differs afterwards.
func (file *totalsFile) mergeFile(f *FileTotals, fillMissing bool, def model.TotalsOrigins) {
	if f == nil {
		return
	}
	f = f.finite()
	touches := func(m valuecheck.Metric) bool { return len(f.Only) == 0 || slices.Contains(f.Only, m) }
	if touches(valuecheck.MetricDistance) {
		file.Distance.merge(f.DistanceM, nil, cmp.Or(f.Origins.Distance, def.Distance), fillMissing)
		if takesFileValue(file.AvgSpeedMS, f.AvgSpeedMS, fillMissing) {
			file.AvgSpeedMS = f.AvgSpeedMS
		}
		if takesFileValue(file.MaxSpeedMS, f.MaxSpeedMS, fillMissing) {
			file.MaxSpeedMS = f.MaxSpeedMS
		}
	}
	if touches(valuecheck.MetricElevation) {
		file.Elevation.merge(f.ElevationGainM, f.ElevationLossM, cmp.Or(f.Origins.Elevation, def.Elevation), fillMissing)
	}
	if touches(valuecheck.MetricMovingTime) {
		// The elapsed-time flag follows the moving time it describes.
		if takesFileValue(file.MovingTime.Value, f.MovingTimeS, fillMissing) {
			file.MovingTimeIsElapsedFallback = f.Origins.MovingTimeIsElapsedFallback && f.MovingTimeS != nil
		}
		file.MovingTime.merge(f.MovingTimeS, nil, cmp.Or(f.Origins.MovingTime, def.MovingTime), fillMissing)
	}
}

// checkFile returns the file values the check judges. A moving time that
// fell back to the elapsed time is passed as absent (verdict unknown). A
// moving time a parser derived or a platform reported is marked
// (valuecheck.FileValues.MovingTimeDerived): equal to the elapsed time, the
// check treats it as absent too. Elevation totals a platform reported
// without the original file are marked (valuecheck.FileValues.
// ElevationPlatform): they raise no elevation hint.
func (file *totalsFile) checkFile() valuecheck.FileValues {
	mtOrigin := file.MovingTime.Origin
	fv := valuecheck.FileValues{
		DistanceM:         file.Distance.Value,
		ElevationGainM:    file.Elevation.Value,
		ElevationLossM:    file.Elevation.Loss,
		MovingTimeS:       file.MovingTime.Value,
		MovingTimeDerived: mtOrigin == model.OriginParserDerived || mtOrigin == model.OriginPlatform,
		ElevationPlatform: file.Elevation.Origin == model.OriginPlatform,
	}
	if file.MovingTimeIsElapsedFallback {
		fv.MovingTimeS = nil
	}
	return fv
}
