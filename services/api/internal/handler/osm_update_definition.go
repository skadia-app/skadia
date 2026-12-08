package handler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// osmUpdateMaxRuntime is the default limit of one unit of the scheduled OSM
// update; each region passes its own, larger-or-equal limit to BeginUnit.
const osmUpdateMaxRuntime = 24 * time.Hour

// OSMUpdateTaskDefinition returns the catalogue entry of the scheduled OSM
// update (geodata.osm_update). Its built-in schedule row is created by the
// migration from the former per-region setting; the engine seeds the timing
// below only when that row is missing (INSERT … ON CONFLICT DO NOTHING).
func (h *Handler) OSMUpdateTaskDefinition(settings tasks.SettingsSource) tasks.Definition {
	return tasks.Definition{
		Key:               osmUpdateScheduleKey,
		Scope:             tasks.ScopeSystem,
		Locality:          tasks.Cluster,
		Resource:          tasks.ResourceGeodata,
		NeedsVolumes:      []string{tasks.VolumeOSM},
		BuildCapabilities: []string{capabilities.KeyOSMImport},
		MaxRuntime:        osmUpdateMaxRuntime,
		RetryInterrupted:  false,
		DiskGuard:         true,
		Requests:          []string{osmUpdateScheduleKey},
		Builtin: &tasks.BuiltinSchedule{
			Key: osmUpdateScheduleKey,
			// Same fallback as the migration: weekly, Monday 03:00. Timezone
			// empty: the engine uses the tasks.timezone setting.
			Timing: tasks.Timing{
				Kind:      tasks.KindCalendar,
				Frequency: tasks.FreqWeekly,
				Every:     1,
				Weekday:   1,
				Time:      "03:00",
			},
		},
		Run: func(ctx context.Context, rc tasks.RunContext) error {
			return h.RunOSMUpdateTask(ctx, osmUpdateRunContext{ctx: ctx, rc: rc, settings: settings, h: h})
		},
	}
}

// osmUpdateRunContext adapts the engine's run context to OSMUpdateRunContext.
type osmUpdateRunContext struct {
	ctx      context.Context
	rc       tasks.RunContext
	settings tasks.SettingsSource
	h        *Handler
}

// PassOverRegions reads the timed-out regions from the message of the
// latest ended run of this job; only a run this job requested itself
// (triggered_by 'task') uses them.
func (c osmUpdateRunContext) PassOverRegions(ctx context.Context) []string {
	if c.rc.TriggeredBy != tasks.TriggerTask || c.h == nil || c.h.DB == nil {
		return nil
	}
	var regions []string
	err := c.h.DB.Pool.QueryRow(ctx, `
		SELECT COALESCE(ARRAY(SELECT jsonb_array_elements_text(
		           CASE WHEN jsonb_typeof(metadata->'params'->$3) = 'array' THEN metadata->'params'->$3 ELSE '[]'::jsonb END)),
		       '{}')
		  FROM background_jobs
		 WHERE task_key = $1 AND id <> $2::uuid AND status <> 'running'
		 ORDER BY started_at DESC, id DESC
		 LIMIT 1`, osmUpdateScheduleKey, c.rc.JobID, osmUpdateTimedOutParam).Scan(&regions)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("osm update: reading the regions of the previous run failed", "error", err)
		}
		return nil
	}
	return regions
}

func (c osmUpdateRunContext) TriggeredBy() string         { return c.rc.TriggeredBy }
func (c osmUpdateRunContext) Period() time.Duration       { return c.rc.Period }
func (c osmUpdateRunContext) ContinuesSince() time.Time   { return c.rc.ContinuesSince }
func (c osmUpdateRunContext) Reporter() OSMUpdateReporter { return c.rc.Reporter }
func (c osmUpdateRunContext) WindowOpen() bool            { return tasks.WindowOpen() }

func (c osmUpdateRunContext) RequestRunAutomatic() {
	// The run's own context may be ending; the request is a short row update.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 10*time.Second)
	defer cancel()
	if _, err := tasks.RequestRun(ctx, osmUpdateScheduleKey, tasks.Automatic); err != nil {
		slog.Warn("osm update: follow-up run request failed", "error", err)
	}
}

func (c osmUpdateRunContext) GeodataMaxRuntime() time.Duration {
	return tasks.GeodataMaxRuntime(c.settings)
}
