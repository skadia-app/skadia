package geodata

import (
	"context"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// StartSecondsPerSourceMB is the start value of the duration of an area's
// work per megabyte of its source files, used while a step of a plan with
// grid steps has no figure measured on this installation. Measured: 2.4 s
// per MB for a small country with all five features. Three times this
// value (the time limit) is 9 s per MB, above the reference instance's
// night for a 4.5 GB country with all features (about 8 s per MB).
const StartSecondsPerSourceMB = 3

// StartSecondsPerSourceMBMapOnly is the start value for a plan whose only
// work is the map data (download, import, enrichment). Measured: 1.35 s per
// MB with the download (small country), 0.9 s per MB without it
// (mid-sized region).
const StartSecondsPerSourceMBMapOnly = 1.25

// LongRunThreshold is the estimated duration above which a plan warns with
// WarnLongRun.
const LongRunThreshold = 12 * time.Hour

// maxEstimate bounds the duration estimate TimeLimit uses, so that the
// conversion to a Duration cannot overflow.
const maxEstimate = 30 * 24 * time.Hour

// TimeLimit returns the time limit of one area within a geodata run: the
// larger of the setting tasks.geodata_max_runtime_hours and three times the
// estimated duration of the area's work (p.Seconds). It is tasks.NoLimit
// when the setting is 0. An estimate that is not a finite positive number
// counts as unknown (the setting alone); one above 30 days counts as 30 days.
// The limit is a net for work that hangs, far above any honest run.
func TimeLimit(src tasks.SettingsSource, p AreaPlan) time.Duration {
	lower := tasks.GeodataMaxRuntime(src)
	if lower == tasks.NoLimit {
		return tasks.NoLimit
	}
	sec := p.Seconds
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return lower
	}
	sec = min(sec, maxEstimate.Seconds())
	return max(lower, time.Duration(3*sec*float64(time.Second)))
}

// PreviewPlanner is the apply run's DiskPlanner over the work preview: it
// estimates the area as the run would start it (PlanArea).
type PreviewPlanner struct{ Env PlanEnv }

// NewDiskPlanner returns the DiskPlanner over the work preview of env.
func NewDiskPlanner(env PlanEnv) PreviewPlanner { return PreviewPlanner{Env: env} }

// DiskPlan implements DiskPlanner.
func (p PreviewPlanner) DiskPlan(ctx context.Context, a Area) (AreaPlan, error) {
	return PlanArea(ctx, p.Env, a)
}

// SettingsTimeLimiter is the apply run's TimeLimiter: TimeLimit with the
// setting tasks.geodata_max_runtime_hours of Settings (nil: the registered
// default).
type SettingsTimeLimiter struct{ Settings tasks.SettingsSource }

// NewTimeLimiter returns the TimeLimiter reading its lower bound from src.
func NewTimeLimiter(src tasks.SettingsSource) SettingsTimeLimiter {
	return SettingsTimeLimiter{Settings: src}
}

// TimeLimit implements TimeLimiter.
func (l SettingsTimeLimiter) TimeLimit(p AreaPlan) time.Duration { return TimeLimit(l.Settings, p) }
