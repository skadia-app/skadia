package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/publicerr"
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

// JobTypeCountingRefresh is the lease job that drains a user's rows of
// counting_changes: it refreshes the stored results that depend on which
// activities count.
const JobTypeCountingRefresh = "counting_refresh"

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
)

// Re-checks the server needs after a change of a check input (a device
// merge, a group change) are no value_check jobs: they go through the
// derived recompute queue (enqueueValueRecheckTx), so the user neither
// sees, cancels nor gets notified about them.

// ValueCheckJobParams are the run_params of a value_check job.
type ValueCheckJobParams struct {
	// UserID must equal the job's user (a job never touches another
	// user's activities).
	UserID string `json:"user_id"`
	// Origin is ValueCheckOriginWorkshop or ValueCheckOriginDeviceRule.
	// Jobs stored before the field existed carry none; they read as a
	// device rule run when they list activities, else as a Workshop run.
	Origin string `json:"origin"`
	// DeviceID is the device whose rules a device rule run applies.
	DeviceID string `json:"device_id,omitempty"`
	// ActivityIDs limits the run to these activities of the user. Without
	// ids and without Filter the run covers all of them.
	ActivityIDs []string `json:"activity_ids,omitempty"`
	// Filter limits the run to the user's activities that match it; it is
	// evaluated per batch in id order after the cursor, so matching
	// activities imported during the run are included only when their id
	// sorts after the cursor. ActivityIDs and Filter exclude each other.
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
	case ValueCheckOriginWorkshop, ValueCheckOriginDeviceRule:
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
// PreviewActivityTotals. A batch checks up to valueCheckJobMaxWorkers
// activities at once (valueCheckJobRunBatch, with the workers the
// process's budget grants, SetValueCheckExtraWorkers); without extra
// workers, and on the claim after a worker died without progress, it
// checks one activity at a time. Before every activity it stores cursor,
// progress and counts and renews the lease (LeaseRun.Begin; one at a time
// with the activity as the item in progress); a heartbeat renews the
// lease while activities run long and stops the run once the lease is
// lost.
//
// The stored cursor, progress and counts cover only the activities up to
// the highest gap-free finished prefix in id order: an activity finished
// while an earlier one still runs is counted once the earlier one is done.
// Each step is idempotent (the check cache and unchanged rows), so a
// takeover after a crash repeats at most the activities in progress.
//
// The store before every activity also reads a cancel request
// (RequestLeaseJobCancel): the run starts no further activity, waits for
// the ones in progress and completes the job as cancelled with the counts
// of the activities processed so far. Each activity is checked on its
// own, so the activities finished before the cancel keep their result and
// the rest stay as they were. A panic in one activity counts as its
// error; when the workers died on one activity repeatedly
// (LeaseJob.Crashed), the run skips it as an error.
//
// A dry run is a preview the caller polls: it sends no notification, also
// when it fails.
//
// It returns ErrLeaseLost when another worker took the job over or the job
// is no longer running (the worker must stop), ctx.Err() when ctx ended
// (the caller should release the lease), and nil once the job is
// completed, cancelled or failed, or released for a later retry after a
// transient database failure.
func (db *DB) RunValueCheckJob(ctx context.Context, job *LeaseJob, workerID string, ttl time.Duration) error {
	var params ValueCheckJobParams
	paramsErr := json.Unmarshal(job.Params, &params)
	// The phase marks a dry run from its insert on, also when the params
	// cannot be read.
	dryRun := job.Phase == JobPhaseValueCheckPreview || (paramsErr == nil && params.DryRun)
	notify := CompleteJobOptions{SuppressSuccessNotification: dryRun, SuppressFailureNotification: dryRun}
	fail := func(msg string) error {
		return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, LeaseJobCompletion{Failed: true, Error: msg, Notify: notify})
	}
	if paramsErr != nil {
		return fail("invalid params")
	}
	if _, err := uuid.Parse(job.UserID); err != nil {
		return fail("invalid user")
	}
	if err := params.normalize(job.UserID); err != nil {
		return fail(publicerr.Text(err))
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
	cursor := job.Cursor
	progress := job.ProgressCurrent
	run := db.StartLeaseRun(ctx, job, workerID, ttl, func() LeaseState {
		return LeaseState{Cursor: cursor, Progress: progress, Metadata: metadata()}
	})
	defer run.Close()
	rctx := run.Ctx()
	onErr := func(err error) error { return run.Error(err, notify) }

	if job.ProgressTotal == 0 && job.Cursor == "" {
		if err := valueCheckJobFault("count"); err != nil {
			return onErr(fmt.Errorf("count activities: %w", err))
		}
		total, err := db.countValueCheckSelection(rctx, job.UserID, params)
		if err != nil {
			return onErr(err)
		}
		if err := db.SetLeaseJobTotal(rctx, job.ID, workerID, total); err != nil {
			return onErr(err)
		}
	}

	if job.Crashed() {
		if job.Item == "" {
			return run.Complete(LeaseJobCompletion{Failed: true, Error: LeaseItemCrashedError(), Metadata: metadata(), Notify: notify})
		}
		// The activity in id order is skipped: the cursor moves past it.
		slog.Error("value_check job: skipping an activity the process ended on",
			"job_id", job.ID, "user_id", job.UserID, "activity_id", job.Item, "claims", job.Claims)
		run.Lock()
		counts.Errors++
		counts.Processed++
		progress++
		cursor = job.Item
		run.Unlock()
		if err := run.Advance(); err != nil {
			return onErr(err)
		}
	}

	// fold adds a finished activity to the stored state; the batch calls
	// it in id order for the gap-free finished prefix only.
	fold := func(id string, res valueCheckStepResult, err error) {
		if err != nil {
			slog.Warn("value_check job: activity failed",
				"job_id", job.ID, "user_id", job.UserID, "activity_id", id, "error", err)
		}
		run.Lock()
		if err != nil {
			counts.Errors++
		} else {
			res.addTo(&counts)
		}
		counts.Processed++
		progress++
		cursor = id
		run.Unlock()
		if valueCheckJobAfterStepHook != nil {
			valueCheckJobAfterStepHook(id)
		}
	}
	// after serializes the follow-up refreshes of the run's workers
	// (valueCheckJobStep).
	var after sync.Mutex
	for {
		if rctx.Err() != nil {
			return run.Stopped()
		}
		run.Lock()
		from := cursor
		run.Unlock()
		ids, err := db.valueCheckJobBatch(rctx, job.UserID, from, params)
		if err != nil {
			return onErr(err)
		}
		if len(ids) == 0 {
			break
		}
		workers, release := 1, func() {}
		// job.Claims counts the claims since the job last made progress or
		// was given back cleanly; above one, an earlier claim ended without
		// progress (a worker died, or a restart took the job over without
		// giving it back). Such a claim runs one activity at a time, so the
		// item in progress it stores is exact and a repeated death on one
		// activity ends in its skip (Crashed). job.Claims is the count at
		// claim time: progress made in this run does not reset it, so the
		// whole claim stays sequential.
		if job.Claims <= 1 {
			workers, release = db.acquireValueCheckWorkers(min(valueCheckJobMaxWorkers, len(ids)))
		}
		var keys []string
		if workers > 1 {
			if keys, err = db.valueCheckConflictKeys(rctx, ids); err != nil {
				release()
				return onErr(err)
			}
		}
		b := valueCheckBatch{
			db: db, job: job, lease: run, ids: ids, keys: keys,
			workers: workers, dryRun: params.DryRun, after: &after, fold: fold,
		}
		cancelled, err := b.run(rctx)
		release()
		if rctx.Err() != nil {
			return run.Stopped()
		}
		if err != nil {
			return onErr(err)
		}
		if cancelled {
			// Store cursor and progress with the final counts, then end
			// the job; the user asked for it, so no notification.
			run.Lock()
			meta := metadata()
			run.Unlock()
			if err := run.Advance(); err != nil {
				return onErr(err)
			}
			return run.Complete(LeaseJobCompletion{Cancelled: true, Metadata: meta})
		}
		if err := run.Advance(); err != nil {
			return onErr(err)
		}
	}

	run.Lock()
	meta := metadata()
	run.Unlock()
	return run.Complete(LeaseJobCompletion{Metadata: meta, Notify: notify})
}

// valueCheckJobMaxWorkers is the most activities one value_check run
// checks at once. Each worker beyond the first takes one connection of the
// process's budget (SetValueCheckExtraWorkers).
const valueCheckJobMaxWorkers = 4

// SetValueCheckExtraWorkers sets the number of extra workers (beyond one
// per run) the value_check runs of this process may use together, each
// holding at most one pool connection at a time; the lease runner derives
// it from the connection pool. 0 (the default) runs every value_check job
// one activity at a time. A run takes what is free for each batch, without
// waiting, and gives it back after the batch.
func (db *DB) SetValueCheckExtraWorkers(n int) {
	if n <= 0 {
		db.valueCheckExtra.Store(nil)
		return
	}
	ch := make(chan struct{}, n)
	db.valueCheckExtra.Store(&ch)
}

// acquireValueCheckWorkers returns how many workers (at least 1, at most
// want) a batch may use and the func that gives the extra ones back.
func (db *DB) acquireValueCheckWorkers(want int) (int, func()) {
	p := db.valueCheckExtra.Load()
	if p == nil || want <= 1 {
		return 1, func() {}
	}
	ch := *p
	got := 0
take:
	for got < want-1 {
		select {
		case ch <- struct{}{}:
			got++
		default:
			break take
		}
	}
	return 1 + got, func() {
		for range got {
			<-ch
		}
	}
}

// valueCheckConflictKeys returns, per id, the recording group of the
// activity ("" without one). The check of an activity reads its group
// siblings' stored state, and a sibling's check may change part of it
// (the elevation_source mirror), so a batch never checks two activities
// of one group at once and keeps their id order.
func (db *DB) valueCheckConflictKeys(ctx context.Context, ids []string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT activity_id::text, group_id::text FROM recording_group_members
		WHERE activity_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("load recording groups: %w", err)
	}
	group := map[string]string{}
	var a, g string
	if _, err := pgx.ForEachRow(rows, []any{&a, &g}, func() error {
		group[a] = g
		return nil
	}); err != nil {
		return nil, fmt.Errorf("load recording groups: %w", err)
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = group[id]
	}
	return keys, nil
}

// valueCheckBatch checks one batch of a value_check run with up to workers
// activities at once.
//
// Activities start strictly in id order: the next one starts once a
// worker is free and no running activity shares its conflict key
// (valueCheckConflictKeys); until then the start waits, so the started
// activities always form a gap-free range after the stored cursor.
// Activities may finish in any order; fold receives them in id order for
// the gap-free finished prefix, so the stored cursor, progress and counts
// never pass an activity that is not finished.
//
// Before each start the run stores its state and renews the lease
// (LeaseRun.Begin; with one worker the activity is stored as the item in
// progress, with more none is). A cancel request or a failed store stops
// further starts; the activities in progress finish (on a lost lease they
// are aborted instead, so nothing is written after it) and are folded.
// When ctx ends, the results still arriving are dropped: their activities
// are repeated after a takeover, which the idempotent steps allow.
//
// Two activities of different conflict keys share no lock: each step
// locks only its own activity's stream, rows and queue row, and the
// follow-up refreshes after a totals change (gear usage, parent
// aggregate, analytics cache), which read and write state shared between
// activities, run one at a time (after).
type valueCheckBatch struct {
	db      *DB
	job     *LeaseJob
	lease   *LeaseRun
	ids     []string
	keys    []string // nil: no conflicts
	workers int
	dryRun  bool
	after   *sync.Mutex
	fold    func(id string, res valueCheckStepResult, err error)
}

type valueCheckOutcome struct {
	i   int
	res valueCheckStepResult
	err error
}

// run checks the batch. cancelled reports a cancel request; err is the
// error of a failed store (ErrLeaseLost when the lease is lost). The
// caller checks ctx afterwards.
func (b *valueCheckBatch) run(ctx context.Context) (cancelled bool, err error) {
	sctx, abort := context.WithCancel(ctx)
	defer abort()
	results := make(chan valueCheckOutcome, len(b.ids))
	var wg sync.WaitGroup
	key := func(i int) string {
		if b.keys == nil {
			return ""
		}
		return b.keys[i]
	}
	finished := make([]*valueCheckOutcome, len(b.ids))
	busy := map[string]bool{}
	next, folded, running := 0, 0, 0
	stopping := false
	for {
		for !stopping && next < len(b.ids) && running < b.workers && (key(next) == "" || !busy[key(next)]) {
			item := ""
			if b.workers == 1 {
				item = b.ids[next]
			}
			cancel, serr := b.lease.Begin(item)
			if serr != nil {
				stopping, err = true, serr
				if errors.Is(serr, ErrLeaseLost) {
					abort()
				}
				break
			}
			if cancel {
				stopping, cancelled = true, true
				break
			}
			i := next
			if k := key(i); k != "" {
				busy[k] = true
			}
			next++
			running++
			wg.Go(func() {
				o := valueCheckOutcome{i: i}
				o.err = RecoverLeaseItem(b.job, b.ids[i], func() error {
					var serr error
					o.res, serr = b.db.valueCheckJobStep(sctx, b.ids[i], b.dryRun, b.after)
					return serr
				})
				results <- o
			})
		}
		if running == 0 {
			break
		}
		o := <-results
		running--
		if k := key(o.i); k != "" {
			delete(busy, k)
		}
		if sctx.Err() != nil {
			// Ended or aborted: drop the result, start nothing more.
			stopping = true
			continue
		}
		finished[o.i] = &o
		for folded < next && finished[folded] != nil {
			f := finished[folded]
			b.fold(b.ids[folded], f.res, f.err)
			folded++
		}
	}
	wg.Wait()
	return cancelled, err
}

// valueCheckJobFault injects errors into the job loop in tests; nil in
// production.
var valueCheckJobFaultHook func(stage string) error

// valueCheckJobAfterStepHook is called after each processed activity in
// tests (a seam to act between two activities); nil in production.
var valueCheckJobAfterStepHook func(activityID string)

// valueCheckJobStepHook is called at the start of each activity's step in
// tests (a seam inside the step); nil in production.
var valueCheckJobStepHook func(activityID string)

func valueCheckJobFault(stage string) error {
	if valueCheckJobFaultHook == nil {
		return nil
	}
	return valueCheckJobFaultHook(stage)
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

// valueCheckJobAfterChange runs AfterTotalsChange and the totals-changed
// hook after a committed change, under after when it is not nil (released
// also when a step panics).
func (db *DB) valueCheckJobAfterChange(ctx context.Context, ch TotalsChange, after *sync.Mutex) error {
	if after != nil {
		after.Lock()
		defer after.Unlock()
	}
	err := db.AfterTotalsChange(ctx, ch)
	// The transaction committed even when a follow-up step failed, so the
	// hook runs before the error is handled.
	db.notifyValueTotalsChanged(ctx, ch)
	return err
}

// valueCheckStepResult is what one activity adds to the job's counts.
type valueCheckStepResult struct {
	// counted: the activity's metrics count (not a deleted activity or a
	// multisport parent).
	counted bool
	changed bool
	metrics map[valuecheck.Metric]ValueCheckMetricCounts
}

func (r valueCheckStepResult) addTo(c *ValueCheckJobCounts) {
	if r.changed {
		c.Changed++
	}
	if r.counted && r.metrics != nil {
		c.addActivity(r.metrics)
	}
}

// valueCheckJobStep re-evaluates (or previews) one activity. An activity
// deleted since the batch was listed is skipped. after, when not nil,
// serializes the follow-up refreshes of a totals change
// (AfterTotalsChange and the totals-changed hook) with the other workers
// of the run: they recompute state shared between activities (gear usage,
// a multisport parent's aggregate) from the committed rows, and one at a
// time, each after its own commit, the last one sees every commit before
// it.
func (db *DB) valueCheckJobStep(ctx context.Context, activityID string, dryRun bool, after *sync.Mutex) (valueCheckStepResult, error) {
	var res valueCheckStepResult
	if valueCheckJobStepHook != nil {
		valueCheckJobStepHook(activityID)
	}
	if dryRun {
		p, err := db.PreviewActivityTotals(ctx, activityID)
		if errors.Is(err, pgx.ErrNoRows) {
			return res, nil
		}
		if err != nil {
			return res, err
		}
		if !p.IsParent {
			res = valueCheckStepResult{counted: true, changed: p.EffectiveChanged, metrics: p.Metrics}
		}
		return res, nil
	}
	// ApplyActivityTotals with the follow-up steps under after.
	var ch TotalsChange
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		ch, err = db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{Bulk: true})
		return err
	})
	if err == nil && (ch.EffectiveChanged || ch.GroupInputChanged) {
		err = db.valueCheckJobAfterChange(ctx, ch, after)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	return valueCheckStepResult{counted: true, changed: ch.EffectiveChanged, metrics: ch.Decisions}, nil
}
