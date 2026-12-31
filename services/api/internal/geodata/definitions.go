package geodata

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// DisabledNotAdopted is the disabled-reason code of the geodata tasks while
// the existing installation has not been adopted into areas.
const DisabledNotAdopted = "geodata_not_adopted"

const (
	// reconcileMaxRuntime is the default limit of one area; each area passes
	// its own limit to BeginUnit (TimeLimiter).
	reconcileMaxRuntime = 24 * time.Hour
	// reconcileInterval is the rhythm of the built-in reconcile schedule.
	reconcileInterval = 24 * time.Hour
	// refreshMaxRuntime bounds a refresh run: it only edits rows.
	refreshMaxRuntime = 15 * time.Minute
	// adoptionRecheck is how often the gate reads the adoption marker while
	// it is not set.
	adoptionRecheck = 30 * time.Second
	// adoptionReadTimeout bounds one read of the adoption marker.
	adoptionReadTimeout = 2 * time.Second
	// offlineMaxRuntime is the default limit of one unit of the offline map
	// run; each cell passes its own limit to BeginUnit.
	offlineMaxRuntime = 24 * time.Hour
	// offlineInterval is the rhythm of the built-in offline map schedule.
	offlineInterval = 24 * time.Hour
)

// AdoptionGate is the Enabled function of the geodata tasks: they are not
// claimable before geodata.adopted exists. Adoption is one-way, so a
// positive answer is kept for good; while the marker is missing it is read
// again at most every 30 seconds.
type AdoptionGate struct {
	q       Querier
	adopted atomic.Bool
	checked atomic.Int64 // unix nanoseconds of the last read
	now     func() time.Time
}

// NewAdoptionGate returns a gate that reads the marker through q.
func NewAdoptionGate(q Querier) *AdoptionGate {
	return &AdoptionGate{q: q, now: time.Now}
}

// SetAdopted records that the installation was adopted (called by the
// adoption once it wrote the marker), so the tasks become claimable without
// waiting for the next read.
func (g *AdoptionGate) SetAdopted() { g.adopted.Store(true) }

// Enabled reports whether the geodata tasks may run.
func (g *AdoptionGate) Enabled() (bool, string) {
	if g.adopted.Load() {
		return true, ""
	}
	now := g.now().UnixNano()
	last := g.checked.Load()
	if last != 0 && now-last < int64(adoptionRecheck) {
		return false, "existing geodata not adopted yet"
	}
	if !g.checked.CompareAndSwap(last, now) {
		// Another caller reads it right now.
		return false, "existing geodata not adopted yet"
	}
	ctx, cancel := context.WithTimeout(dbaccount.System(context.Background(), dbaccount.Settings), adoptionReadTimeout)
	defer cancel()
	_, ok, err := ReadAdopted(ctx, g.q)
	if err != nil {
		slog.Warn("geodata: reading the adoption marker failed", "error", err)
		return false, "existing geodata not adopted yet"
	}
	if ok {
		g.adopted.Store(true)
		return true, ""
	}
	return false, "existing geodata not adopted yet"
}

// areaVolumeLookup reads the volumes in the transaction of a claim, or on db
// as map work.
func areaVolumeLookup(ctx context.Context, tx pgx.Tx, db Querier) ([]string, error) {
	if tx != nil {
		return AreaVolumes(ctx, tx)
	}
	return AreaVolumes(dbaccount.System(ctx, dbaccount.Maps), db)
}

// ReconcileDefinition returns the catalogue entry of geodata.reconcile: it
// applies the areas one after another (resource geodata, volumes of the
// features of all areas, disk guard, a time limit per area, no task-level
// retry). Its built-in interval schedule is required: every action of the
// areas needs it. The run-now hook marks every waiting area as requested
// by an admin, so that "run now" applies them all, also outside the
// maintenance window.
func ReconcileDefinition(r *Reconciler, gate *AdoptionGate) tasks.Definition {
	db := r.cfg.DB
	return tasks.Definition{
		Key:      ReconcileKey,
		Scope:    tasks.ScopeSystem,
		Locality: tasks.Cluster,
		Resource: tasks.ResourceGeodata,
		VolumesFn: func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			return areaVolumeLookup(ctx, tx, db)
		},
		MaxRuntime:       reconcileMaxRuntime,
		RetryInterrupted: false,
		DiskGuard:        true,
		Enabled:          gate.Enabled,
		DisabledCode:     DisabledNotAdopted,
		Requests:         []string{ReconcileKey},
		RunNow: func(ctx context.Context) error {
			n, err := MarkPendingManual(dbaccount.System(ctx, dbaccount.Maps), db)
			if err == nil && n > 0 {
				slog.Info("geodata: run now marks waiting areas", "areas", n)
			}
			return err
		},
		// The end of a run releases the areas it could not record itself
		// (its worker died or lost the run): the rule of the run start,
		// applied as soon as the run's end is known, so that such an area
		// shows interrupted instead of waiting to continue until the next
		// run start. Like the run start it bumps the version: the ended run
		// may have changed tables or files without bumping.
		Ended: func(ctx context.Context, tx pgx.Tx) error {
			n, err := ReleaseStaleAreas(ctx, tx)
			if err != nil || n == 0 {
				return err
			}
			slog.Info("geodata: released areas of ended runs", "areas", n)
			_, err = BumpVersion(ctx, tx)
			return err
		},
		Run: r.Run,
		Builtin: &tasks.BuiltinSchedule{
			Key:      ReconcileKey,
			Timing:   tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: int(reconcileInterval / time.Second)},
			Required: true,
		},
	}
}

// RefreshDefinition returns the catalogue entry of geodata.refresh: it
// flags the areas due for an update and requests geodata.reconcile. It has
// no resource class (it only edits rows, also outside the maintenance
// window). Its built-in schedule row is created by the migration from the
// former OSM update schedule; the timing below is seeded only when that row
// is missing.
func RefreshDefinition(f *Refresher, gate *AdoptionGate) tasks.Definition {
	return tasks.Definition{
		Key:          RefreshKey,
		Scope:        tasks.ScopeSystem,
		Locality:     tasks.Cluster,
		Resource:     tasks.ResourceNone,
		MaxRuntime:   refreshMaxRuntime,
		Enabled:      gate.Enabled,
		DisabledCode: DisabledNotAdopted,
		Requests:     []string{ReconcileKey},
		ParamFields: []tasks.ParamField{{
			Key: RefreshParamRedownload, Kind: tasks.ParamKindEnum,
			Options: RedownloadValues, Default: RedownloadNever,
		}},
		ValidateParams: func(raw json.RawMessage) error {
			_, err := ParseRefreshParams(raw)
			return err
		},
		Run: f.Run,
		Builtin: &tasks.BuiltinSchedule{
			Key: RefreshKey,
			// Weekly, Monday 03:00; timezone empty: the engine uses the
			// tasks.timezone setting.
			Timing: tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqWeekly, Every: 1, Weekday: 1, Time: "03:00"},
		},
	}
}

// OfflineMapDefinition returns the catalogue entry of geodata.offline_map:
// it builds the cells and the overview of the offline map from the offline
// areas (resource class offline_map, cluster-wide one run, apart from the
// class geodata; volume offline_map; disk guard; a time limit per cell).
// Its built-in daily schedule is required: it carries the age and schema
// moves, the garbage and the work the budget or the window left. The end of
// every run releases the cells it could not record itself.
func OfflineMapDefinition(b *OfflineBuilder, gate *AdoptionGate) tasks.Definition {
	return tasks.Definition{
		Key:          OfflineMapKey,
		Scope:        tasks.ScopeSystem,
		Locality:     tasks.Cluster,
		Resource:     tasks.ResourceOfflineMap,
		NeedsVolumes: []string{tasks.VolumeOfflineMap},
		MaxRuntime:   offlineMaxRuntime,
		DiskGuard:    true,
		Enabled:      gate.Enabled,
		DisabledCode: DisabledNotAdopted,
		Requests:     []string{OfflineMapKey},
		Ended:        ReleaseOfflineCells,
		Run:          b.Run,
		Builtin: &tasks.BuiltinSchedule{
			Key:      OfflineMapKey,
			Timing:   tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: int(offlineInterval / time.Second)},
			Required: true,
		},
	}
}
