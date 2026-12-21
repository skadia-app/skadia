package geodata

import (
	"context"
	"errors"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// RunPhase is work of a reconcile run after the areas: it reads what the
// run changed and may change more. wrote holds the grid kinds the steps of
// this run wrote, also those of a step that failed after it wrote cells;
// a phase may add the kinds it writes for the phases after it. A phase
// that works starts its own unit (rep.BeginUnit), so it does not run on the
// clock of the last area. wroteAny reports that the phase changed files or
// rows other instances read: the run bumps geodata.version once after the
// phases. An error fails the run; the following phases still run.
type RunPhase func(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (wroteAny bool, err error)

// phaseRun is what the reconcile run tells its phases: runPhases puts it in
// the context the phases get (phaseRunOf). Outside a run (a phase called
// directly) there is none; the methods of a nil *phaseRun answer for an
// automatic run inside the maintenance window without a forced rebuild.
type phaseRun struct {
	// automatic: the schedule or the engine started the run, not an admin
	// (tasks.RunContext.AdminRequested). Admin actions on areas request
	// admin runs too, at any time of day.
	automatic bool
	// windowOpen: the maintenance window was open when the phases started.
	windowOpen bool
	// forcedTiles: an area of the run carried the admin's forced rebuild
	// (op rebuild) and the run wrote routing tiles.
	forcedTiles bool

	final bool       // runPhases runs the phases LastPhase put off
	last  []RunPhase // the phases LastPhase put off
}

// maintenance reports whether the run is an automatic one inside the
// maintenance window: the time for heavy work nobody asked for right now.
func (p *phaseRun) maintenance() bool { return p == nil || (p.automatic && p.windowOpen) }

// forced reports whether the run carried an admin's forced rebuild of
// routing tiles.
func (p *phaseRun) forced() bool { return p != nil && p.forcedTiles }

type phaseRunKey struct{}

// phaseRunOf returns the run of the phase called with ctx; nil outside a
// reconcile run.
func phaseRunOf(ctx context.Context) *phaseRun {
	pr, _ := ctx.Value(phaseRunKey{}).(*phaseRun)
	return pr
}

// LastPhase returns ph as a phase that runs after every other phase of the
// reconcile run, whatever its place in ReconcileConfig.Phases: it sees in
// wrote what all the others wrote (the landmark phase must see the routing
// tiles the cleanup phase deleted). Several such phases keep their order.
// Called outside a run it runs ph at once.
func LastPhase(ph RunPhase) RunPhase {
	return func(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
		if pr := phaseRunOf(ctx); pr != nil && !pr.final {
			pr.last = append(pr.last, ph)
			return false, nil
		}
		return ph(ctx, rep, wrote)
	}
}

// forcedTileRebuild reports whether an area of queue with routing tiles was
// attempted with the admin's forced rebuild (op rebuild).
func forcedTileRebuild(queue []Area, attempted map[string]Work) bool {
	for _, a := range queue {
		if w, ok := attempted[a.ID]; ok && w.HasOp(OpRebuild) && a.HasFeature(FeatureRoutingBadRouter) {
			return true
		}
	}
	return false
}

// runPhases runs the run phases in order, those of LastPhase after the
// others, and bumps geodata.version once when one of them changed anything.
// The phases find pr in their context (phaseRunOf). It returns their errors
// joined.
func (r *Reconciler) runPhases(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool, pr *phaseRun) error {
	ctx = context.WithValue(ctx, phaseRunKey{}, pr)
	var (
		errs     []error
		wroteAny bool
	)
	run := func(phases []RunPhase) {
		for _, ph := range phases {
			if ctx.Err() != nil {
				return
			}
			w, err := ph(ctx, rep, wrote)
			wroteAny = wroteAny || w
			if err != nil {
				slog.Warn("geodata: run phase failed", "error", err)
				errs = append(errs, err)
			}
		}
	}
	run(r.cfg.Phases)
	pr.final = true
	run(pr.last)
	r.bumpVersion(ctx, wroteAny)
	return errors.Join(errs...)
}
