package database

import (
	"math"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Stored usage columns by metric. Equipment, parts and rotation members share
// one set of names, the recorded mounts use shorter ones.
var (
	gearTotalColumns = map[workshop.Metric]string{
		workshop.DistanceM: "total_distance_m", workshop.MovingTimeS: "total_moving_time_s", workshop.ElapsedTimeS: "total_time_s",
		workshop.ElevationGainM: "total_elevation_gain_m", workshop.ElevationLossM: "total_elevation_loss_m", workshop.Uses: "total_activities",
	}
	mountTotalColumns = map[workshop.Metric]string{
		workshop.DistanceM: "distance_m", workshop.MovingTimeS: "moving_time_s", workshop.ElapsedTimeS: "time_s",
		workshop.ElevationGainM: "elevation_gain_m", workshop.ElevationLossM: "elevation_loss_m", workshop.Uses: "activities_count",
	}
)

// metricObjectSQL reads stored columns as one object keyed by metric. The
// caller decides whether a missing total stays null or, with zero, counts as 0.
// A total that is no finite number is null either way.
func metricObjectSQL(columns map[workshop.Metric]string, alias string, zero bool) string {
	var b strings.Builder
	for i, metric := range workshop.UsageMetrics() {
		if i > 0 {
			b.WriteByte(',')
		}
		column := alias + columns[metric]
		if zero {
			column = "COALESCE(" + column + ",0)"
		}
		b.WriteString("'" + string(metric) + "'," + finiteSQL(column))
	}
	return "jsonb_build_object(" + b.String() + ")"
}

// finiteSQL reads a stored number, or NULL for NaN and the infinities, which
// imports of earlier versions stored. JSON has neither.
func finiteSQL(column string) string {
	return "CASE WHEN abs(" + column + "::float8) < 'Infinity' THEN " + column + " END"
}

// storedTotals are the values of those columns. They hold only the supported
// sum of each metric; the workshop keeps missing and conflicting readings.
type storedTotals struct {
	Distance float64 `json:"distance"`
	Gain     float64 `json:"gain"`
	Loss     float64 `json:"loss"`
	Moving   int64   `json:"moving"`
	Elapsed  int64   `json:"elapsed"`
	Uses     int64   `json:"uses"`
}

func projectTotals(value func(workshop.Metric) float64) storedTotals {
	return storedTotals{
		Distance: value(workshop.DistanceM), Gain: value(workshop.ElevationGainM), Loss: value(workshop.ElevationLossM),
		Moving: wholeTotal(value(workshop.MovingTimeS)), Elapsed: wholeTotal(value(workshop.ElapsedTimeS)), Uses: wholeTotal(value(workshop.Uses)),
	}
}

func counterTotals(counters map[workshop.Metric]workshop.Counter) storedTotals {
	return projectTotals(func(m workshop.Metric) float64 { return counters[m].Value })
}

// wholeTotal bounds a total instead of overflowing the integer column.
func wholeTotal(value float64) int64 {
	if value >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(value)
}
