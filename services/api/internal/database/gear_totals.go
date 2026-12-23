package database

import (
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
		b.WriteString("'" + string(metric) + "'," + column)
	}
	return "jsonb_build_object(" + b.String() + ")"
}
