package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Bulk value actions over the open value items of the user's activities:
//
//	POST /api/v1/activities/value-decisions/bulk
//	{"action": "acknowledge"|"apply_suggested"|"ignore"|"revert_auto",
//	 "activity_ids": ["<uuid>", …],   // optional, at most 5000 of the user's activities
//	 "metrics": ["distance", …]}       // optional, default all three
//
// The request counts the activities with a matching item and starts the
// user's value_bulk job, which carries out every item through the same
// write path as the single-activity value decision API
// (applyUserValueDecision, AcknowledgeActivityValueDecision). A user
// decision and an availability fallback are never touched.

// Problem codes of the bulk value actions.
const (
	valueCodeInvalidBulkAction = "invalid_value_bulk_action"
	valueCodeInvalidBulkIDs    = "invalid_value_bulk_ids"
	valueCodeBulkRunning       = "already_running"
)

// valueBulkBatchSize is the number of activities a value_bulk job lists
// per batch (a variable for tests).
var valueBulkBatchSize = 50

// valueBulkAfterActivity is called after each activity of a value_bulk job
// in tests; nil in production.
var valueBulkAfterActivity func(activityID string)

// valueBulkBeforeRunningLookup runs between a refused job insert and the
// running-job lookup in tests; nil in production.
var valueBulkBeforeRunningLookup func()

// valueBulkMaxBody caps the request body (5000 ids fit easily).
const valueBulkMaxBody = 1 << 20

type valueBulkRequest struct {
	Action      string    `json:"action"`
	ActivityIDs *[]string `json:"activity_ids"`
	Metrics     *[]string `json:"metrics"`
}

type valueBulkResponse struct {
	JobID      string `json:"job_id"`
	Activities int64  `json:"activities"`
}

// BulkValueDecisions starts a bulk value action.
//
// POST /api/v1/activities/value-decisions/bulk
//
// Actions (per metric item of an activity):
//   - acknowledge: open decisions of origin auto or device_rule are
//     acknowledged; hints are not touched;
//   - apply_suggested: open hints with a suggested source get a user
//     decision of that source;
//   - ignore: open hints get a user decision file (acknowledged by
//     itself); open automatic decisions are not touched;
//   - revert_auto: decisions of origin auto (open or acknowledged) get a
//     user decision file; device_rule decisions stay with their rule.
//
// Without activity_ids every matching item of the user is selected; with
// them the items of those activities and of the parts hidden under them
// (multisport children, recording-group secondaries, fusion sources) are,
// matching the activities the list filter value_review=open shows. 400
// for an unknown action (invalid_value_bulk_action) or metric
// (invalid_value_metric), and for activity_ids that are empty, malformed,
// more than 5000 or not all the user's activities (invalid_value_bulk_ids).
// No matching item → 200 {"job_id": "", "activities": 0} without a job;
// else 202 {"job_id", "activities": n} with n the activities with a
// matching item now; 409 already_running with job_id while the user's
// value_bulk job runs. Progress and counts: GET /value-jobs/{job_id}.
func (h *Handler) BulkValueDecisions(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req valueBulkRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, valueBulkMaxBody)).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	action := database.ValueBulkAction(req.Action)
	if !slices.Contains(database.ValueBulkActions, action) {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"action must be acknowledge, apply_suggested, ignore or revert_auto", valueCodeInvalidBulkAction, r.URL.Path)
		return
	}
	metrics, ok := valueBulkMetrics(req.Metrics)
	if !ok {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"metrics must list distance, elevation or moving_time", valueCodeInvalidMetric, r.URL.Path)
		return
	}
	sel := database.ValueBulkSelection{UserID: userID, Action: action, Metrics: metrics}
	if req.ActivityIDs != nil {
		ids, msg := valueBulkActivityIDs(*req.ActivityIDs)
		if msg == "" {
			n, err := h.DB.CountOwnedActivities(r.Context(), userID, ids)
			if err != nil {
				slog.Error("value bulk: check activity ids failed", "error", err)
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to check activities", r.URL.Path)
				return
			}
			if n != len(ids) {
				msg = "activity_ids must be ids of your activities"
			}
		}
		if msg != "" {
			httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", msg, valueCodeInvalidBulkIDs, r.URL.Path)
			return
		}
		sel.ActivityIDs = ids
	}
	n, err := h.DB.CountValueBulkActivities(r.Context(), sel)
	if err != nil {
		slog.Error("value bulk: count failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to count value items", r.URL.Path)
		return
	}
	if n == 0 {
		httputil.WriteJSON(w, http.StatusOK, valueBulkResponse{JobID: "", Activities: 0})
		return
	}
	jobID, started, err := h.startValueBulkJob(r.Context(), sel)
	if err != nil {
		slog.Error("value bulk: start job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to start bulk value action", r.URL.Path)
		return
	}
	if !started {
		httputil.WriteProblemWithJob(w, http.StatusConflict, "Conflict",
			"a bulk value action is already running", valueCodeBulkRunning, jobID, r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, valueBulkResponse{JobID: jobID, Activities: n})
}

// valueBulkMetrics returns the requested metrics in a fixed order, all
// three when the list is absent; ok is false for an empty list or an
// unknown metric.
func valueBulkMetrics(raw *[]string) ([]valuecheck.Metric, bool) {
	all := []valuecheck.Metric{valuecheck.MetricDistance, valuecheck.MetricElevation, valuecheck.MetricMovingTime}
	if raw == nil {
		return all, true
	}
	if len(*raw) == 0 {
		return nil, false
	}
	want := map[valuecheck.Metric]bool{}
	for _, s := range *raw {
		m, known := valueDecisionMetrics[s]
		if !known {
			return nil, false
		}
		want[m] = true
	}
	out := make([]valuecheck.Metric, 0, len(want))
	for _, m := range all {
		if want[m] {
			out = append(out, m)
		}
	}
	return out, true
}

// valueBulkActivityIDs validates and de-duplicates an explicit id list;
// msg is the reason it is refused.
func valueBulkActivityIDs(raw []string) (ids []string, msg string) {
	if len(raw) == 0 {
		return nil, "activity_ids must not be empty; omit it to select all activities"
	}
	if len(raw) > database.MaxValueBulkActivityIDs {
		return nil, fmt.Sprintf("activity_ids takes at most %d ids", database.MaxValueBulkActivityIDs)
	}
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, "activity_ids must be activity ids"
		}
		id := u.String()
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, ""
}

// startValueBulkJob inserts the user's value_bulk job and wakes the lease
// runner. When a job is already running it returns that job's id with
// started = false; a running job that completes between the insert and the
// lookup leaves no id, so the insert is tried once more.
func (h *Handler) startValueBulkJob(ctx context.Context, sel database.ValueBulkSelection) (jobID string, started bool, err error) {
	params, err := json.Marshal(database.ValueBulkJobParams{
		UserID: sel.UserID, Action: sel.Action, Metrics: sel.Metrics, ActivityIDs: sel.ActivityIDs,
	})
	if err != nil {
		return "", false, err
	}
	for range 2 {
		jobID, started, err = h.DB.InsertLeaseJob(ctx, sel.UserID, database.JobTypeValueBulk, params)
		if err != nil {
			return "", false, err
		}
		if started {
			h.wakeLeaseJobs()
			return jobID, true, nil
		}
		if hook := valueBulkBeforeRunningLookup; hook != nil {
			hook()
		}
		running, err := h.DB.GetRunningBackgroundJobID(ctx, sel.UserID, database.JobTypeValueBulk)
		if err != nil {
			return "", false, err
		}
		if running != "" {
			return running, false, nil
		}
	}
	return "", false, errors.New("value bulk job neither started nor running")
}

// valueBulkLease holds the job's progress and renews its lease. The job
// loop and the heartbeat share it; mu serialises the renewals.
type valueBulkLease struct {
	db       *database.DB
	job      *database.LeaseJob
	workerID string
	ttl      time.Duration

	mu       sync.Mutex
	cursor   string
	counts   database.ValueBulkJobCounts
	retries  *int
	lastSeen time.Time
}

// advance stores cursor, progress and counts and renews the lease;
// database.ErrLeaseLost when another worker holds the job now.
func (l *valueBulkLease) advance(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.db.AdvanceLeaseJobMetadata(ctx, l.job.ID, l.workerID, l.cursor, l.counts.Processed,
		database.MarshalValueBulkMetadata(l.counts), l.ttl)
	if err == nil {
		*l.retries = 0
		l.lastSeen = time.Now()
	}
	return err
}

// record counts one finished activity.
func (l *valueBulkLease) record(activityID string, o valueBulkOutcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cursor = activityID
	l.counts.Processed++
	l.counts.Changed += o.changed
	l.counts.Queued += o.queued
	l.counts.Skipped += o.skipped
	l.counts.Errors += o.errors
}

func (l *valueBulkLease) snapshot() (cursor string, meta []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cursor, database.MarshalValueBulkMetadata(l.counts)
}

// heartbeat renews the lease every third of its length while an activity
// runs; it cancels the run when the lease is lost.
func (l *valueBulkLease) heartbeat(ctx context.Context, cancel context.CancelCauseFunc) {
	t := time.NewTicker(max(l.ttl/3, time.Second))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		l.mu.Lock()
		due := time.Since(l.lastSeen) >= l.ttl/3
		l.mu.Unlock()
		if !due {
			continue
		}
		if err := l.advance(ctx); err != nil {
			if errors.Is(err, database.ErrLeaseLost) {
				cancel(database.ErrLeaseLost)
				return
			}
			if ctx.Err() == nil {
				slog.Warn("value_bulk job: lease renewal failed", "job_id", l.job.ID, "error", err)
			}
		}
	}
}

// runValueBulkJob runs a claimed value_bulk job: it lists the activities
// with matching items after the job's cursor, valueBulkBatchSize per batch
// (the selection is evaluated again for every batch), carries out each
// item (valueBulkActivity), starts the user's value_transition job once
// per batch with queued items, and stores cursor, progress and counts
// after every batch. The lease is renewed while an activity runs; once it
// is lost the run stops. Each item re-reads its row and writes with its
// version, so a repeated batch changes nothing twice.
//
// It returns database.ErrLeaseLost when another worker took the job over,
// ctx.Err() when ctx ended (the caller releases the lease), and nil once
// the job is completed or failed, or released for a later retry after a
// transient database failure.
func (h *Handler) runValueBulkJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	db := h.DB
	fail := func(msg string) error {
		slog.Error("value_bulk job failed", "job_id", job.ID, "user_id", job.UserID, "error", msg)
		return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, database.LeaseJobCompletion{Failed: true, Error: msg})
	}
	var params database.ValueBulkJobParams
	if err := json.Unmarshal(job.Params, &params); err != nil {
		return fail("invalid params")
	}
	if params.UserID != "" && params.UserID != job.UserID {
		return fail("params user does not match the job user")
	}
	if _, err := uuid.Parse(job.UserID); err != nil {
		return fail("invalid user")
	}
	if !slices.Contains(database.ValueBulkActions, params.Action) {
		return fail("invalid action")
	}
	if len(params.Metrics) == 0 {
		return fail("no metrics")
	}
	for _, m := range params.Metrics {
		if _, ok := valueDecisionMetrics[string(m)]; !ok {
			return fail("invalid metric")
		}
	}
	if len(params.ActivityIDs) > database.MaxValueBulkActivityIDs {
		return fail("too many activity ids")
	}
	for _, id := range params.ActivityIDs {
		if _, err := uuid.Parse(id); err != nil {
			return fail("invalid activity id")
		}
	}
	sel := database.ValueBulkSelection{
		UserID: job.UserID, Action: params.Action, Metrics: params.Metrics, ActivityIDs: params.ActivityIDs,
	}

	counts, ok, err := database.ValueBulkCountsFromMetadata(job.Metadata)
	if err != nil || !ok {
		counts = database.ValueBulkJobCounts{}
	}
	counts.Action = params.Action
	retries := database.LeaseJobRetries(job.Metadata)
	lease := &valueBulkLease{
		db: db, job: job, workerID: workerID, ttl: ttl,
		cursor: job.Cursor, counts: counts, retries: &retries, lastSeen: time.Now(),
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	var hb sync.WaitGroup
	hb.Go(func() { lease.heartbeat(runCtx, cancel) })
	defer func() {
		cancel(nil)
		hb.Wait()
	}()

	stop := func() error {
		if errors.Is(context.Cause(runCtx), database.ErrLeaseLost) {
			return database.ErrLeaseLost
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return runCtx.Err()
	}
	onErr := func(err error) error {
		if runCtx.Err() != nil {
			return stop()
		}
		lease.mu.Lock()
		defer lease.mu.Unlock()
		return db.LeaseJobLoopError(ctx, job, workerID, &retries, err, database.CompleteJobOptions{})
	}

	if job.ProgressTotal == 0 && job.Cursor == "" {
		total, err := db.CountValueBulkActivities(runCtx, sel)
		if err != nil {
			return onErr(err)
		}
		if err := db.SetLeaseJobTotal(runCtx, job.ID, workerID, total); err != nil {
			return onErr(err)
		}
	}

	for {
		if runCtx.Err() != nil {
			return stop()
		}
		cursor, _ := lease.snapshot()
		items, err := db.ValueBulkBatch(runCtx, sel, cursor, valueBulkBatchSize)
		if err != nil {
			return onErr(err)
		}
		if len(items) == 0 {
			break
		}
		queued := false
		for _, it := range items {
			if runCtx.Err() != nil {
				return stop()
			}
			o := h.valueBulkActivity(runCtx, job.UserID, params.Action, it)
			if runCtx.Err() != nil {
				return stop()
			}
			lease.record(it.ActivityID, o)
			queued = queued || o.queued > 0
			if hook := valueBulkAfterActivity; hook != nil {
				hook(it.ActivityID)
			}
		}
		if queued {
			if _, err := h.startValueTransitionJob(runCtx, job.UserID); err != nil && runCtx.Err() == nil {
				// The transitions are committed; the runner's sweep starts the job.
				slog.Warn("value_bulk job: start value transition job failed", "job_id", job.ID, "user_id", job.UserID, "error", err)
			}
		}
		if err := lease.advance(runCtx); err != nil {
			return onErr(err)
		}
	}

	_, meta := lease.snapshot()
	return db.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, database.LeaseJobCompletion{Metadata: meta})
}

// valueBulkOutcome counts the metric items of one activity.
type valueBulkOutcome struct {
	changed, queued, skipped, errors int64
}

// valueBulkActivity carries out the action on the listed metrics of one
// activity. Each item re-reads its row first and writes with the row's
// version, so an item another request changed meanwhile is skipped rather
// than overwritten.
func (h *Handler) valueBulkActivity(ctx context.Context, userID string, action database.ValueBulkAction, it database.ValueBulkBatchItem) valueBulkOutcome {
	var out valueBulkOutcome
	rows, err := h.DB.ValueBulkRows(ctx, userID, it.ActivityID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("value_bulk job: read activity failed", "user_id", userID, "activity_id", it.ActivityID, "error", err)
		}
		out.errors += int64(len(it.Metrics))
		return out
	}
	// The value check (for the suggested source) is read once, when the
	// first hint needs it.
	var vc *database.ActivityValueCheck
	var vcErr error
	vcRead := false
	for _, m := range it.Metrics {
		if ctx.Err() != nil {
			return out
		}
		row := rows[m]
		if !row.Selected(action) {
			out.skipped++
			continue
		}
		version := row.Version
		var res database.RequestResult
		switch action {
		case database.ValueBulkAcknowledge:
			err = h.DB.AcknowledgeActivityValueDecision(ctx, it.ActivityID, m, &version)
		case database.ValueBulkApplySuggested:
			if !vcRead {
				vc, vcErr = h.DB.GetActivityValueCheck(ctx, it.ActivityID)
				vcRead = true
			}
			if err = vcErr; err != nil {
				break
			}
			if vc == nil {
				err = database.ErrValueCheckNotApplicable
				break
			}
			sug := vc.Metric(m).Suggested
			if sug == nil {
				out.skipped++
				continue
			}
			res, err = h.applyUserValueDecision(ctx, userID, it.ActivityID, database.UserDecision{
				Metric: m, Source: sug.Source, SourceActivityID: sug.SourceActivityID, IfVersion: &version,
			})
		case database.ValueBulkIgnore, database.ValueBulkRevertAuto:
			res, err = h.applyUserValueDecision(ctx, userID, it.ActivityID, database.UserDecision{
				Metric: m, Source: valuecheck.SourceFile, IfVersion: &version,
			})
		}
		switch {
		case err == nil && res.Queued:
			out.queued++
		case err == nil:
			out.changed++
		case ctx.Err() != nil:
			return out
		case valueBulkSkip(err):
			out.skipped++
		default:
			out.errors++
			slog.Warn("value_bulk job: item failed", "user_id", userID, "activity_id", it.ActivityID,
				"metric", m, "action", action, "error", err)
		}
	}
	return out
}

// valueBulkSkip reports whether a refused item counts as skipped: the row
// changed since it was read, nothing is left to do, the source went away,
// the activity is gone or not checked, or a split in one step must finish
// first. Any other refusal (e.g. an imported value that cannot be
// restored) is an error.
func valueBulkSkip(err error) bool {
	return errors.Is(err, database.ErrValueDecisionVersion) ||
		errors.Is(err, database.ErrValueNothingToAcknowledge) ||
		errors.Is(err, database.ErrValueSourceUnavailable) ||
		errors.Is(err, database.ErrValueCheckNotApplicable) ||
		errors.Is(err, database.ErrValueSplitInProgress) ||
		errors.Is(err, database.ErrActivityNotFound) ||
		errors.Is(err, pgx.ErrNoRows)
}
