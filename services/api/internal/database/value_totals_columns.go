package database

import (
	"math"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// totalsColumns are the governed columns of the activity row.
type totalsColumns struct {
	DistanceM, ElevationGainM, ElevationLossM, MovingTimeS, AvgSpeedMS, MaxSpeedMS *float64
	DistanceSource, ElevationSource                                                string
}

// planColumns derives the governed columns from the per-metric plans; res
// is the check result (nil when the check was skipped).
func planColumns(st totalsState, res *valuecheck.Result, mp map[valuecheck.Metric]*metricPlan) (totalsColumns, bool) {
	cur := st.Columns
	col := cur
	dist := mp[valuecheck.MetricDistance]
	elev := mp[valuecheck.MetricElevation]
	mt := mp[valuecheck.MetricMovingTime]

	if !dist.KeepColumns {
		col.DistanceM = dist.Value
	}
	if !elev.KeepColumns {
		col.ElevationGainM, col.ElevationLossM = elev.Value, elev.Loss
	}
	if !mt.KeepColumns {
		col.MovingTimeS = roundPtr(mt.Value)
	}

	needsStream := false
	distFile := dist.Effective == valuecheck.SourceFile
	if distFile && mt.Effective == valuecheck.SourceFile {
		// Both file values apply, so do the file speeds.
		if !dist.KeepColumns {
			col.AvgSpeedMS, col.MaxSpeedMS = st.File.AvgSpeedMS, st.File.MaxSpeedMS
		}
	} else {
		col.AvgSpeedMS = nil
		if col.DistanceM != nil && col.MovingTimeS != nil && *col.MovingTimeS > 0 {
			col.AvgSpeedMS = new(*col.DistanceM / *col.MovingTimeS)
		}
		switch {
		case distFile:
			if !dist.KeepColumns {
				col.MaxSpeedMS = st.File.MaxSpeedMS
			}
		case dist.Value == nil:
			// Not checked and no applied value known: keep the column.
		case res == nil:
			// Without a check (SkipCheck) the stored maximum stays.
		case res.Speeds == nil:
			// A cached result without the speed summary.
			needsStream = dist.Checked
		default:
			col.MaxSpeedMS = res.Speeds.MaxSpeedMS(dist.Effective, *dist.Value)
		}
	}

	col.DistanceSource = "device"
	if !distFile {
		col.DistanceSource = "computed"
	}
	switch elev.Effective {
	case valuecheck.SourceDEM:
		col.ElevationSource = "dem"
	case valuecheck.SourceRecording, valuecheck.SourceGroup:
		// Like a gps or group distance (computed), a group elevation is
		// derived from a recording, not reported by this file.
		col.ElevationSource = "recording"
	default:
		col.ElevationSource = "device"
	}
	return col, needsStream
}

func changedMetrics(old, col totalsColumns) []valuecheck.Metric {
	var out []valuecheck.Metric
	if !floatPtrEqual(old.DistanceM, col.DistanceM) || !floatPtrEqual(old.AvgSpeedMS, col.AvgSpeedMS) || !floatPtrEqual(old.MaxSpeedMS, col.MaxSpeedMS) {
		out = append(out, valuecheck.MetricDistance)
	}
	if !floatPtrEqual(old.ElevationGainM, col.ElevationGainM) || !floatPtrEqual(old.ElevationLossM, col.ElevationLossM) ||
		old.ElevationSource != col.ElevationSource {
		out = append(out, valuecheck.MetricElevation)
	}
	if !floatPtrEqual(old.MovingTimeS, col.MovingTimeS) {
		out = append(out, valuecheck.MetricMovingTime)
	}
	return out
}

func roundPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	return new(math.Round(*v))
}
