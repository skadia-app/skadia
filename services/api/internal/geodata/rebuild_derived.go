package geodata

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// RebuildDerivedKey is the task key and built-in schedule key of
// geodata.rebuild_derived.
const RebuildDerivedKey = "geodata.rebuild_derived"

// rebuildDerivedMaxRuntime bounds a run: it reads versions and edits rows.
const rebuildDerivedMaxRuntime = 15 * time.Minute

// derivedKinds are the grid kinds of the derived steps 5–7 the task looks
// at (elevation cells follow no update).
var derivedKinds = []CellKind{KindBRouterSegment, KindCoverageTile, KindRoutingTile}

// RebuildDerivedConfig wires a DerivedRebuilder. DB is required.
type RebuildDerivedConfig struct {
	DB DB
	// Policy returns the derived data policy; nil: manual, download (every
	// run is a no-op).
	Policy func() Policy
	// Versions is the environment of the input versions; its Mode is
	// replaced by the policy's segment mode.
	Versions VersionEnv
	// RequestRun requests a run of geodata.reconcile; defaults to
	// tasks.RequestRun of its built-in schedule.
	RequestRun func(ctx context.Context, mode tasks.RequestMode) error
}

// DerivedRebuilder is the run of geodata.rebuild_derived.
type DerivedRebuilder struct {
	cfg RebuildDerivedConfig
}

// NewDerivedRebuilder returns a rebuilder; missing hooks get their
// defaults.
func NewDerivedRebuilder(cfg RebuildDerivedConfig) *DerivedRebuilder {
	if cfg.RequestRun == nil {
		cfg.RequestRun = requestReconcile
	}
	return &DerivedRebuilder{cfg: cfg}
}

// RebuildDerivedDefinition returns the catalogue entry of
// geodata.rebuild_derived: it adds rebuild_outdated to the areas with
// outdated derived cells and requests an automatic run of
// geodata.reconcile. The scheduled run does so under the policy monthly
// only; under any other policy it does nothing (the schedule stays, the
// policy is the one switch). A run an admin starts does so under every
// policy: it is how outdated cells are rebuilt without the forced rebuild
// of every cell. No resource: it only edits rows. Built-in monthly on day 1
// at 02:00, seeded enabled.
func RebuildDerivedDefinition(r *DerivedRebuilder, gate *AdoptionGate) tasks.Definition {
	return tasks.Definition{
		Key:          RebuildDerivedKey,
		Scope:        tasks.ScopeSystem,
		Locality:     tasks.Cluster,
		Resource:     tasks.ResourceNone,
		MaxRuntime:   rebuildDerivedMaxRuntime,
		Enabled:      gate.Enabled,
		DisabledCode: DisabledNotAdopted,
		Requests:     []string{ReconcileKey},
		Run:          r.Run,
		Builtin: &tasks.BuiltinSchedule{
			Key: RebuildDerivedKey,
			// Timezone empty: the engine uses the tasks.timezone setting.
			Timing: tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqMonthly, Every: 1, Day: 1, Time: "02:00"},
		},
	}
}

// Run marks the areas with outdated derived cells and requests an automatic
// reconcile run, when the policy is monthly or an admin started the run;
// otherwise it returns at once. The areas get no manual marker, also when an
// admin started this run: the work waits for the maintenance window like
// any automatic work (the area action RequestRebuildOutdated starts it at
// once for one area).
func (r *DerivedRebuilder) Run(ctx context.Context, rc tasks.RunContext) error {
	p := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload}
	if r.cfg.Policy != nil {
		p = r.cfg.Policy()
	}
	if !p.Monthly() && !rc.AdminRequested() {
		slog.Info("geodata: derived data rebuild skipped, policy is not monthly", "policy", p.DerivedRebuild)
		return nil
	}
	res, err := MarkOutdatedAreas(ctx, r.cfg.DB, p.VersionEnv(r.cfg.Versions.Snapshot()), p)
	if len(res.Areas) > 0 || res.Landmarks {
		slog.Info("geodata: derived data rebuild requested", "areas", res.Areas, "landmarks", res.Landmarks)
		// Requested also when marking stopped half-way: the marked areas
		// must not wait for the next daily run.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if rerr := r.cfg.RequestRun(rctx, tasks.Automatic); rerr != nil && err == nil {
			err = fmt.Errorf("request the reconcile run: %w", rerr)
		}
	}
	if rep := rc.Reporter; rep != nil {
		rep.SetProgress(int64(len(res.Areas)))
	}
	return err
}

// OutdatedMarks is the outcome of MarkOutdatedAreas.
type OutdatedMarks struct {
	// Areas are the ids of the areas that got rebuild_outdated (or had it
	// waiting already).
	Areas []string
	// Landmarks reports that the landmark data is missing, failed or
	// outdated while some area wants routing tiles: the reconcile run's
	// landmark phase has work even without an area.
	Landmarks bool
}

// MarkOutdatedAreas adds rebuild_outdated to every area that has a derived
// cell to rebuild: an outdated segment, coverage or routing tile cell of
// its bbox (CellsToBuild), or, with downloaded segments, the routing
// feature (downloaded segments are checked against upstream in such a
// pass). The op is added with a revision bump unless it is waiting
// already; no manual marker is set. Areas being deleted or applied right
// now are passed over. env.Mode must be the policy's segment mode.
func MarkOutdatedAreas(ctx context.Context, db DB, env VersionEnv, p Policy) (OutdatedMarks, error) {
	var res OutdatedMarks
	areas, err := ListAreas(ctx, db)
	if err != nil {
		return res, err
	}
	tiles := false
	for _, a := range areas {
		if a.HasOp(OpDelete) {
			continue
		}
		tiles = tiles || a.HasFeature(FeatureRoutingBadRouter)
		due, err := areaDerivedDue(ctx, db, env, p, a, areas)
		if err != nil {
			return res, err
		}
		if !due {
			continue
		}
		// The conditions are checked again on the row: an area a run took
		// up meanwhile is not marked (that run builds its outdated cells).
		tag, err := db.Exec(ctx, `
			UPDATE geo_areas a
			   SET requested_ops = ARRAY(SELECT o FROM unnest($2::text[]) WITH ORDINALITY AS t(o, n)
			                              WHERE o = ANY(a.requested_ops || $3::text) ORDER BY n),
			       desired_rev = a.desired_rev + CASE WHEN $3::text = ANY(a.requested_ops) THEN 0 ELSE 1 END,
			       updated_at = now()
			 WHERE a.id = $1 AND NOT ('delete' = ANY(a.requested_ops))
			   AND NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.id = a.working_job_id AND j.status = 'running')`,
			a.ID, opStrings(AllOps), string(OpRebuildOutdated))
		if err != nil {
			return res, fmt.Errorf("mark area %s for a derived data rebuild: %w", a.ID, err)
		}
		if tag.RowsAffected() > 0 {
			res.Areas = append(res.Areas, a.ID)
		} else {
			slog.Info("geodata: derived data rebuild passes over an area that is being applied", "area", a.ID)
		}
	}
	if tiles {
		st, err := CellsToBuild(ctx, db, env, KindRoutingLandmarks, []string{LandmarksCell}, areas)
		if err != nil {
			return res, err
		}
		res.Landmarks = len(st.All()) > 0
	}
	return res, nil
}

// areaDerivedDue reports whether area a has a derived cell to rebuild in a
// rebuild_outdated pass (MarkOutdatedAreas).
func areaDerivedDue(ctx context.Context, q Querier, env VersionEnv, p Policy, a Area, areas []Area) (bool, error) {
	if a.HasFeature(FeatureRoutingBRouter) && !p.BuildsSegments() {
		return true, nil
	}
	for _, kind := range derivedKinds {
		if !areaMaintains(a, kind) {
			continue
		}
		st, err := CellsToBuild(ctx, q, env, kind, CellIDsFor(kind, a.BBox), areas)
		if err != nil {
			return false, fmt.Errorf("cells of area %s: %w", a.ID, err)
		}
		if len(st.Outdated) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// RequestRebuildOutdated is the area action "rebuild outdated cells": it
// adds rebuild_outdated and bumps the revision, under every policy, so that
// the area's outdated derived cells are built again (and, with downloaded
// segments, its segments checked against upstream) without the forced
// rebuild of every cell that RequestRebuild asks for. Like the other admin
// actions it sets the manual marker. ErrNothingToBuild for an area without
// coverage, routing tiles or BRouter routing (downloaded segments are
// checked upstream, built ones compared with their inputs); ErrAreaWorking
// while a running attempt holds rebuild_outdated already.
func RequestRebuildOutdated(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if !HasDerivedData(*a, true) {
			return actionResult{}, ErrNothingToBuild
		}
		if err := refuseReRequest(ctx, tx, a, OpRebuildOutdated, false); err != nil {
			return actionResult{}, err
		}
		res := actionResult{addOps: []Op{OpRebuildOutdated}, work: true}
		// A waiting op is not bumped again (as MarkOutdatedAreas).
		res.bump = !a.HasOp(OpRebuildOutdated)
		return res, nil
	})
}
