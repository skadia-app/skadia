package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// valueTransitionMaxAttempts is the number of failed attempts after which a
// transition is marked failed (kept, not claimed again).
const valueTransitionMaxAttempts = 3

// Transition states reported by ValueTransitionStates.
const (
	ValueTransitionPending = "pending"
	ValueTransitionFailed  = "failed"
)

// ValueTransitionFailedTransient is the failed_code of a transition whose
// transient failures used up its attempts without a code of their own.
const ValueTransitionFailedTransient = "transient_failure"

// ErrValueTransitionSuperseded reports that the claimed transition is no
// longer the current request of its metric: the row is gone, failed, has
// another target or was requested again since the claim. The caller
// writes nothing.
var ErrValueTransitionSuperseded = errors.New("value transition superseded")

// ErrValueSplitInProgress refuses an elevation request while a split in one
// step (ValueTransition.Split) is pending or running for the activity: the
// request would replace the split's transition row and the split would
// never happen. Distance and moving time use their own rows and are not
// affected; a failed split no longer blocks. Returned as
// *SplitInProgressError.
var ErrValueSplitInProgress = errors.New("value transition: split in progress")

// SplitInProgressError is ErrValueSplitInProgress with the pending split.
type SplitInProgressError struct {
	Split ValueTransitionSplit
}

func (e *SplitInProgressError) Error() string { return ErrValueSplitInProgress.Error() }

// Unwrap returns ErrValueSplitInProgress.
func (e *SplitInProgressError) Unwrap() error { return ErrValueSplitInProgress }

// ValueTransition is a claimed row of activity_value_transitions.
// RequestedAt identifies the request: every write and FinishValueTransition
// act only while the row still carries it.
type ValueTransition struct {
	ActivityID, UserID string
	Metric             valuecheck.Metric
	// Target is the requested source; "" clears the metric's decision.
	Target      valuecheck.Source
	RequestedAt time.Time
	Attempts    int
	// Split, when set, makes the transition (elevation, target dem) a split
	// of the activity in one step: restore the recorded altitude, split,
	// apply the elevation model to the first part again.
	Split *ValueTransitionSplit
}

// ValueTransitionSplit is the split a transition carries out: the activity
// is split at At, the second part is created with the id NewActivityID
// (chosen when the split is requested, so a resumed run finds it).
type ValueTransitionSplit struct {
	At            time.Time
	NewActivityID string
}

// ValueTransitionKey identifies a transition row.
type ValueTransitionKey struct {
	ActivityID string
	Metric     valuecheck.Metric
}

// Key returns the transition's row key.
func (t ValueTransition) Key() ValueTransitionKey {
	return ValueTransitionKey{ActivityID: t.ActivityID, Metric: t.Metric}
}

// TransitionResult is the outcome of one transition run. The zero value is
// a success.
type TransitionResult struct {
	// FailedCode names the failure for the read path (e.g. coverage_partial).
	FailedCode string
	// Err is the failure's cause (stored as last_error).
	Err error
	// Permanent: retrying cannot help; the row is marked failed at once.
	// Otherwise the attempt is counted and the row retried by a later run
	// until valueTransitionMaxAttempts.
	Permanent bool
	// Superseded: the request was replaced while it ran; nothing was
	// written.
	Superseded bool
	// StreamsRev, DEMTiles and CoveragePct are the facts a failure was
	// measured on (activities.streams_rev, DEMTileFingerprint, coverage
	// percentage); stored with a failed row.
	StreamsRev  *int64
	DEMTiles    string
	CoveragePct *float64
	// AltitudeRestore describes how a switch-back from the elevation model
	// restored the recorded altitude (nil when it restored none); the job
	// reports it in its metadata.
	AltitudeRestore *AltitudeRestore
}

// AltitudeRestore is how a switch-back from the elevation model brought the
// recorded altitude back.
type AltitudeRestore struct {
	// Reparsed: too many stored rows had no parsed point, so the streams
	// and the track were replaced by the parsed original instead of
	// restoring the altitude row by row.
	Reparsed bool
	// UnmatchedRows counts the stored rows (with altitude, or without a
	// position) that had no parsed point.
	UnmatchedRows int
}

func (r TransitionResult) failed() bool {
	return !r.Superseded && (r.Err != nil || r.FailedCode != "")
}

func (r TransitionResult) errorText() string {
	switch {
	case r.Err != nil:
		return r.Err.Error()
	case r.FailedCode != "":
		return r.FailedCode
	}
	return ""
}

// validValueTransition mirrors the table's CHECK constraint.
func validValueTransition(m valuecheck.Metric, target valuecheck.Source) bool {
	switch m {
	case valuecheck.MetricDistance:
		return target == "" || target == valuecheck.SourceFile || target == valuecheck.SourceGPS
	case valuecheck.MetricElevation:
		return target == "" || target == valuecheck.SourceFile || target == valuecheck.SourceRecording || target == valuecheck.SourceDEM
	}
	return false
}

func nullableSource(s valuecheck.Source) *string {
	if s == "" {
		return nil
	}
	v := string(s)
	return &v
}

// EnqueueValueTransitionTx requests the transition of metric m of the
// activity to target ("" clears the decision) in tx. The latest request
// wins: a re-request replaces the target, bumps requested_at (a running
// worker then finds its claim superseded), resets the attempts and clears
// a stored failure. A pending split in one step is never replaced: the
// request then writes nothing and returns ErrValueSplitInProgress. The caller
// holds the activity's stream lock and starts the user's job after the
// commit (InsertValueTransitionJob).
func EnqueueValueTransitionTx(ctx context.Context, tx pgx.Tx, activityID, userID string, m valuecheck.Metric, target valuecheck.Source) error {
	return enqueueValueTransitionTx(ctx, tx, activityID, userID, m, target, nil)
}

// EnqueueSplitTransitionTx requests the split of the activity in one step
// (ValueTransition.Split) as its elevation transition to dem in tx. It
// replaces a pending or failed elevation transition of the activity like
// EnqueueValueTransitionTx, but not another pending split
// (ErrValueSplitInProgress). Until it is done or failed no other elevation
// request replaces or cancels it (ErrValueSplitInProgress). The caller holds the
// activity's stream lock.
func EnqueueSplitTransitionTx(ctx context.Context, tx pgx.Tx, activityID, userID string, split ValueTransitionSplit) error {
	if split.At.IsZero() || split.NewActivityID == "" {
		return errors.New("enqueue split transition: split point and second part id are required")
	}
	return enqueueValueTransitionTx(ctx, tx, activityID, userID, valuecheck.MetricElevation, valuecheck.SourceDEM, &split)
}

func enqueueValueTransitionTx(ctx context.Context, tx pgx.Tx, activityID, userID string, m valuecheck.Metric, target valuecheck.Source, split *ValueTransitionSplit) error {
	if !validValueTransition(m, target) {
		return fmt.Errorf("enqueue value transition: invalid target %q for %s", target, m)
	}
	var splitAt *time.Time
	var splitID *string
	if split != nil {
		splitAt, splitID = &split.At, &split.NewActivityID
	}
	// The conflict update's WHERE is evaluated on the locked current row, so
	// a pending split is kept atomically even without the stream lock: the
	// statement then affects no row. requested_at is the statement's clock
	// time (clock_timestamp), not the transaction start, so a re-request in
	// a transaction that began before the previous request committed still
	// gets a later, distinct supersede token.
	tag, err := tx.Exec(ctx, `
		INSERT INTO activity_value_transitions AS t (activity_id, user_id, metric, target_source, split_at, split_activity_id, requested_at)
		VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp())
		ON CONFLICT (activity_id, metric) DO UPDATE
		SET target_source = EXCLUDED.target_source,
		    split_at = EXCLUDED.split_at,
		    split_activity_id = EXCLUDED.split_activity_id,
		    requested_at = clock_timestamp(),
		    attempts = 0,
		    failed_code = NULL,
		    last_error = NULL,
		    failed_streams_rev = NULL,
		    failed_dem_tiles = NULL,
		    failed_coverage_pct = NULL
		WHERE t.split_at IS NULL OR t.failed_code IS NOT NULL
	`, activityID, userID, string(m), nullableSource(target), splitAt, splitID)
	if err != nil {
		return fmt.Errorf("enqueue value transition: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// The conflict update locked the row it skipped: read its split.
		ps, err := PendingSplitTransition(ctx, tx, activityID)
		if err != nil {
			return err
		}
		if ps == nil {
			return fmt.Errorf("enqueue value transition: no row written and no pending split")
		}
		return &SplitInProgressError{Split: *ps}
	}
	return nil
}

// CancelValueTransitionTx deletes the metric's pending or failed transition
// of the activity in tx (a request that is carried out without the queue
// replaces it). A pending split in one step is kept: the call deletes
// nothing and returns a *SplitInProgressError (ErrValueSplitInProgress).
// The caller holds the activity's stream lock.
func CancelValueTransitionTx(ctx context.Context, tx pgx.Tx, activityID string, m valuecheck.Metric) error {
	// The row lock keeps the row as read until the transaction ends, so the
	// check and the delete act on the same request.
	var splitAt *time.Time
	var splitID, failedCode *string
	err := tx.QueryRow(ctx, `
		SELECT split_at, split_activity_id::text, failed_code
		FROM activity_value_transitions WHERE activity_id = $1 AND metric = $2
		FOR UPDATE
	`, activityID, string(m)).Scan(&splitAt, &splitID, &failedCode)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("cancel value transition: %w", err)
	}
	if ps := transitionSplit(splitAt, splitID); ps != nil && failedCode == nil {
		return &SplitInProgressError{Split: *ps}
	}
	return deleteValueTransitionTx(ctx, tx, activityID, m)
}

// deleteValueTransitionTx deletes the metric's transition row of the
// activity in tx.
func deleteValueTransitionTx(ctx context.Context, tx pgx.Tx, activityID string, m valuecheck.Metric) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM activity_value_transitions WHERE activity_id = $1 AND metric = $2
	`, activityID, string(m)); err != nil {
		return fmt.Errorf("cancel value transition: %w", err)
	}
	return nil
}

// PendingSplitTransition returns the split in one step that is pending or
// running for the activity (its elevation transition carries a split and
// has not failed), nil for none. Inside a write the caller holds the
// activity's stream lock.
func PendingSplitTransition(ctx context.Context, q Querier, activityID string) (*ValueTransitionSplit, error) {
	var splitAt *time.Time
	var splitID *string
	err := q.QueryRow(ctx, `
		SELECT split_at, split_activity_id::text
		FROM activity_value_transitions
		WHERE activity_id = $1 AND metric = $2 AND split_at IS NOT NULL AND failed_code IS NULL`,
		activityID, string(valuecheck.MetricElevation)).Scan(&splitAt, &splitID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pending split transition: %w", err)
	}
	return transitionSplit(splitAt, splitID), nil
}

// requireNoPendingSplitTx returns ErrValueSplitInProgress when a request for
// metric m must wait for a split in one step of the activity: only the
// elevation row carries a split. The caller holds the stream lock.
func requireNoPendingSplitTx(ctx context.Context, tx pgx.Tx, activityID string, m valuecheck.Metric) error {
	if m != valuecheck.MetricElevation {
		return nil
	}
	ps, err := PendingSplitTransition(ctx, tx, activityID)
	if err != nil {
		return err
	}
	if ps != nil {
		return &SplitInProgressError{Split: *ps}
	}
	return nil
}

// ClaimValueTransitions returns up to limit pending transitions of the
// user, oldest request first, leaving out the rows in skip (a run passes
// the rows that failed in it, so a failing row is retried by the next run
// instead of at once). Rows locked by a concurrent statement are skipped.
// The claim only picks work and protects nothing (the row lock ends with
// the statement): every write re-checks the row with LockValueTransitionTx.
func (db *DB) ClaimValueTransitions(ctx context.Context, userID string, limit int, skip []ValueTransitionKey) ([]ValueTransition, error) {
	if limit <= 0 {
		return nil, nil
	}
	skipActs := make([]string, len(skip))
	skipMetrics := make([]string, len(skip))
	for i, k := range skip {
		skipActs[i] = k.ActivityID
		skipMetrics[i] = string(k.Metric)
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT activity_id::text, user_id::text, metric, COALESCE(target_source, ''), requested_at, attempts,
		       split_at, split_activity_id::text
		FROM activity_value_transitions
		WHERE user_id = $1
		  AND failed_code IS NULL
		  AND (activity_id, metric) NOT IN (
		      SELECT s.a, s.m FROM unnest($3::uuid[], $4::text[]) AS s(a, m))
		ORDER BY requested_at, activity_id, metric
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, userID, limit, skipActs, skipMetrics)
	if err != nil {
		return nil, fmt.Errorf("claim value transitions: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ValueTransition, error) {
		var it ValueTransition
		var metric, target string
		var splitAt *time.Time
		var splitID *string
		err := r.Scan(&it.ActivityID, &it.UserID, &metric, &target, &it.RequestedAt, &it.Attempts, &splitAt, &splitID)
		it.Metric = valuecheck.Metric(metric)
		it.Target = valuecheck.Source(target)
		it.Split = transitionSplit(splitAt, splitID)
		return it, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim value transitions: %w", err)
	}
	return items, nil
}

func transitionSplit(at *time.Time, id *string) *ValueTransitionSplit {
	if at == nil || id == nil {
		return nil
	}
	return &ValueTransitionSplit{At: *at, NewActivityID: *id}
}

// LockValueTransitionTx locks the claimed transition's row in tx and checks
// that it is still the current request: ErrValueTransitionSuperseded when
// the row is gone, failed, targets another source or was requested again
// since the claim. Lock order: call it right after the activity's stream
// lock and before ApplyActivityTotalsTx (stream lock → transition row →
// decision rows → activity row). Every write of a transition calls it.
func LockValueTransitionTx(ctx context.Context, tx pgx.Tx, item ValueTransition) error {
	return valueTransitionCurrent(ctx, tx, item, true)
}

// ValueTransitionCurrent reads the claimed transition's row without
// locking it and returns ErrValueTransitionSuperseded when it is not the
// current request (LockValueTransitionTx's conditions). A cheap check before
// expensive work; the writes still re-check under the lock.
func (db *DB) ValueTransitionCurrent(ctx context.Context, item ValueTransition) error {
	return valueTransitionCurrent(ctx, db.Pool, item, false)
}

// valueTransitionCurrent is LockValueTransitionTx (lock) and
// ValueTransitionCurrent (no lock) in q.
func valueTransitionCurrent(ctx context.Context, q Querier, item ValueTransition, lock bool) error {
	sql, label := `
		SELECT COALESCE(target_source, ''), requested_at, failed_code
		FROM activity_value_transitions
		WHERE activity_id = $1 AND metric = $2`, "read value transition"
	if lock {
		sql, label = sql+`
		FOR UPDATE`, "lock value transition"
	}
	var target string
	var requestedAt time.Time
	var failedCode *string
	err := q.QueryRow(ctx, sql, item.ActivityID, string(item.Metric)).Scan(&target, &requestedAt, &failedCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrValueTransitionSuperseded
	}
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if failedCode != nil || valuecheck.Source(target) != item.Target || !requestedAt.Equal(item.RequestedAt) {
		return ErrValueTransitionSuperseded
	}
	return nil
}

// ErrDistanceFileUnrestorable: the stored file distance of the activity is
// unknown (a correction carried over from before value decisions) and no
// readable original file is available to restore it from.
var ErrDistanceFileUnrestorable = errors.New("the imported distance cannot be restored without an original file")

// ApplyQueuedValueDecision carries out a transition that needs no stream
// rewrite: under the activity's stream lock it re-checks the transition
// (LockValueTransitionTx) and applies the decision through
// ApplyActivityTotalsTx (opt.UserDecision is set from the item), then runs
// AfterTotalsChange after the commit. A superseded transition writes
// nothing and returns ErrValueTransitionSuperseded.
func (db *DB) ApplyQueuedValueDecision(ctx context.Context, item ValueTransition, opt TotalsOptions) (TotalsChange, error) {
	ud := UserDecision{Metric: item.Metric, Source: item.Target, Clear: item.Target == ""}
	opt.UserDecision = &ud
	var ch TotalsChange
	err := db.WithActivityStreamsLock(ctx, item.ActivityID, func(tx pgx.Tx) error {
		if err := LockValueTransitionTx(ctx, tx, item); err != nil {
			return err
		}
		var err error
		ch, err = db.ApplyActivityTotalsTx(ctx, tx, item.ActivityID, opt)
		return err
	})
	if err != nil {
		return TotalsChange{}, err
	}
	if err := db.AfterTotalsChange(ctx, ch); err != nil {
		return ch, err
	}
	return ch, nil
}

// FinishValueTransition records the outcome of a claimed transition. A
// success or a superseded run deletes the row; a transient failure counts
// the attempt and stores the error, and marks the row failed (with
// ValueTransitionFailedTransient unless res names a code) at the last
// attempt; a permanent failure marks it failed at once with res's code and
// facts. A failed row stays until the next request and is not claimed
// again. Every branch acts only while the row still carries the claimed
// requested_at and is pending: a re-request during the run keeps it.
// failed reports that this call marked the row failed.
func (db *DB) FinishValueTransition(ctx context.Context, item ValueTransition, res TransitionResult) (failed bool, err error) {
	if !res.failed() {
		if _, err := db.Pool.Exec(ctx, `
			DELETE FROM activity_value_transitions
			WHERE activity_id = $1 AND metric = $2 AND requested_at = $3 AND failed_code IS NULL
		`, item.ActivityID, string(item.Metric), item.RequestedAt); err != nil {
			return false, fmt.Errorf("finish value transition: %w", err)
		}
		return false, nil
	}
	code := res.FailedCode
	if code == "" {
		code = ValueTransitionFailedTransient
	}
	var failedCode *string
	err = db.Pool.QueryRow(ctx, `
		UPDATE activity_value_transitions
		SET attempts = attempts + 1,
		    last_error = $4,
		    failed_code = CASE WHEN $5 OR attempts + 1 >= $6 THEN $7 END,
		    failed_streams_rev = CASE WHEN $5 OR attempts + 1 >= $6 THEN $8::bigint END,
		    failed_dem_tiles = CASE WHEN $5 OR attempts + 1 >= $6 THEN NULLIF($9, '') END,
		    failed_coverage_pct = CASE WHEN $5 OR attempts + 1 >= $6 THEN $10::double precision END
		WHERE activity_id = $1 AND metric = $2 AND requested_at = $3 AND failed_code IS NULL
		RETURNING failed_code
	`, item.ActivityID, string(item.Metric), item.RequestedAt, res.errorText(),
		res.Permanent, valueTransitionMaxAttempts, code, res.StreamsRev, res.DEMTiles, res.CoveragePct).Scan(&failedCode)
	if errors.Is(err, pgx.ErrNoRows) {
		// Requested again, cancelled or the activity deleted meanwhile.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("finish value transition: record failure: %w", err)
	}
	return failedCode != nil, nil
}

// FailValueTransition marks the user's pending transition of the activity
// and metric failed (ValueTransitionFailedTransient) with errText after the
// workers processing it died repeatedly (LeaseJob.Crashed), whatever its
// attempts. failed is false when no such transition is pending.
func (db *DB) FailValueTransition(ctx context.Context, userID, activityID string, m valuecheck.Metric, errText string) (failed bool, err error) {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE activity_value_transitions
		SET attempts = attempts + 1,
		    last_error = $4,
		    failed_code = $5
		WHERE activity_id = $1::uuid AND user_id = $2 AND metric = $3 AND failed_code IS NULL
	`, activityID, userID, string(m), errText, ValueTransitionFailedTransient)
	if err != nil {
		return false, fmt.Errorf("fail value transition: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ValueTransitionState is the state of one metric's transition for the
// read path.
type ValueTransitionState struct {
	// Target is the requested source; Clear marks a request to clear the
	// decision (Target "").
	Target valuecheck.Source
	Clear  bool
	// State is ValueTransitionPending or ValueTransitionFailed.
	State       string
	FailedCode  string
	RequestedAt time.Time
	// FailedStreamsRev, FailedDEMTiles and FailedCoveragePct are the facts
	// a failure was measured on (nil / "" while pending or not measured).
	FailedStreamsRev  *int64
	FailedDEMTiles    string
	FailedCoveragePct *float64
	// Split is the split the transition carries out (nil for none).
	Split *ValueTransitionSplit
}

// ValueTransitionStates returns the pending and failed transitions of the
// activity per metric (no entry for a metric without one).
func ValueTransitionStates(ctx context.Context, q Querier, activityID string) (map[valuecheck.Metric]ValueTransitionState, error) {
	rows, err := q.Query(ctx, `
		SELECT metric, COALESCE(target_source, ''), requested_at, COALESCE(failed_code, ''),
		       failed_streams_rev, COALESCE(failed_dem_tiles, ''), failed_coverage_pct,
		       split_at, split_activity_id::text
		FROM activity_value_transitions
		WHERE activity_id = $1
	`, activityID)
	if err != nil {
		return nil, fmt.Errorf("value transition states: %w", err)
	}
	defer rows.Close()
	out := map[valuecheck.Metric]ValueTransitionState{}
	for rows.Next() {
		var metric, target string
		var st ValueTransitionState
		var splitAt *time.Time
		var splitID *string
		if err := rows.Scan(&metric, &target, &st.RequestedAt, &st.FailedCode,
			&st.FailedStreamsRev, &st.FailedDEMTiles, &st.FailedCoveragePct, &splitAt, &splitID); err != nil {
			return nil, fmt.Errorf("value transition states: %w", err)
		}
		st.Split = transitionSplit(splitAt, splitID)
		st.Target = valuecheck.Source(target)
		st.Clear = target == ""
		st.State = ValueTransitionPending
		if st.FailedCode != "" {
			st.State = ValueTransitionFailed
		}
		out[valuecheck.Metric(metric)] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("value transition states: %w", err)
	}
	return out, nil
}

// CountPendingValueTransitions returns the number of pending transitions
// of the user.
func (db *DB) CountPendingValueTransitions(ctx context.Context, userID string) (int64, error) {
	var n int64
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM activity_value_transitions
		WHERE user_id = $1 AND failed_code IS NULL`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count value transitions: %w", err)
	}
	return n, nil
}

// ValueTransitionJobParams are the run_params of a value_transition lease
// job.
type ValueTransitionJobParams struct {
	// UserID must equal the job's user.
	UserID string `json:"user_id"`
}

// InsertValueTransitionJob inserts the user's value_transition lease job
// and returns its id. started = false: a value_transition job is already
// running for the user and drains the queue (it re-checks the queue when
// it completes); jobID is then the running job's id ("" when it completed
// in between). The caller wakes the lease runner.
func (db *DB) InsertValueTransitionJob(ctx context.Context, userID string) (jobID string, started bool, err error) {
	params, err := json.Marshal(ValueTransitionJobParams{UserID: userID})
	if err != nil {
		return "", false, err
	}
	id, started, err := db.InsertLeaseJob(ctx, userID, JobTypeValueTransition, params)
	if err != nil {
		return "", false, fmt.Errorf("insert value transition job: %w", err)
	}
	if started {
		return id, true, nil
	}
	id, err = db.GetRunningBackgroundJobID(ctx, userID, JobTypeValueTransition)
	if err != nil {
		return "", false, fmt.Errorf("running value transition job: %w", err)
	}
	return id, false, nil
}

// EnsureValueTransitionJobs inserts a value_transition job for every user
// with pending transitions and no running job, and returns how many it
// inserted (the sweep that restores a job lost by a crash or a
// complete-vs-enqueue race). Concurrent sweeps of several processes are
// safe: the unique running-job index lets one insert win.
func (db *DB) EnsureValueTransitionJobs(ctx context.Context) (int, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT q.user_id::text
		FROM activity_value_transitions q
		WHERE q.failed_code IS NULL
		  AND NOT EXISTS (
			SELECT 1 FROM background_jobs j
			WHERE j.user_id = q.user_id::text
			  AND j.job_type = $1
			  AND j.status = 'running'
		)
		ORDER BY 1
	`, JobTypeValueTransition)
	if err != nil {
		return 0, fmt.Errorf("users with pending value transitions: %w", err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("users with pending value transitions: %w", err)
	}
	n := 0
	for _, u := range users {
		_, started, err := db.InsertValueTransitionJob(ctx, u)
		if err != nil {
			return n, err
		}
		if started {
			n++
		}
	}
	return n, nil
}
