package geodata

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// Error codes of the offline map admin actions (API 409 and 503 bodies).
const (
	// CodeOfflineNothingDesired: no area has offline_map, so there is
	// nothing to move.
	CodeOfflineNothingDesired = "offline_nothing_desired"
	// CodeOfflineNothingFailed: no cell of the offline map has an error.
	CodeOfflineNothingFailed = "offline_nothing_failed"
	// CodeOfflineUpstreamUnavailable: the dry run could not read the
	// upstream ({reason}: an OfflineUpstream constant).
	CodeOfflineUpstreamUnavailable = WarnOfflineUpstreamUnavailable
	// CodeOfflineSchemaMismatch: the newest build has another tile schema
	// major ({schema, supported_major}).
	CodeOfflineSchemaMismatch = WarnOfflineSchemaMismatch
)

var (
	// ErrOfflineNothingDesired is CodeOfflineNothingDesired.
	ErrOfflineNothingDesired = errors.New("geodata: no area has the offline map")
	// ErrOfflineNothingFailed is CodeOfflineNothingFailed.
	ErrOfflineNothingFailed = errors.New("geodata: no offline map cell failed")
)

// OfflineUpstreamError is a dry run that could not read the upstream.
type OfflineUpstreamError struct {
	Reason string // an OfflineUpstream constant
	Err    error
}

func (e *OfflineUpstreamError) Error() string {
	if e.Err == nil {
		return "geodata: offline map upstream unavailable: " + e.Reason
	}
	return "geodata: offline map upstream unavailable: " + e.Err.Error()
}

func (e *OfflineUpstreamError) Unwrap() error { return e.Err }

// upstreamFailure classifies an upstream error of the dry run: a schema
// mismatch stays as it is, anything else becomes an OfflineUpstreamError.
func upstreamFailure(err error) error {
	if errors.Is(err, offlinemap.ErrSchemaMismatch) {
		return err
	}
	return &OfflineUpstreamError{Reason: upstreamReason(err), Err: err}
}

// OfflineMoveEstimate is the result of the dry run of POST
// /admin/geodata/offline/update.
type OfflineMoveEstimate struct {
	// ToBuild is the build the move would go to (Resolve: the newest served
	// Monday build, else the newest served build).
	ToBuild string `json:"to_build"`
	// Cells counts the cells the move would download: every desired cell
	// whose archive is missing, of another build or of another schema
	// major (the overview not counted).
	Cells int `json:"cells"`
	// Bytes is what the move would read from the upstream, the overview
	// included when it moves.
	Bytes int64 `json:"bytes"`
}

// EstimateOfflineMove sizes a move of the whole offline map to the build
// Resolve chooses now, in one pass over the build's directories, as an
// admin move would rebuild it. It is never cached: its figures depend on
// the cells stored. Errors: ErrOfflineNothingDesired, an
// *OfflineUpstreamError, an error that is offlinemap.ErrSchemaMismatch (a
// *offlinemap.SchemaMismatchError).
func EstimateOfflineMove(ctx context.Context, q Querier, up *offlinemap.Upstream) (OfflineMoveEstimate, error) {
	desired, err := DesiredOffline(ctx, q)
	if err != nil {
		return OfflineMoveEstimate{}, err
	}
	if !desired.Overview {
		return OfflineMoveEstimate{}, ErrOfflineNothingDesired
	}
	if up == nil {
		return OfflineMoveEstimate{}, &OfflineUpstreamError{Reason: OfflineUpstreamNotConfigured}
	}
	rows, err := loadOfflineCells(ctx, q)
	if err != nil {
		return OfflineMoveEstimate{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, offlinePlanResolveTimeout)
	res, err := up.Resolve(rctx)
	cancel()
	if err != nil {
		return OfflineMoveEstimate{}, upstreamFailure(err)
	}
	out := OfflineMoveEstimate{ToBuild: res.Build}
	moves := func(r *offlineCellRow) bool {
		return r == nil || r.Key == nil || r.Build == nil || *r.Build != res.Build || !onSchemaMajor(r.Schema)
	}
	req := offlinemap.EstimateRequest{Overview: moves(rows[offlinemap.OverviewID])}
	for c, spec := range desired.Cells {
		if moves(rows[c.String()]) {
			req.Cells = append(req.Cells, spec)
		}
	}
	out.Cells = len(req.Cells)
	if !req.Overview && len(req.Cells) == 0 {
		return out, nil
	}
	ectx, cancel := context.WithTimeout(ctx, offlinePlanEstimateTimeout)
	defer cancel()
	src, err := up.Open(ectx, res.Build)
	if err != nil {
		return OfflineMoveEstimate{}, upstreamFailure(err)
	}
	est, err := offlinemap.Estimate(ectx, src, req)
	if err != nil {
		return OfflineMoveEstimate{}, upstreamFailure(err)
	}
	for _, t := range est.Targets {
		if !t.Empty {
			out.Bytes += int64(t.DownloadBytes)
		}
	}
	return out, nil
}

// RequestOfflineMove records an admin's request to move the whole offline
// map to the newest build (move_requested_at = now()); the next run of
// geodata.offline_map starts the move, unbounded by the byte budget. It
// first checks, as the run does before it starts a move, that the move can
// start (checkOfflineMove); a move that cannot start stores nothing.
// Errors as EstimateOfflineMove: ErrOfflineNothingDesired, an
// *OfflineUpstreamError, an error that is offlinemap.ErrSchemaMismatch.
func RequestOfflineMove(ctx context.Context, q Querier, up *offlinemap.Upstream) error {
	desired, err := DesiredOffline(ctx, q)
	if err != nil {
		return err
	}
	if !desired.Overview {
		return ErrOfflineNothingDesired
	}
	if err := checkOfflineMove(ctx, q, up); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO geo_offline_state (move_requested_at) VALUES (clock_timestamp())
		ON CONFLICT (singleton) DO UPDATE SET move_requested_at = clock_timestamp(), updated_at = now()`); err != nil {
		return fmt.Errorf("request offline map move: %w", err)
	}
	return nil
}

// checkOfflineMove checks that a move can start now, as the run's
// startMove does: the build Resolve chooses is served and opens with the
// supported tile schema major (one read of its header and root). The
// resolution is not walked again: the client reuses its newest build
// (offlinemap.LatestReuse), seeded with the one the last run stored, as a
// run does. Errors: an *OfflineUpstreamError, an error that is
// offlinemap.ErrSchemaMismatch.
func checkOfflineMove(ctx context.Context, q Querier, up *offlinemap.Upstream) error {
	if up == nil {
		return &OfflineUpstreamError{Reason: OfflineUpstreamNotConfigured}
	}
	st, err := loadOfflineState(ctx, q)
	if err != nil {
		return err
	}
	if st.LatestBuild != nil && st.LatestCheckedAt != nil {
		up.SeedLatest(*st.LatestBuild, *st.LatestCheckedAt)
	}
	rctx, cancel := context.WithTimeout(ctx, offlinePlanResolveTimeout)
	defer cancel()
	res, err := up.Resolve(rctx)
	if err != nil {
		return upstreamFailure(err)
	}
	if _, err := up.Open(rctx, res.Build); err != nil {
		return upstreamFailure(err)
	}
	return nil
}

// RetryOfflineCells is "Erneut versuchen": in one transaction it clears
// error and next_attempt_at of every cell (and the overview) that no run
// holds, so that the next runs, manual or automatic, build them again also
// when they waited for a decision or their retry time, and when one run's
// budget or the upstream leaves some of them for later. The caller requests
// a run afterwards. ErrOfflineNothingFailed unless a cell has an error.
func RetryOfflineCells(ctx context.Context, db DB) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var failed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM geo_offline_cells WHERE error IS NOT NULL)`).
			Scan(&failed); err != nil {
			return fmt.Errorf("read failed offline map cells: %w", err)
		}
		if !failed {
			return ErrOfflineNothingFailed
		}
		if _, err := tx.Exec(ctx, `
			UPDATE geo_offline_cells SET error = NULL, next_attempt_at = NULL, updated_at = now()
			 WHERE (error IS NOT NULL OR next_attempt_at IS NOT NULL) AND working_job_id IS NULL`); err != nil {
			return fmt.Errorf("clear failed offline map cells: %w", err)
		}
		return nil
	})
}
