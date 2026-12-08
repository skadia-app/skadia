package handler

import (
	"context"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// OSMUpdateRunContext is what one run of the scheduled OSM update needs from
// the scheduled job engine. The engine wiring adapts its run context to it.
type OSMUpdateRunContext interface {
	// TriggeredBy is who requested the run: "schedule", "manual", "retry",
	// "event", "start" or "task". Only "manual" is a run an admin requested.
	TriggeredBy() string
	// Period is the nominal period of the run's schedule; 0 when it has none.
	Period() time.Duration
	// ContinuesSince is the start of the first run of a chain that an orderly
	// shutdown stopped; zero otherwise.
	ContinuesSince() time.Time
	Reporter() OSMUpdateReporter
	// WindowOpen reports whether the maintenance window admits geodata work now.
	WindowOpen() bool
	// RequestRunAutomatic requests a further automatic run of this job.
	RequestRunAutomatic()
	// GeodataMaxRuntime is the lower bound of a region's time limit
	// (setting tasks.geodata_max_runtime_hours); OSMUpdateNoLimit when the
	// limit is switched off.
	GeodataMaxRuntime() time.Duration
}

// osmUpdateTriggerManual is the trigger of a run an admin requested.
const osmUpdateTriggerManual = tasks.TriggerManual

// RunOSMUpdateTask runs the scheduled OSM update: all imported, patchable
// regions one after another, each as a unit of work with its own time limit.
// A failing region does not stop the run; the run returns an error when any
// region failed or the run was stopped.
func (h *Handler) RunOSMUpdateTask(ctx context.Context, rc OSMUpdateRunContext) error {
	regions, err := h.loadPatchableOSMRegions(ctx)
	if err != nil {
		return err
	}
	return h.runOSMUpdate(ctx, rc, regions, time.Now())
}

func (h *Handler) runOSMUpdate(ctx context.Context, rc OSMUpdateRunContext, regions []osmUpdateRegion, now time.Time) error {
	reporter := rc.Reporter()
	due := selectOSMUpdateRegions(regions, rc, now)
	if len(due) == 0 {
		slog.Info("osm update: no region due", "regions", len(regions))
		reporter.SetMessage("admin.osm.update_all.completed", map[string]any{
			"patched_regions": 0, "needs_redownload": 0, "rebuild_tiles": false,
		})
		return nil
	}

	admin := rc.TriggeredBy() == osmUpdateTriggerManual
	opts := updateRegionsOptions{UnitLimit: osmUpdateUnitLimit(rc.GeodataMaxRuntime())}
	if !admin {
		// A run no admin requested starts a region only inside the window.
		opts.Proceed = rc.WindowOpen
	}
	outcomes, runErr := h.updateRegions(ctx, due, reporter, opts)

	if left := len(due) - len(outcomes); left > 0 && ctx.Err() == nil && !admin {
		slog.Info("osm update: maintenance window closed, requesting a follow-up run", "left", left)
		rc.RequestRunAutomatic()
	}

	updated, needsRedownload, failed := 0, 0, 0
	for _, o := range outcomes {
		switch {
		case !o.failed():
			updated++
		case o.Result == regionNeedsRedownload:
			needsRedownload++
			failed++
		default:
			failed++
		}
	}
	if failed > 0 {
		reporter.SetMessage("admin.osm.update_all.failed", map[string]any{
			"failed_regions": failed, "patched_regions": updated, "needs_redownload": needsRedownload,
		})
	} else if ctx.Err() == nil {
		reporter.SetMessage("admin.osm.update_all.completed", map[string]any{
			"patched_regions": updated, "needs_redownload": 0, "rebuild_tiles": false,
		})
	}
	return runErr
}

// selectOSMUpdateRegions returns the regions a run works on.
//
//   - After an orderly shutdown (ContinuesSince set), whoever requested the
//     run, regions updated after the stopped run began are passed over: it
//     had finished them.
//   - A run no admin requested passes over fresh regions (osmRegionFresh).
func selectOSMUpdateRegions(regions []osmUpdateRegion, rc OSMUpdateRunContext, now time.Time) []osmUpdateRegion {
	admin := rc.TriggeredBy() == osmUpdateTriggerManual
	since := rc.ContinuesSince()
	due := make([]osmUpdateRegion, 0, len(regions))
	for _, r := range regions {
		if !since.IsZero() && r.LastUpdatedAt != nil && r.LastUpdatedAt.After(since) {
			slog.Info("osm update: region finished by the stopped run", "region", r.RegionID)
			continue
		}
		if !admin && osmRegionFresh(r, rc.Period(), now) {
			slog.Info("osm update: region is fresh", "region", r.RegionID)
			continue
		}
		due = append(due, r)
	}
	return due
}

// osmRegionFresh reports whether a region was updated (or imported) more
// recently than the larger of half the schedule's period and twice the
// region's last update duration (while unknown: twice its import duration).
func osmRegionFresh(r osmUpdateRegion, period time.Duration, now time.Time) bool {
	threshold := period / 2
	var workS *int
	if r.UpdateDurationS != nil {
		workS = r.UpdateDurationS
	} else {
		workS = r.ImportDurationS
	}
	if workS != nil {
		threshold = max(threshold, 2*time.Duration(*workS)*time.Second)
	}
	last := r.ImportedAt
	if r.LastUpdatedAt != nil {
		last = *r.LastUpdatedAt
	}
	return now.Sub(last) < threshold
}

// osmUpdateUnitLimit returns the time limit of one region: the larger of
// base and osmUpdateSecondsPerMB per megabyte of the region's source file.
// A negative base (OSMUpdateNoLimit) switches the limit off.
func osmUpdateUnitLimit(base time.Duration) func(osmUpdateRegion) time.Duration {
	return func(r osmUpdateRegion) time.Duration {
		if base < 0 {
			return OSMUpdateNoLimit
		}
		bySize := time.Duration(r.PBFSizeBytes/1_000_000) * osmUpdateSecondsPerMB * time.Second
		return max(base, bySize)
	}
}
