package tools

import (
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Both expressions are in metres. Decide whether to show the recorded
// companion before converting units or rounding either value.
func liftValuesSQL(name, net, recorded string, threshold int, format string) string {
	return fmt.Sprintf("%s AS %s, CASE WHEN (%s) - (%s) >= %d THEN %s END AS %s_with_lifts",
		fmt.Sprintf(format, net), name, recorded, net, threshold, fmt.Sprintf(format, recorded), name)
}

const (
	distanceThresholdM  = 100
	elevationThresholdM = 1
)

var (
	activityNetJoin  = database.ActivityNetJoinSQL()
	activityDistance = liftValuesSQL("distance_m", "net.net_distance_m", "a.distance_m", distanceThresholdM, "%s")
	activityAscent   = liftValuesSQL("elevation_gain_m", "net.net_elevation_gain_m", "a.elevation_gain_m", elevationThresholdM, "%s")
	activityDescent  = liftValuesSQL("elevation_loss_m", "net.net_elevation_loss_m", "a.elevation_loss_m", elevationThresholdM, "%s")
	activityMeasures = activityDistance + ", " + activityAscent
)

// Preserve the existing precision of compact rows and details. An unknown
// value stays null, so that it cannot be read as a known zero.
func formatLiftValues(dst, src map[string]any, field, column string, format func(float64) float64) {
	dst[field] = nil
	if v := src[column]; v != nil {
		dst[field] = format(numberValue(v))
	}
	if v := src[column+"_with_lifts"]; v != nil {
		dst[field+"_with_lifts"] = format(numberValue(v))
	}
}
