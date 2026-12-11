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
// it). It has work when a step or phase of the run wrote or deleted routing
// tiles, or when the routing_landmarks row failed or is outdated (the
// present tiles changed since it was computed). Without a row it has work
// only once a tile was built with a recorded version: the landmark data of
// an installation whose tiles predate the versions counts as current.
//
// The preprocessing takes hours and most of the memory of the process, so
// work the run did not cause itself (no tile written or deleted) waits for
// an automatic run inside the maintenance window; a run an admin requested
// for something else, or one outside the window, leaves it. After repeated
// failures on the same tiles the phase backs off (landmarkRetryAt); a run
// with the admin's forced rebuild of routing tiles ignores the backoff.
//
// The phase records the row: present with its input version, or failed. A
// failed row keeps the version it was computed for and counts the failures
// on these tiles (ErrorInfo.Params "failures"), so that the next attempt
// reuses the checkpoints of a stopped preprocessing only while the tiles
// are still the same. lm nil or no routing directory: the phase does
// nothing. It is a LastPhase: in a reconcile run it runs after every other
// phase, so that it also sees the routing tiles the cleanup phase deleted.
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
	tilesChanged := wrote[KindRoutingTile]
	need := tilesChanged || len(st.Failed) > 0 || len(st.Outdated) > 0
	if !need && len(st.Missing) > 0 {
		if need, err = anyTileVersioned(ctx, db); err != nil {
			return false, err
		}
	}
	if !need {
		return false, nil
	}
	run := phaseRunOf(ctx)
	if !tilesChanged && !run.maintenance() {
		slog.Info("geodata: landmark preprocessing left for an automatic run in the maintenance window")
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
	row, ok := rows[LandmarksCell]
	next := nextLandmarkAttempt(row, ok, version)
	fresh, failures := !next.sameTiles, next.failures
	if next.waiting(time.Now()) && !run.forced() {
		slog.Info("geodata: landmark preprocessing backs off after repeated failures",
			"failures", failures, "retry_at", next.retryAt)
		return false, nil
	}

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
		// A stop is no failure of the preprocessing: the count stays.
		art.State = ArtifactFailed
		art.Error = &ErrorInfo{Code: CodeLandmarksStopped, Step: PhaseLandmarks, At: &now,
			Params: failureParams(failures)}
	case runErr != nil:
		art.State = ArtifactFailed
		art.Error = &ErrorInfo{Code: CodeLandmarksFailed, Step: PhaseLandmarks, Message: runErr.Error(), At: &now,
			Params: failureParams(failures + 1)}
		phaseErr = &StepError{Code: CodeLandmarksFailed, Params: map[string]any{"step": PhaseLandmarks, "failures": failures + 1},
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

// Backoff of the landmark preprocessing after failures on the same tiles.
// An attempt costs hours and most of the memory of the process, and a
// failure that repeats on unchanged tiles (memory, a defect) needs a change
// of the installation, which a daily retry does not bring. A cause that
// passes (a restart, a full disk) is gone by the next night, so the first
// retry is not delayed beyond it. After n failures the next attempt waits
// 2^(n-1) days (n = 1: the next night, 2: two nights, 3: four, 4: eight),
// at most landmarkMaxBackoff, which still leaves two attempts a month.
// Each wait ends landmarkBackoffSlack early, so that the automatic run of
// the night it ends in, which starts at about the time of the failure or
// earlier, is not missed by a few hours. New tiles reset the count (their
// version differs); so does a success.
const (
	landmarkMaxBackoff   = 16 * 24 * time.Hour
	landmarkBackoffSlack = 12 * time.Hour
)

// landmarkAttempt is what the routing_landmarks row tells the next
// preprocessing over the present tiles.
type landmarkAttempt struct {
	// sameTiles: the row failed on the present tiles (its version is the
	// current one), so the checkpoints of a stopped preprocessing are
	// reused and its failures count.
	sameTiles bool
	failures  int       // failures on the present tiles
	retryAt   time.Time // the backoff ends (zero: no backoff)
}

// nextLandmarkAttempt reads row (ok false: no row) for the present tiles,
// whose input version is version.
func nextLandmarkAttempt(row Artifact, ok bool, version string) landmarkAttempt {
	var a landmarkAttempt
	a.sameTiles = ok && row.State == ArtifactFailed && row.InputVersion != nil && *row.InputVersion == version
	if a.sameTiles {
		a.failures = landmarkFailures(row.Error)
	}
	if t, wait := landmarkRetryAt(row.Error, a.failures); wait {
		a.retryAt = t
	}
	return a
}

// waiting reports whether the preprocessing backs off at now.
func (a landmarkAttempt) waiting(now time.Time) bool {
	return !a.retryAt.IsZero() && now.Before(a.retryAt)
}

// LandmarkState is the state of the landmark data in the storage summary.
type LandmarkState struct {
	State string `json:"state"` // ArtifactPresent or ArtifactFailed
	// Outdated: the present tiles changed since the data was computed (a
	// failed row: since the failed attempt), as the landmark phase sees it.
	Outdated bool       `json:"outdated"`
	BuiltAt  *time.Time `json:"built_at"`
	// Error is the last failure (CodeLandmarksFailed) or stop
	// (CodeLandmarksStopped); nil while the data is present.
	Error *LandmarkError `json:"error"`
	// RetryAt is when an automatic run may try again after repeated
	// failures; nil when it does not back off.
	RetryAt *time.Time `json:"retry_at"`
}

// LandmarkError is the failure of the landmark data.
type LandmarkError struct {
	Code string `json:"code"`
	// Params carries "failures": the failures on the same tiles, which
	// the backoff counts.
	Params map[string]any `json:"params"`
	At     *time.Time     `json:"at"`
}

// landmarkState returns the state of the landmark data, nil when the
// routing_landmarks row does not exist (never computed). Outdated and the
// backoff follow the landmark phase (CellsToBuild, nextLandmarkAttempt);
// the input version of the landmark data reads only the database, so the
// environment of the versions does not matter.
func landmarkState(ctx context.Context, q Querier) (*LandmarkState, error) {
	cells := []string{LandmarksCell}
	rows, err := ListArtifacts(ctx, q, KindRoutingLandmarks, cells)
	if err != nil {
		return nil, fmt.Errorf("landmark state: %w", err)
	}
	row, ok := rows[LandmarksCell]
	if !ok {
		return nil, nil
	}
	out := &LandmarkState{State: ArtifactPresent, BuiltAt: utcTime(row.BuiltAt)}
	if row.State != ArtifactFailed {
		st, err := CellsToBuild(ctx, q, VersionEnv{}, KindRoutingLandmarks, cells, nil)
		if err != nil {
			return nil, fmt.Errorf("landmark state: %w", err)
		}
		out.Outdated = len(st.Outdated) > 0
		return out, nil
	}
	out.State = ArtifactFailed
	vers, err := InputVersions(ctx, q, VersionEnv{}, KindRoutingLandmarks, cells, nil)
	if err != nil {
		return nil, fmt.Errorf("landmark state: %w", err)
	}
	next := nextLandmarkAttempt(row, true, vers[LandmarksCell])
	out.Outdated = !next.sameTiles
	if next.waiting(time.Now()) {
		out.RetryAt = utcTime(&next.retryAt)
	}
	if row.Error != nil {
		out.Error = &LandmarkError{Code: row.Error.Code, At: utcTime(row.Error.At),
			Params: map[string]any{"failures": landmarkFailures(row.Error)}}
	}
	return out, nil
}

// utcTime returns t in UTC (nil for nil), so that the JSON times carry Z.
func utcTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// landmarkFailures returns the failures on the same tiles that e counts
// (its "failures" parameter); 0 when it has none.
func landmarkFailures(e *ErrorInfo) int {
	if e == nil {
		return 0
	}
	switch n := e.Params["failures"].(type) {
	case float64: // read back from JSON
		return int(n)
	case int:
		return n
	}
	return 0
}

// failureParams returns the error parameters that record n failures (nil
// for none).
func failureParams(n int) map[string]any {
	if n <= 0 {
		return nil
	}
	return map[string]any{"failures": n}
}

// landmarkRetryAt returns when the preprocessing may run again after
// failures on the same tiles whose last attempt failed at e.At; wait is
// false when there is nothing to wait for. After a stopped attempt (no
// failure of the preprocessing) the next run continues it.
func landmarkRetryAt(e *ErrorInfo, failures int) (time.Time, bool) {
	if failures <= 0 || e == nil || e.At == nil || e.Code != CodeLandmarksFailed {
		return time.Time{}, false
	}
	backoff := landmarkMaxBackoff
	if failures <= 5 {
		backoff = min(time.Duration(1<<(failures-1))*24*time.Hour, landmarkMaxBackoff)
	}
	return e.At.Add(backoff - landmarkBackoffSlack), true
}
