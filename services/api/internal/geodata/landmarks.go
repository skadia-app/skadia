package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// LandmarkBuilder runs the landmark preprocessing over all routing tiles and
// reloads this process's tile reader. *routing.GraphManager implements it.
type LandmarkBuilder interface {
	RebuildLandmarks(ctx context.Context, pool *pgxpool.Pool, opts routing.LandmarkOptions) (int, error)
}

var _ LandmarkBuilder = (*routing.GraphManager)(nil)

// PhaseLandmarks labels the landmark phase of a reconcile run (its unit and
// phase in the run's progress, ErrorInfo.Step of the routing_landmarks row).
const PhaseLandmarks = "routing_landmarks"

// Failure codes of the routing_landmarks row.
const (
	CodeLandmarksFailed  = "routing_landmarks_failed"  // the preprocessing failed
	CodeLandmarksStopped = "routing_landmarks_stopped" // the run was stopped during the preprocessing
)

// LandmarksPhase returns the run phase that computes the landmark data over
// all routing tiles once per run, after the areas (their tile steps skip
// it). It runs when a step of the run wrote routing tiles, or when the
// routing_landmarks row failed or is outdated (the present tiles changed
// since it was computed). Without a row it runs only once a tile was built
// with a recorded version: the landmark data of an installation whose tiles
// predate the versions counts as current. The phase records the row:
// present with its input version, or failed. A failed row keeps the version
// it was computed for, so that the next attempt reuses the checkpoints of a
// stopped preprocessing only while the tiles are still the same. lm nil or
// no routing directory: the phase does nothing. It is a LastPhase: in a
// reconcile run it runs after every other phase, so that it also sees the
// routing tiles the cleanup phase deleted.
func (s *Steps) LandmarksPhase(lm LandmarkBuilder) RunPhase {
	return LastPhase(func(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
		return s.s.landmarks(ctx, rep, wrote, lm)
	})
}

func (s *steps) landmarks(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool, lm LandmarkBuilder) (bool, error) {
	if lm == nil || s.cfg.Dirs.Routing == "" {
		return false, nil
	}
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	db := s.cfg.DB
	tiles, err := presentTiles(ctx, db)
	if err != nil {
		return false, err
	}
	if len(tiles) == 0 {
		// Nothing to compute: no tile is present.
		return false, nil
	}
	cells := []string{LandmarksCell}
	st, err := CellsToBuild(ctx, db, s.versionEnv(Policy{}), KindRoutingLandmarks, cells, nil)
	if err != nil {
		return false, err
	}
	need := wrote[KindRoutingTile] || len(st.Failed) > 0 || len(st.Outdated) > 0
	if !need && len(st.Missing) > 0 {
		if need, err = anyTileVersioned(ctx, db); err != nil {
			return false, err
		}
	}
	if !need {
		return false, nil
	}
	vers, err := InputVersions(ctx, db, s.versionEnv(Policy{}), KindRoutingLandmarks, cells, nil)
	if err != nil {
		return false, err
	}
	version := vers[LandmarksCell]
	rows, err := ListArtifacts(ctx, db, KindRoutingLandmarks, cells)
	if err != nil {
		return false, err
	}
	// Checkpoints of a stopped preprocessing are reused only for the same
	// tiles: the failed row names the version it was computing.
	row, ok := rows[LandmarksCell]
	fresh := !ok || row.State != ArtifactFailed || row.InputVersion == nil || *row.InputVersion != version

	rep.BeginUnit(PhaseLandmarks, 0)
	rep.SetPhase(PhaseLandmarks)
	prog := newStepProgress(rep)
	slog.Info("geodata: landmark preprocessing", "tiles", len(tiles), "tiles_written", wrote[KindRoutingTile], "fresh", fresh)
	started := time.Now()
	n, runErr := lm.RebuildLandmarks(ctx, s.cfg.Pool, routing.LandmarkOptions{
		TileDir: s.cfg.Dirs.Routing, CacheBytes: s.cfg.TileCacheBytes, Fresh: fresh,
		Progress: func(_ string, current, total int) {
			if total > 0 {
				prog.report(int64(current), int64(total))
			}
		},
	})
	if errors.Is(runErr, routing.ErrRebuildInProgress) && ctx.Err() == nil {
		// Nothing ran: another build of this process holds the tiles.
		return false, &StepError{Code: CodeRebuildInProgress, Message: runErr.Error(), Err: runErr}
	}
	now := time.Now().UTC()
	origin := OriginBuild
	art := Artifact{Kind: KindRoutingLandmarks, Cell: LandmarksCell, Origin: &origin, InputVersion: &version}
	var phaseErr error
	switch {
	case ctx.Err() != nil:
		art.State = ArtifactFailed
		art.Error = &ErrorInfo{Code: CodeLandmarksStopped, Step: PhaseLandmarks, At: &now}
	case runErr != nil:
		art.State = ArtifactFailed
		art.Error = &ErrorInfo{Code: CodeLandmarksFailed, Step: PhaseLandmarks, Message: runErr.Error(), At: &now}
		phaseErr = &StepError{Code: CodeLandmarksFailed, Params: map[string]any{"step": PhaseLandmarks},
			Message: runErr.Error(), Err: runErr}
	default:
		art.State = ArtifactPresent
		art.BuiltAt = &now
		wrote[KindRoutingLandmarks] = true
		slog.Info("geodata: landmark preprocessing complete", "landmarks", n, "seconds", time.Since(started).Seconds())
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if err := UpsertArtifacts(rctx, db, []Artifact{art}); err != nil {
		phaseErr = errors.Join(phaseErr, fmt.Errorf("record routing landmarks: %w", err))
	}
	// The preprocessing rewrites the tile files as it goes: other instances
	// reload them, also after a failure.
	return true, phaseErr
}
