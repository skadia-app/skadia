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

// JobTypeValueTransition is the lease job that drains a user's pending rows
// of activity_value_transitions: it carries out the value source changes
// that need background work (a stream rewrite or a re-parse).
const JobTypeValueTransition = "value_transition"

// JobTypeValueBulk is the lease job that carries out one bulk value action
// (value_bulk.go) over the user's open value items.
const JobTypeValueBulk = "value_bulk"

// valueCheckJobBatch is the number of activities read per batch.
const valueCheckJobBatch = 50

// JobPhaseValueCheckPreview is the phase a value_check dry run carries from
// its insert on, so a progress display never presents a preview as a data
// change.
const JobPhaseValueCheckPreview = "value_check_preview"

// Origins of a value_check job: who asked for the run.
const (
	// ValueCheckOriginWorkshop: a re-check the user started over a
	// selection of their activities.
	ValueCheckOriginWorkshop = "workshop"
	// ValueCheckOriginDeviceRule: applying a device's value rules to the
	// device's activities.
	ValueCheckOriginDeviceRule = "device_rule"
	// ValueCheckOriginSystem: a re-check the server schedules itself after
	// a change that affects the listed activities (a device merge); no
	// user request and no device rule apply stands behind it.
	ValueCheckOriginSystem = "system"
)

// ValueCheckJobParams are the run_params of a value_check job.
type ValueCheckJobParams struct {
	// UserID must equal the job's user (a job never touches another
	// user's activities).
	UserID string `json:"user_id"`
	// Origin is ValueCheckOriginWorkshop, ValueCheckOriginDeviceRule or
	// ValueCheckOriginSystem. Jobs stored before the field existed carry none; they read as a
	// device rule run when they list activities, else as a Workshop run.
	Origin string `json:"origin"`
	// DeviceID is the device whose rules a device rule run applies.
	DeviceID string `json:"device_id,omitempty"`
	// ActivityIDs limits the run to these activities of the user. Without
	// ids and without Filter the run covers all of them.
	ActivityIDs []string `json:"activity_ids,omitempty"`
	// Filter limits the run to the user's activities that match it; it is
	// evaluated per batch, so matching activities imported during the run
	// are included. ActivityIDs and Filter exclude each other.
	Filter *ValueCheckFilter `json:"filter,omitempty"`
	// DryRun writes no decision, column, review state, transition or
	// queue row and no totals; it stores the counts and, best effort, the
	// regenerable check-cache entries it computed, so the real run that
	// follows a preview does not read the streams again.
	DryRun bool `json:"dry_run"`
}

// ValueCheckFilter selects activities like the reprocess filter of the
// activity list (ReprocessFilter, ListActivityIDsFiltered): every set
// field must match; an empty field does not filter.
type ValueCheckFilter struct {
	SportTypes []string   `json:"sport_types,omitempty"`
	Format     string     `json:"format,omitempty"`
	Before     *time.Time `json:"before,omitempty"`
	After      *time.Time `json:"after,omitempty"`
}

// ErrInvalidValueCheckParams: the params of a value_check run are not valid
// (ids and filter together, an unknown origin, a malformed id, or another
// user's params).
var ErrInvalidValueCheckParams = errors.New("invalid value check params")

// normalize checks the params of userID's run and fills in the origin of a
// job stored before origins existed. The returned error's text is the
// job's failure message.
func (p *ValueCheckJobParams) normalize(userID string) error {
	if p.UserID != "" && p.UserID != userID {
		return errors.New("params user does not match the job user")
	}
	if len(p.ActivityIDs) > 0 && p.Filter != nil {
		return errors.New("invalid params")
	}
	switch p.Origin {
	case "":
		p.Origin = ValueCheckOriginWorkshop
		if len(p.ActivityIDs) > 0 {
			p.Origin = ValueCheckOriginDeviceRule
		}
	case ValueCheckOriginWorkshop, ValueCheckOriginDeviceRule, ValueCheckOriginSystem:
	default:
		return errors.New("invalid params")
	}
	for _, id := range p.ActivityIDs {
		if _, err := uuid.Parse(id); err != nil {
			return errors.New("invalid activity id")
		}
	}
	return nil
}

// ParseValueCheckJobParams reads the run_params of userID's value_check
// job as the job itself reads them: the origin of a job stored before
// origins existed is filled in. Params the job would refuse return an
// error wrapping ErrInvalidValueCheckParams.
func ParseValueCheckJobParams(userID string, raw []byte) (ValueCheckJobParams, error) {
	var p ValueCheckJobParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return ValueCheckJobParams{}, fmt.Errorf("%w: %v", ErrInvalidValueCheckParams, err)
	}
	if err := p.normalize(userID); err != nil {
		return ValueCheckJobParams{}, fmt.Errorf("%w: %v", ErrInvalidValueCheckParams, err)
	}
	return p, nil
}

// valueCheckSelection is the one predicate on activities that selects the
// activities of a value_check run, shared by its count, its batches and
// CountValueCheckSelection. $1 is the user; $2–$6 are
// valueCheckSelectionArgs. A NULL parameter does not filter.
const valueCheckSelection = `user_id = $1::uuid
	  AND ($2::uuid[] IS NULL OR id = ANY($2::uuid[]))
	  AND ($3::text[] IS NULL OR sport_type = ANY($3::text[]))
	  AND ($4::text IS NULL OR original_file_format = $4::text)
	  AND ($5::timestamptz IS NULL OR started_at < $5::timestamptz)
	  AND ($6::timestamptz IS NULL OR started_at >= $6::timestamptz)`

// valueCheckSelectionArgs returns $1–$6 of valueCheckSelection. Empty
// lists and an empty format pass NULL, as ListActivityIDsFiltered skips
// them.
func valueCheckSelectionArgs(userID string, p ValueCheckJobParams) []any {
	var ids, sports []string
	var format *string
	var before, after *time.Time
	if len(p.ActivityIDs) > 0 {
		ids = p.ActivityIDs
	}
	if f := p.Filter; f != nil {
		if len(f.SportTypes) > 0 {
			sports = f.SportTypes
		}
		if f.Format != "" {
			format = new(f.Format)
		}
		before, after = f.Before, f.After
	}
	return []any{userID, ids, sports, format, before, after}
}

// CountValueCheckSelection counts the activities of userID a value_check
// run with p would process right now. Invalid params return an error
// wrapping ErrInvalidValueCheckParams.
func (db *DB) CountValueCheckSelection(ctx context.Context, userID string, p ValueCheckJobParams) (int64, error) {
	if _, err := uuid.Parse(userID); err != nil {
		return 0, fmt.Errorf("%w: invalid user", ErrInvalidValueCheckParams)
	}
	if err := p.normalize(userID); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalidValueCheckParams, err)
	}
	return db.countValueCheckSelection(ctx, userID, p)
}

func (db *DB) countValueCheckSelection(ctx context.Context, userID string, p ValueCheckJobParams) (int64, error) {
	var n int64
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE `+valueCheckSelection,
		valueCheckSelectionArgs(userID, p)...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count activities: %w", err)
	}
	return n, nil
}

// ValueCheckMetricCounts count, per metric, what a re-evaluation decided
// or (dry run) would decide, compared with the stored decisions.
type ValueCheckMetricCounts struct {
	// Auto / DeviceRule: a new or changed decision of that origin.
	Auto       int64 `json:"auto"`
	DeviceRule int64 `json:"device_rule"`
	// Hints: a shown hint after the run (a state, also counting hints
	// that were shown before).
	Hints int64 `json:"hints"`
	// NewHints: a shown hint whose stored row has no review state yet (no
	// row, or a row never shown nor confirmed), i.e. a hint the run adds.
	NewHints int64 `json:"new_hints"`
	// Removals: an automatic (auto or device_rule) decision is removed.
	Removals int64 `json:"removals"`
}

func (c *ValueCheckMetricCounts) add(o ValueCheckMetricCounts) {
	c.Auto += o.Auto
	c.DeviceRule += o.DeviceRule
	c.Hints += o.Hints
	c.NewHints += o.NewHints
	c.Removals += o.Removals
}

// ValueCheckJobCounts are stored in the job's metadata after every batch.
type ValueCheckJobCounts struct {
	DryRun bool `json:"dry_run"`
	// Processed activities (including skipped multisport parents and
	// failed ones).
	Processed int64 `json:"processed"`
	// Changed: activities whose effective totals changed, or would change
	// in a dry run.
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
		Hints: flag(sum.Hints), NewHints: flag(sum.NewHints), Removals: flag(sum.Removals),
	})
}

// ValueTotalsPreview is what ApplyActivityTotals would decide for an
// activity right now.
type ValueTotalsPreview struct {
	// IsParent: a multisport parent; nothing is planned.
	IsParent bool
	// EffectiveChanged: a governed column would change (the same
	// comparison as the write path).
	EffectiveChanged bool
	Metrics          map[valuecheck.Metric]ValueCheckMetricCounts
}

// PreviewActivityTotals plans the re-evaluation of an activity's stored
// totals (ApplyActivityTotals without new file values) without locks and
// without changing a decision, column, review state, transition or queue
// row. A check result it computes (also the speed summary completed from
// the stream) is stored in the check cache best effort, so it runs in a
// read-write transaction: the cache holds regenerable data only, and a
// later real run then finds the result without reading the stream again.
func (db *DB) PreviewActivityTotals(ctx context.Context, activityID string) (ValueTotalsPreview, error) {
	var out ValueTotalsPreview
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return out, fmt.Errorf("begin value preview: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	p, err := prepareActivityTotalsTx(ctx, tx, activityID, TotalsOptions{}, prepareDryRun)
	if err != nil {
		return out, err
	}
	if p.Act.IsParent {
		out.IsParent = true
	} else {
		out.EffectiveChanged = len(changedMetrics(p.State.Columns, p.Plan.Columns)) > 0
		out.Metrics = decisionCounts(p.State, p.Plan)
	}
	if err := tx.Commit(ctx); err != nil {
		return ValueTotalsPreview{}, fmt.Errorf("commit value preview: %w", err)
	}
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
			if st.Rows[m].ReviewState == "" {
				c.NewHints = 1
			}
		}
		out[m] = c
	}
	return out
}

// RunValueCheckJob runs a claimed value_check job to its end: it walks the
// selected activities of the user (valueCheckSelection) in id order after
// the job's cursor, 50 per batch, and re-evaluates each with
// ApplyActivityTotals (no file values; a bulk run) or, in a dry run, with
// PreviewActivityTotals. After every batch, and whenever a third of the
// lease has passed, it stores cursor, progress and counts and renews the
// lease. Each step is idempotent (the check cache and unchanged rows), so a
// takeover after a crash repeats at most the steps after the last stored
// cursor.
//
// Before every activity it reads the job row once: a cancel request
// (RequestLeaseJobCancel) completes the job as cancelled with the counts of
// the activities processed so far. Each activity is checked on its own, so
// the activities finished before the cancel keep their result and the rest
// stay as they were.
//
// It returns ErrLeaseLost when another worker took the job over or the job
// is no longer running (the worker must stop), ctx.Err() when ctx ended
// (the caller should release the lease), and nil once the job is
// completed, cancelled or failed, or released for a later retry after a
// transient database failure.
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
	if _, err := uuid.Parse(job.UserID); err != nil {
		return fail("invalid user")
	}
	if err := params.normalize(job.UserID); err != nil {
		return fail(err.Error())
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
		if err := valueCheckJobFault("count"); err != nil {
			return onErr(fmt.Errorf("count activities: %w", err))
		}
		total, err := db.countValueCheckSelection(ctx, job.UserID, params)
		if err != nil {
			return onErr(err)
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
		ids, err := db.valueCheckJobBatch(ctx, job.UserID, cursor, params)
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
			cancel, err := db.leaseJobCancelRequested(ctx, job.ID, workerID)
			if err != nil {
				return onErr(err)
			}
			if cancel {
				// Store cursor and progress with the final counts, then
				// end the job; the user asked for it, so no notification.
				if err := advance(); err != nil {
					return onErr(err)
				}
				return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, LeaseJobCompletion{
					Cancelled: true,
					Metadata:  metadata(),
				})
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
			if valueCheckJobAfterStepHook != nil {
				valueCheckJobAfterStepHook(id)
			}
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

// valueCheckJobFault injects errors into the job loop in tests; nil in
// production.
var valueCheckJobFaultHook func(stage string) error

// valueCheckJobAfterStepHook is called after each processed activity in
// tests (a seam to act between two activities); nil in production.
var valueCheckJobAfterStepHook func(activityID string)

func valueCheckJobFault(stage string) error {
	if valueCheckJobFaultHook == nil {
		return nil
	}
	return valueCheckJobFaultHook(stage)
}

// valueCheckJobError maps an error of the job loop (LeaseJobLoopError);
// a failed job notifies as usual.
func (db *DB) valueCheckJobError(ctx context.Context, job *LeaseJob, workerID string, retries *int, err error) error {
	return db.LeaseJobLoopError(ctx, job, workerID, retries, err, CompleteJobOptions{})
}

// valueCheckJobBatch returns the next selected activity ids of the user
// after cursor in id order.
func (db *DB) valueCheckJobBatch(ctx context.Context, userID, cursor string, p ValueCheckJobParams) ([]string, error) {
	if err := valueCheckJobFault("list"); err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	args := append(valueCheckSelectionArgs(userID, p), cursor, valueCheckJobBatch)
	rows, err := db.Pool.Query(ctx, `
		SELECT id::text FROM activities
		WHERE `+valueCheckSelection+`
		  AND ($7 = '' OR id > NULLIF($7, '')::uuid)
		ORDER BY id
		LIMIT $8`, args...)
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
			if p.EffectiveChanged {
				counts.Changed++
			}
			counts.addActivity(p.Metrics)
		}
		return nil
	}
	ch, err := db.ApplyActivityTotals(ctx, activityID, TotalsOptions{Bulk: true})
	// The transaction committed even when a follow-up step failed (ch is
	// then set), so the hook runs before the error is handled.
	db.notifyValueTotalsChanged(ctx, ch)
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
