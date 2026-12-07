package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// JobTypeValueCheck is the lease job that re-evaluates the plausibility
// decisions of a user's stored activities (no re-parse). It is started
// only on request; nothing starts it after a deploy.
const JobTypeValueCheck = "value_check"

// JobTypeStreamRecompute is the lease job that drains a user's rows of
// activity_derived_recompute_queue: it recomputes the results derived from
// the effective stream of each queued activity without re-parsing.
const JobTypeStreamRecompute = "stream_recompute"

// valueCheckJobBatch is the number of activities read per batch.
const valueCheckJobBatch = 50

// ValueCheckJobParams are the run_params of a value_check job.
type ValueCheckJobParams struct {
	// UserID must equal the job's user (a job never touches another
	// user's activities).
	UserID string `json:"user_id"`
	// ActivityIDs limits the run to these activities of the user; empty
	// runs over all of them.
	ActivityIDs []string `json:"activity_ids,omitempty"`
	// DryRun plans without writing and stores only the counts.
	DryRun bool `json:"dry_run"`
}

// ValueCheckMetricCounts count, per metric, what a re-evaluation decided
// or (dry run) would decide, compared with the stored decisions.
type ValueCheckMetricCounts struct {
	// Auto / DeviceRule: a new or changed decision of that origin.
	Auto       int64 `json:"auto"`
	DeviceRule int64 `json:"device_rule"`
	// Hints: a shown hint.
	Hints int64 `json:"hints"`
	// Removals: an automatic (auto or device_rule) decision is removed.
	Removals int64 `json:"removals"`
}

func (c *ValueCheckMetricCounts) add(o ValueCheckMetricCounts) {
	c.Auto += o.Auto
	c.DeviceRule += o.DeviceRule
	c.Hints += o.Hints
	c.Removals += o.Removals
}

// ValueCheckJobCounts are stored in the job's metadata after every batch.
type ValueCheckJobCounts struct {
	DryRun bool `json:"dry_run"`
	// Processed activities (including skipped multisport parents and
	// failed ones).
	Processed int64 `json:"processed"`
	// Changed: activities whose effective totals changed (not in a dry
	// run).
	Changed int64 `json:"changed"`
	// Errors: activities that could not be checked.
	Errors int64 `json:"errors"`
	// Activities counts activities with at least one metric of the kind
	// (e.g. Activities.Auto = activities that get an auto decision).
	Activities ValueCheckMetricCounts `json:"activities"`
	// Metrics counts per metric.
	Metrics map[valuecheck.Metric]ValueCheckMetricCounts `json:"metrics"`
}

type valueCheckJobMetadata struct {
	ValueCheck *ValueCheckJobCounts `json:"value_check,omitempty"`
}

// ValueCheckCountsFromMetadata reads the counts a value_check job stored in
// its metadata; ok is false when there are none.
func ValueCheckCountsFromMetadata(metadata []byte) (ValueCheckJobCounts, bool, error) {
	if len(metadata) == 0 {
		return ValueCheckJobCounts{}, false, nil
	}
	var m valueCheckJobMetadata
	if err := json.Unmarshal(metadata, &m); err != nil {
		return ValueCheckJobCounts{}, false, err
	}
	if m.ValueCheck == nil {
		return ValueCheckJobCounts{}, false, nil
	}
	return *m.ValueCheck, true, nil
}

func (c *ValueCheckJobCounts) addActivity(per map[valuecheck.Metric]ValueCheckMetricCounts) {
	if c.Metrics == nil {
		c.Metrics = map[valuecheck.Metric]ValueCheckMetricCounts{}
	}
	var sum ValueCheckMetricCounts
	for m, mc := range per {
		cur := c.Metrics[m]
		cur.add(mc)
		c.Metrics[m] = cur
		sum.add(mc)
	}
	flag := func(n int64) int64 {
		if n > 0 {
			return 1
		}
		return 0
	}
	c.Activities.add(ValueCheckMetricCounts{
		Auto: flag(sum.Auto), DeviceRule: flag(sum.DeviceRule),
		Hints: flag(sum.Hints), Removals: flag(sum.Removals),
	})
}

// ValueTotalsPreview is what ApplyActivityTotals would decide for an
// activity right now.
type ValueTotalsPreview struct {
	// IsParent: a multisport parent; nothing is planned.
	IsParent bool
	Metrics  map[valuecheck.Metric]ValueCheckMetricCounts
}

// PreviewActivityTotals plans the re-evaluation of an activity's stored
// totals (ApplyActivityTotals without new file values) in a read-only
// transaction: no locks, no cache write, no decision or column change.
func (db *DB) PreviewActivityTotals(ctx context.Context, activityID string) (ValueTotalsPreview, error) {
	var out ValueTotalsPreview
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, fmt.Errorf("begin value preview: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read only
	p, err := prepareActivityTotalsTx(ctx, tx, activityID, TotalsOptions{}, preparePreview)
	if err != nil {
		return out, err
	}
	if p.Act.IsParent {
		out.IsParent = true
		return out, nil
	}
	out.Metrics = decisionCounts(p.State, p.Plan)
	return out, nil
}

// decisionCounts compares the planned decisions with the stored ones.
func decisionCounts(st totalsState, plan totalsPlan) map[valuecheck.Metric]ValueCheckMetricCounts {
	out := map[valuecheck.Metric]ValueCheckMetricCounts{}
	for _, m := range valueMetrics {
		mp := plan.Metrics[m]
		if mp == nil {
			continue
		}
		var c ValueCheckMetricCounts
		stored := st.Rows[m].Decision
		if d := mp.Decision; d != nil && !d.equal(stored) {
			switch d.Origin {
			case valuecheck.OriginAuto:
				c.Auto = 1
			case valuecheck.OriginDeviceRule:
				c.DeviceRule = 1
			}
		}
		if mp.Decision == nil && stored != nil && stored.Origin != valuecheck.OriginUser {
			c.Removals = 1
		}
		if mp.Hint == valuecheck.HintShown {
			c.Hints = 1
		}
		out[m] = c
	}
	return out
}

// RunValueCheckJob runs a claimed value_check job to its end: it walks the
// user's activities in id order after the job's cursor, 50 per batch, and
// re-evaluates each with ApplyActivityTotals (no file values; a bulk run)
// or, in a dry run, with PreviewActivityTotals. After every batch, and
// whenever a third of the lease has passed, it stores cursor, progress and
// counts and renews the lease. Each step is idempotent (the check cache
// and unchanged rows), so a takeover after a crash repeats at most the
// steps after the last stored cursor.
//
// It returns ErrLeaseLost when another worker took the job over (the
// worker must stop), ctx.Err() when ctx ended (the caller should release
// the lease), and nil once the job is completed or failed, or released
// for a later retry after a transient database failure.
func (db *DB) RunValueCheckJob(ctx context.Context, job *LeaseJob, workerID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	fail := func(msg string) error {
		return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, LeaseJobCompletion{Failed: true, Error: msg})
	}

	var params ValueCheckJobParams
	if err := json.Unmarshal(job.Params, &params); err != nil {
		return fail("invalid params")
	}
	if params.UserID != "" && params.UserID != job.UserID {
		return fail("params user does not match the job user")
	}
	if _, err := uuid.Parse(job.UserID); err != nil {
		return fail("invalid user")
	}
	for _, id := range params.ActivityIDs {
		if _, err := uuid.Parse(id); err != nil {
			return fail("invalid activity id")
		}
	}
	var filter []string
	if len(params.ActivityIDs) > 0 {
		filter = params.ActivityIDs
	}

	counts, ok, err := ValueCheckCountsFromMetadata(job.Metadata)
	if err != nil || !ok {
		counts = ValueCheckJobCounts{}
	}
	counts.DryRun = params.DryRun
	metadata := func() []byte {
		b, _ := json.Marshal(valueCheckJobMetadata{ValueCheck: &counts})
		return b
	}

	// retries counts consecutive transient failures; a successful advance
	// resets it (also in the stored metadata).
	retries := LeaseJobRetries(job.Metadata)
	onErr := func(err error) error {
		return db.valueCheckJobError(ctx, job, workerID, &retries, err)
	}

	if job.ProgressTotal == 0 && job.Cursor == "" {
		var total int64
		if err := valueCheckJobFault("count"); err != nil {
			return onErr(fmt.Errorf("count activities: %w", err))
		}
		if err := db.Pool.QueryRow(ctx, `
			SELECT count(*) FROM activities
			WHERE user_id = $1::uuid
			  AND ($2::uuid[] IS NULL OR id = ANY($2::uuid[]))`,
			job.UserID, filter).Scan(&total); err != nil {
			return onErr(fmt.Errorf("count activities: %w", err))
		}
		if err := db.SetLeaseJobTotal(ctx, job.ID, workerID, total); err != nil {
			return onErr(err)
		}
	}

	cursor := job.Cursor
	progress := job.ProgressCurrent
	lastAdvance := time.Now()
	advance := func() error {
		err := db.AdvanceLeaseJobMetadata(ctx, job.ID, workerID, cursor, progress, metadata(), ttl)
		lastAdvance = time.Now()
		if err == nil {
			retries = 0
		}
		return err
	}

	for {
		ids, err := db.valueCheckJobBatch(ctx, job.UserID, cursor, filter)
		if err != nil {
			return onErr(err)
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := db.valueCheckJobStep(ctx, id, params.DryRun, &counts); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				counts.Errors++
				slog.Warn("value_check job: activity failed",
					"job_id", job.ID, "user_id", job.UserID, "activity_id", id, "error", err)
			}
			counts.Processed++
			progress++
			cursor = id
			if time.Since(lastAdvance) > ttl/3 {
				if err := advance(); err != nil {
					return onErr(err)
				}
			}
		}
		if err := advance(); err != nil {
			return onErr(err)
		}
	}

	return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, LeaseJobCompletion{
		Metadata: metadata(),
		// A dry run is a preview the caller polls; no notification.
		Notify: CompleteJobOptions{SuppressSuccessNotification: params.DryRun},
	})
}

// Transient failures of the job loop (listing, counting, storing
// progress) release the lease for a backoff instead of failing the job;
// after valueCheckJobMaxRetries consecutive ones the job fails.
const valueCheckJobMaxRetries = 5

// valueCheckJobBackoff is the wait before the n-th retry (n >= 1):
// 1, 2, 4, 8, 16 minutes.
func valueCheckJobBackoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	return time.Minute << min(n-1, 4)
}

// valueCheckJobFault injects errors into the job loop in tests; nil in
// production.
var valueCheckJobFaultHook func(stage string) error

func valueCheckJobFault(stage string) error {
	if valueCheckJobFaultHook == nil {
		return nil
	}
	return valueCheckJobFaultHook(stage)
}

// valueCheckJobError maps an error of the job loop: a lost lease and an
// ended ctx are returned as they are. A transient database error
// (IsTransientDBError) releases the lease with the stored cursor intact
// and a backoff before the next claim, until the retry budget is spent;
// then, and for any other error, the job fails.
func (db *DB) valueCheckJobError(ctx context.Context, job *LeaseJob, workerID string, retries *int, err error) error {
	if errors.Is(err, ErrLeaseLost) {
		return ErrLeaseLost
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	bg := context.WithoutCancel(ctx)
	msg := err.Error()
	if IsTransientDBError(err) {
		n := *retries + 1
		if n <= valueCheckJobMaxRetries {
			backoff := valueCheckJobBackoff(n)
			slog.Warn("value_check job: transient failure, retrying later",
				"job_id", job.ID, "user_id", job.UserID, "attempt", n, "backoff", backoff, "error", err)
			if rerr := db.RetryLeaseJobLater(bg, job.ID, workerID, n, backoff); rerr != nil {
				return rerr
			}
			*retries = n
			return nil
		}
		msg = fmt.Sprintf("giving up after %d transient failures: %v", valueCheckJobMaxRetries, err)
	}
	slog.Error("value_check job failed", "job_id", job.ID, "user_id", job.UserID, "error", msg)
	if cerr := db.CompleteLeaseJob(bg, job.ID, workerID, LeaseJobCompletion{Failed: true, Error: msg}); cerr != nil {
		return cerr
	}
	return nil
}

// valueCheckJobBatch returns the next activity ids of the user after
// cursor in id order.
func (db *DB) valueCheckJobBatch(ctx context.Context, userID, cursor string, filter []string) ([]string, error) {
	if err := valueCheckJobFault("list"); err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT id::text FROM activities
		WHERE user_id = $1::uuid
		  AND ($2 = '' OR id > NULLIF($2, '')::uuid)
		  AND ($3::uuid[] IS NULL OR id = ANY($3::uuid[]))
		ORDER BY id
		LIMIT $4`, userID, cursor, filter, valueCheckJobBatch)
	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// valueCheckJobStep re-evaluates (or previews) one activity. An activity
// deleted since the batch was listed is skipped.
func (db *DB) valueCheckJobStep(ctx context.Context, activityID string, dryRun bool, counts *ValueCheckJobCounts) error {
	if dryRun {
		p, err := db.PreviewActivityTotals(ctx, activityID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !p.IsParent {
			counts.addActivity(p.Metrics)
		}
		return nil
	}
	ch, err := db.ApplyActivityTotals(ctx, activityID, TotalsOptions{Bulk: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if ch.EffectiveChanged {
		counts.Changed++
	}
	if ch.Decisions != nil {
		counts.addActivity(ch.Decisions)
	}
	return nil
}
