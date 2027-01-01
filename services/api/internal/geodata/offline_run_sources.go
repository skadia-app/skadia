package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// ownSource opens the claimed cell's published archive as the source of a
// shrink. The caller closes the object.
func (r *offlineRun) ownSource(ctx context.Context, c claimedCell) (*offlinemap.Source, offlinemap.Object, error) {
	if c.key == nil || c.build == nil {
		return nil, nil, errors.New("cell has no archive")
	}
	obj, err := r.b.cfg.Store.Open(ctx, *c.key)
	if err != nil {
		return nil, nil, err
	}
	src, err := offlinemap.OpenObjectSource(ctx, obj, *c.build)
	if err != nil {
		_ = obj.Close()
		return nil, nil, err
	}
	return src, obj, nil
}

// sourceErr marks a failure of an upstream source: a build that is gone is
// not reused by the rest of the run.
func (r *offlineRun) sourceErr(src *offlinemap.Source, err error) error {
	if src.Upstream() && errors.Is(err, offlinemap.ErrBuildGone) {
		r.forgetBuild(src.Build())
	}
	return err
}

// forgetBuild drops a build that answered 404 from the run's caches.
func (r *offlineRun) forgetBuild(build string) {
	delete(r.sources, build)
	if r.resolution != nil && (r.resolution.Build == build || r.resolution.Latest == build) {
		r.resolution = nil
	}
	if r.latest == build {
		r.latest = ""
	}
}

// open returns the run's source of an upstream build, opening it once.
func (r *offlineRun) open(ctx context.Context, build string) (*offlinemap.Source, error) {
	if s, ok := r.sources[build]; ok {
		return s, nil
	}
	if err, ok := r.openErr[build]; ok {
		return nil, err
	}
	s, err := r.b.cfg.Upstream.Open(ctx, build)
	switch {
	case err == nil:
		r.sources[build] = s
		r.opened = append(r.opened, s)
		return s, nil
	case errors.Is(err, offlinemap.ErrSchemaMismatch):
		r.openErr[build] = err
	case errors.Is(err, offlinemap.ErrBuildGone):
		r.forgetBuild(build)
	}
	return nil, err
}

// resolve returns the run's resolution (Resolve: newest served Monday
// build, else newest served build), resolving once per run unless a build
// of it went away.
func (r *offlineRun) resolve(ctx context.Context) (offlinemap.Resolution, error) {
	if r.resolution != nil {
		return *r.resolution, nil
	}
	res, err := r.b.cfg.Upstream.Resolve(ctx)
	if err != nil {
		return res, err
	}
	r.resolution = &res
	r.latest = res.Latest
	return res, nil
}

// latestBuild returns the newest served build after a probe in this run.
func (r *offlineRun) latestBuild(ctx context.Context) (string, error) {
	if r.latest != "" {
		return r.latest, nil
	}
	b, err := r.b.cfg.Upstream.Latest(ctx)
	if err != nil {
		return "", err
	}
	r.latest = b
	return b, nil
}

// upstreamSource returns the source a unit downloads from under rule
// (see offlineBuildRule).
func (r *offlineRun) upstreamSource(ctx context.Context, rule offlineBuildRule) (*offlinemap.Source, error) {
	if r.upstreamErr != nil {
		return nil, r.upstreamErr
	}
	st := &r.plan.state
	switch rule {
	case offlineFromLatest:
		for range 2 { // a build gone between the probe and the open: probe again once
			build, err := r.latestBuild(ctx)
			if err != nil {
				return nil, err
			}
			src, err := r.open(ctx, build)
			if !errors.Is(err, offlinemap.ErrBuildGone) {
				return src, err
			}
		}
		return nil, fmt.Errorf("%w: newest build went away twice", offlinemap.ErrBuildGone)
	case offlineFromMove:
		if st.TargetBuild != nil {
			src, err := r.open(ctx, *st.TargetBuild)
			if !errors.Is(err, offlinemap.ErrBuildGone) {
				return src, err
			}
		}
		// The target expired: the remaining cells of the move take
		// the newly resolved build; move_since stays, so cells moved
		// already are not moved again.
		res, err := r.resolve(ctx)
		if err != nil {
			return nil, err
		}
		src, err := r.open(ctx, res.Build)
		if err != nil {
			return nil, err
		}
		if err := r.setTarget(ctx, src); err != nil {
			return nil, err
		}
		return src, nil
	default:
		if st.TargetBuild != nil {
			src, err := r.open(ctx, *st.TargetBuild)
			if !errors.Is(err, offlinemap.ErrBuildGone) {
				return src, err
			}
		}
		res, err := r.resolve(ctx)
		if err != nil {
			return nil, err
		}
		return r.open(ctx, res.Build)
	}
}

// setTarget makes src the target of the running move.
func (r *offlineRun) setTarget(ctx context.Context, src *offlinemap.Source) error {
	st := &r.plan.state
	build, schema := src.Build(), src.Schema().Raw
	tag, err := r.db.Exec(ctx, `
		UPDATE geo_offline_state SET target_build = $1, target_schema = $2, updated_at = now()
		 WHERE move_since IS NOT DISTINCT FROM $3
		   AND EXISTS (SELECT 1 FROM background_jobs WHERE id = $4::uuid AND status = 'running')`,
		build, schema, st.MoveSince, r.jobID)
	if err != nil {
		return fmt.Errorf("set offline map target: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errOfflineFenced
	}
	slog.Info("geodata: offline map move target re-resolved", "old", derefString(st.TargetBuild), "new", build)
	st.TargetBuild, st.TargetSchema = &build, &schema
	return nil
}

// startMove starts a move when a trigger applies: target = the
// resolved build, move_since = now. A move that cannot resolve a usable
// build does not start (moveErr); the trigger is evaluated again by the next
// run.
func (r *offlineRun) startMove(ctx context.Context) error {
	trigger := r.plan.moveTrigger(r.b.cfg.Settings.RefreshDays())
	if trigger == "" {
		return nil
	}
	res, err := r.resolve(ctx)
	var src *offlinemap.Source
	if err == nil {
		src, err = r.open(ctx, res.Build)
	}
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		r.moveErr = err
		r.noteSourceErr(err)
		if isUpstreamGiveUp(err) {
			r.upstreamErr = err
		}
		slog.Warn("geodata: offline map move not started: no usable build", "trigger", trigger, "error", err)
		return nil
	}
	st := &r.plan.state
	var since time.Time
	err = r.db.QueryRow(ctx, `
		UPDATE geo_offline_state
		   SET target_build = $1, target_schema = $2, move_since = clock_timestamp(), updated_at = now()
		 WHERE EXISTS (SELECT 1 FROM background_jobs WHERE id = $3::uuid AND status = 'running')
		RETURNING move_since`, src.Build(), src.Schema().Raw, r.jobID).Scan(&since)
	if errors.Is(err, pgx.ErrNoRows) {
		return errOfflineFenced
	}
	if err != nil {
		return fmt.Errorf("start offline map move: %w", err)
	}
	build, schema := src.Build(), src.Schema().Raw
	st.TargetBuild, st.TargetSchema, st.MoveSince = &build, &schema, &since
	slog.Info("geodata: offline map move started", "trigger", trigger, "target", build)
	return nil
}

// finishMove clears the move's fields when no cell is left that an
// automatic run may build for it. An admin request made after
// the move started stays: it starts the next move.
func (r *offlineRun) finishMove(ctx context.Context) error {
	since := r.plan.state.MoveSince
	if since == nil {
		return nil
	}
	rows, err := loadOfflineCells(ctx, r.db)
	if err != nil {
		return err
	}
	after := *r.plan
	after.rows = rows
	if after.moveOpen() {
		return nil
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE geo_offline_state
		   SET move_since = NULL,
		       move_requested_at = CASE WHEN move_requested_at > move_since THEN move_requested_at END,
		       updated_at = now()
		 WHERE move_since = $1
		   AND EXISTS (SELECT 1 FROM background_jobs WHERE id = $2::uuid AND status = 'running')`, *since, r.jobID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		slog.Info("geodata: offline map move ended", "target", derefString(r.plan.state.TargetBuild))
		r.plan.state.MoveSince = nil
	}
	return nil
}
