package geodata

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"syscall"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Failure codes of an offline map cell (geo_offline_cells.error.code),
// besides CodeInsufficientDisk, CodeTimeout, CodeDiskLow, CodeInterrupted
// and CodeCancelled.
const (
	// CodeUpstreamUnavailable: the upstream build host kept failing after
	// the backoff; retried after a day.
	CodeUpstreamUnavailable = "upstream_unavailable"
	// CodeUpstreamBuildGone: the build answered 404 (or changed) during the
	// cell; the next run resolves the build again.
	CodeUpstreamBuildGone = "upstream_build_gone"
	// CodeSchemaMismatch: the resolved build carries another tile schema
	// major than offlinemap.SchemaMajor; retried by every run.
	CodeSchemaMismatch = "schema_mismatch"
	// CodeVerifyFailed: the written archive did not verify; retried after
	// a day.
	CodeVerifyFailed = "verify_failed"
	// CodeStoreFailed: writing or publishing the archive failed; retried
	// after a day.
	CodeStoreFailed = "store_failed"
)

// offlineCellsFailedError is the error of a run in which cells failed.
type offlineCellsFailedError struct{ failed, total int }

func (e *offlineCellsFailedError) Error() string {
	return fmt.Sprintf("offline map: %d of %d cells failed", e.failed, e.total)
}

// offlineSourceError is the error of a run that left requested parts of the
// map open because the source was not usable; failed cells had another reason.
type offlineSourceError struct {
	open, failed int
	cause        error
}

func (e *offlineSourceError) Error() string {
	return fmt.Sprintf("offline map: source not usable, %d requested parts missing or out of date, %d cells failed for another reason: %v",
		e.open, e.failed, e.cause)
}

func (e *offlineSourceError) Unwrap() error { return e.cause }

// newerSchema reports a build of a later tile schema than this version
// renders: only an update of the application helps. A build of an earlier
// schema goes away with a newer build of the source.
func newerSchema(err error) bool {
	m, ok := errors.AsType[*offlinemap.SchemaMismatchError](err)
	return ok && m.Version.Major > m.Supported
}

// isSourceCode reports whether a cell's failure code blames the source.
func isSourceCode(code string) bool {
	return code == CodeUpstreamUnavailable || code == CodeUpstreamBuildGone || code == CodeSchemaMismatch
}

// storedSourceErr is the error of an earlier run that recorded info.
func storedSourceErr(info *ErrorInfo) error {
	if version, ok := info.Params["version"].(string); ok && info.Code == CodeSchemaMismatch {
		if major, ok := schemaMajorOf(&version); ok {
			return &offlinemap.SchemaMismatchError{
				Version: offlinemap.SchemaVersion{Raw: version, Major: major}, Supported: offlinemap.SchemaMajor,
			}
		}
	}
	return fmt.Errorf("%s: %s", info.Code, info.Message)
}

// noteSourceErr keeps why the source was not usable: the first reason, or one
// that only an update of the application solves.
func (r *offlineRun) noteSourceErr(err error) {
	if r.sourceCause == nil || newerSchema(err) && !newerSchema(r.sourceCause) {
		r.sourceCause = err
	}
}

var (
	// errOfflineFenced: a publish found the run's job no longer running or
	// the cell no longer claimed by it (fencing); the run stops.
	errOfflineFenced = fmt.Errorf("offline map: the run lost its claim: %w", tasks.ErrCauseOwnershipLost)
	// errOfflineWindow and errOfflineBudget end the loop over the cells
	// without a failure: the rest waits for the window or the next run.
	errOfflineWindow = errors.New("offline map: maintenance window closed")
	errOfflineBudget = errors.New("offline map: download budget used up")
)

// storeError marks a failure of the store or the scratch directory.
type storeError struct{ err error }

func (e *storeError) Error() string { return e.err.Error() }

func (e *storeError) Unwrap() error { return e.err }

// isUpstreamGiveUp reports an upstream failure after which the run sends
// no further requests: the backoff gave up, or no build is served.
func isUpstreamGiveUp(err error) bool {
	return errors.Is(err, offlinemap.ErrUpstreamUnavailable) || errors.Is(err, offlinemap.ErrNoBuild)
}

// failureCode maps a unit's error to its cell code. upstream tells whether
// the unit read from the upstream host.
func failureCode(err error, upstream bool) (string, map[string]any) {
	var mismatch *offlinemap.SchemaMismatchError
	var pathErr *fs.PathError
	switch {
	case errors.As(err, &mismatch):
		return CodeSchemaMismatch, map[string]any{"version": mismatch.Version.Raw, "supported": mismatch.Supported}
	case errors.Is(err, offlinemap.ErrSchemaMismatch):
		return CodeSchemaMismatch, nil
	case errors.Is(err, offlinemap.ErrBuildGone):
		return CodeUpstreamBuildGone, nil
	case isUpstreamGiveUp(err):
		return CodeUpstreamUnavailable, nil
	case errors.Is(err, offlinemap.ErrVerifyFailed):
		return CodeVerifyFailed, nil
	}
	if _, ok := errors.AsType[*storeError](err); ok || errors.As(err, &pathErr) || errors.Is(err, syscall.ENOSPC) {
		return CodeStoreFailed, nil
	}
	if upstream {
		return CodeUpstreamUnavailable, nil
	}
	return CodeStoreFailed, nil
}

// failOrStop records a unit's error: the stop path when the run's context
// ended, else the cell's failure code. limit is the unit's time limit (for
// the timeout record).
func (r *offlineRun) failOrStop(ctx context.Context, cell string, err error, upstream bool, limit time.Duration) error {
	if ctx.Err() != nil {
		return r.stop(ctx, cell, limit)
	}
	code, params := failureCode(err, upstream)
	if code == CodeUpstreamUnavailable {
		// The backoff gave up: no further requests in this run.
		r.upstreamErr = err
	}
	return r.fail(ctx, cell, code, params, err)
}

// fail records a cell's own failure; the run goes on with the next cell.
// The old key stays served.
func (r *offlineRun) fail(ctx context.Context, cell, code string, params map[string]any, cause error) error {
	now := r.b.cfg.Now().UTC()
	info := ErrorInfo{Code: code, Params: params, At: &now}
	if cause != nil {
		msg := cause.Error()
		if len(msg) > offlineErrorMessageMax {
			msg = msg[:offlineErrorMessageMax]
		}
		info.Message = msg
	}
	if err := r.recordError(ctx, cell, info); err != nil {
		return err
	}
	r.failed++
	if isSourceCode(code) {
		r.noteSourceErr(cause)
	} else {
		r.otherFailed = append(r.otherFailed, cell)
	}
	slog.Warn("geodata: offline map cell failed", "cell", cell, "code", code, "error", cause)
	return nil
}

// recordError writes info, with the inputs of the unit in progress, on
// the claimed cell and releases it.
func (r *offlineRun) recordError(ctx context.Context, cell string, info ErrorInfo) error {
	raw, err := marshalJSON(offlineCellError{ErrorInfo: info, Inputs: r.unitRefs}, "null")
	if err != nil {
		return err
	}
	if _, err := r.db.Exec(ctx, `
		UPDATE geo_offline_cells
		   SET error = $3::jsonb,
		       next_attempt_at = CASE WHEN $4 THEN now() + make_interval(secs => $5) END,
		       working_job_id = NULL, updated_at = now()
		 WHERE cell = $1 AND working_job_id = $2::uuid`,
		cell, r.jobID, string(raw), retriesAfterDelay(info.Code), offlineRetryDelay.Seconds()); err != nil {
		return fmt.Errorf("record offline map cell %s: %w", cell, err)
	}
	return nil
}

// stop records the cell in progress when the run's context ended, on a
// context that is not cancelled, and returns the stop cause:
// timeout and disk_low wait for a decision, a cancellation retries after a
// day, an orderly shutdown only releases the cell, a lost ownership writes
// nothing (the run's end releases it).
func (r *offlineRun) stop(ctx context.Context, cell string, limit time.Duration) error {
	cause := context.Cause(ctx)
	if cause == nil {
		cause = ctx.Err()
	}
	if errors.Is(cause, tasks.ErrCauseOwnershipLost) {
		return cause
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	now := r.b.cfg.Now().UTC()
	var info *ErrorInfo
	switch {
	case errors.Is(cause, tasks.ErrCauseTimeout):
		info = &ErrorInfo{Code: CodeTimeout, At: &now}
		if limit > 0 {
			info.Params = map[string]any{"limit_seconds": int64(limit.Seconds())}
		}
	case errors.Is(cause, tasks.ErrCauseDiskLow):
		info = &ErrorInfo{Code: CodeDiskLow, At: &now}
		var low interface{ FreeBytes() int64 }
		if errors.As(cause, &low) {
			info.Params = map[string]any{"free_bytes": low.FreeBytes()}
		}
	case errors.Is(cause, tasks.ErrCauseCancelled):
		info = &ErrorInfo{Code: CodeCancelled, At: &now}
	}
	var err error
	if info == nil {
		err = r.release(rctx, cell)
	} else {
		err = r.recordError(rctx, cell, *info)
	}
	if err != nil {
		slog.Warn("geodata: offline map: recording the stopped cell failed; the run's end releases it",
			"cell", cell, "error", err)
	}
	slog.Info("geodata: offline map run stopped", "cell", cell, "cause", cause)
	return cause
}
