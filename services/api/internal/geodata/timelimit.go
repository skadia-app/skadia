package geodata

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// StartSecondsPerSourceMB is the start value of the duration of an area's
// work per megabyte of its source files, used while a step has no figure
// measured on this installation (a 4.5 GB country took about one night on
// the reference instance).
const StartSecondsPerSourceMB = 10

// LongRunThreshold is the estimated duration above which a plan warns with
// WarnLongRun.
const LongRunThreshold = 12 * time.Hour

// TimeLimit returns the time limit of one area within a geodata run: the
// larger of the setting tasks.geodata_max_runtime_hours and three times the
// estimated duration of the area's work (p.Seconds). It is tasks.NoLimit
// when the setting is 0. The limit is a net for work that hangs, far above
// any honest run.
func TimeLimit(src tasks.SettingsSource, p AreaPlan) time.Duration {
	lower := tasks.GeodataMaxRuntime(src)
	if lower == tasks.NoLimit {
		return tasks.NoLimit
	}
	est := time.Duration(3 * p.Seconds * float64(time.Second))
	return max(lower, est)
}
