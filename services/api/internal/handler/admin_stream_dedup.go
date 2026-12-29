// All handlers in this file MUST be registered inside the admin middleware group.
// They do NOT perform their own admin role check — they rely on RequireAdmin() middleware.
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

const (
	adminStreamDedupJobType    = "admin_stream_dedup"
	adminStreamDedupSystemUser = "00000000-0000-0000-0000-000000000000"

	defaultStreamDedupLimit          = 100
	maxStreamDedupLimit              = 1000
	defaultStreamDedupMaxScanned     = 5000
	maxStreamDedupMaxScanned         = 50000
	maxStreamDedupActivityIDs        = 500
	streamDedupKeysetBatchSize       = 200
	streamDedupProgressSaveStride    = 50
	streamDedupProgressSaveInterval  = 2 * time.Second
	maxStreamDedupReportErrors       = 200
	maxStreamDedupReportConflicts    = 200
	maxStreamDedupReportIDs          = 200
	streamDedupRecomputeTimeout      = 2 * time.Minute
	maxStreamDedupConsecutiveDBError = 10
	streamDedupRecompressNote        = "Rewriting old compressed TimescaleDB chunks leaves partially uncompressed chunks; operators with disabled compression policies or tight disk space should recompress affected chunks after bulk cleanup."
)

type adminStreamDedupRequest struct {
	UserID          string   `json:"user_id"`
	ActivityIDs     []string `json:"activity_ids"`
	ConflictMode    string   `json:"conflict_mode"`
	AfterActivityID string   `json:"after_activity_id"`
	Limit           *int     `json:"limit"`
	MaxScanned      *int     `json:"max_scanned"`
}

// StreamDedupConflictItem summarizes conflicting duplicate timestamps detected
// on a single activity.
type StreamDedupConflictItem struct {
	ActivityID     string   `json:"activity_id"`
	UserID         string   `json:"user_id"`
	ConflictGroups int      `json:"conflict_groups"`
	ConflictRows   int      `json:"conflict_rows"`
	Columns        []string `json:"columns"`
}

// StreamDedupReport is the persisted JSON report returned by the status endpoints.
type StreamDedupReport struct {
	JobID                     string                    `json:"job_id"`
	Status                    string                    `json:"status"`
	DryRun                    bool                      `json:"dry_run"`
	ConflictMode              string                    `json:"conflict_mode"`
	ScannedActivities         int                       `json:"scanned_activities"`
	AffectedActivities        int                       `json:"affected_activities"`
	CleanedActivities         int                       `json:"cleaned_activities"`
	SkippedConflictActivities int                       `json:"skipped_conflict_activities"`
	AlreadyCleanActivities    int                       `json:"already_clean_activities"`
	FailedActivities          int                       `json:"failed_activities"`
	FailedActivityIDs         []string                  `json:"failed_activity_ids,omitempty"`
	RecomputeFailedActivities int                       `json:"recompute_failed_activities,omitempty"`
	RecomputeFailedIDs        []string                  `json:"recompute_failed_activity_ids,omitempty"`
	NotFoundActivityIDs       []string                  `json:"not_found_activity_ids,omitempty"`
	TotalExtraRowsFound       int64                     `json:"total_extra_rows_found"`
	TotalRowsRemoved          int64                     `json:"total_rows_removed"`
	NextAfterActivityID       string                    `json:"next_after_activity_id"`
	Exhausted                 bool                      `json:"exhausted"`
	Conflicts                 []StreamDedupConflictItem `json:"conflicts"`
	ConflictsTruncated        bool                      `json:"conflicts_truncated,omitempty"`
	Errors                    []string                  `json:"errors"`
	ErrorsTruncated           bool                      `json:"errors_truncated,omitempty"`
	Note                      string                    `json:"note,omitempty"`
	StartedAt                 *time.Time                `json:"started_at,omitempty"`
	FinishedAt                *time.Time                `json:"finished_at,omitempty"`
	Error                     *string                   `json:"error,omitempty"`
}

type parsedStreamDedupParams struct {
	UserID          *string
	ActivityIDs     []string
	ConflictMode    string
	Policy          activityutil.ConflictPolicy
	AfterActivityID string
	Limit           int
	MaxScanned      int
	DryRun          bool
}

// AdminStreamDedupDryRun starts an async read-only scan detecting duplicate
// stream timestamps across activities.
//
// POST /api/v1/admin/streams/dedup/dry-run (ScopeAdminOps)
func (h *Handler) AdminStreamDedupDryRun(w http.ResponseWriter, r *http.Request) {
	h.startAdminStreamDedup(w, r, true)
}

// AdminStreamDedupApply starts an async cleanup job removing duplicate stream
// timestamps according to conflict_mode and recomputing targeted derived data.
//
// POST /api/v1/admin/streams/dedup/apply (ScopeAdminFull)
func (h *Handler) AdminStreamDedupApply(w http.ResponseWriter, r *http.Request) {
	h.startAdminStreamDedup(w, r, false)
}

// GetAdminStreamDedupLatest returns the latest stream deduplication job report.
//
// GET /api/v1/admin/streams/dedup/latest (ScopeAdminOps)
func (h *Handler) GetAdminStreamDedupLatest(w http.ResponseWriter, r *http.Request) {
	job, err := h.DB.GetLatestBackgroundJobByType(dbaccount.System(r.Context(), dbaccount.Jobs), adminStreamDedupSystemUser, adminStreamDedupJobType)
	if err != nil {
		slog.Error("stream dedup: load latest job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to load latest stream dedup job", r.URL.Path)
		return
	}
	if job == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no stream deduplication job found", r.URL.Path)
		return
	}
	writeStreamDedupReport(w, job)
}

// GetAdminStreamDedupJob returns the report for a specific stream deduplication
// job ID (strictly validated and normalized as UUID).
//
// GET /api/v1/admin/streams/dedup/{jobID} (ScopeAdminOps)
func (h *Handler) GetAdminStreamDedupJob(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(chi.URLParam(r, "jobID"))
	parsedID, err := uuid.Parse(rawID)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid jobID: must be a valid UUID", r.URL.Path)
		return
	}
	job, err := h.DB.GetBackgroundJobByType(dbaccount.System(r.Context(), dbaccount.Jobs), adminStreamDedupSystemUser, adminStreamDedupJobType, parsedID.String())
	if err != nil {
		slog.Error("stream dedup: load job failed", "job_id", parsedID.String(), "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to load stream dedup job", r.URL.Path)
		return
	}
	if job == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "stream deduplication job not found", r.URL.Path)
		return
	}
	writeStreamDedupReport(w, job)
}

func parseStreamDedupRequest(w http.ResponseWriter, r *http.Request, dryRun bool) (parsedStreamDedupParams, int, error) {
	var req adminStreamDedupRequest
	if r.Body != nil {
		limitedBody := http.MaxBytesReader(w, r.Body, 1<<20)
		dec := json.NewDecoder(limitedBody)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			if !errors.Is(err, io.EOF) {
				if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
					return parsedStreamDedupParams{}, http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large")
				}
				return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err)
			}
		} else {
			// Reject trailing non-whitespace tokens after the first JSON object.
			if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
				return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("request body must contain a single JSON object")
			}
		}
	}

	params := parsedStreamDedupParams{
		DryRun: dryRun,
	}

	if uid := strings.TrimSpace(req.UserID); uid != "" {
		parsed, err := uuid.Parse(uid)
		if err != nil {
			return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("invalid user_id: must be a valid UUID")
		}
		norm := parsed.String()
		params.UserID = &norm
	}

	if len(req.ActivityIDs) > maxStreamDedupActivityIDs {
		return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("activity_ids exceeds maximum of %d items", maxStreamDedupActivityIDs)
	}
	if len(req.ActivityIDs) > 0 {
		seen := make(map[string]struct{}, len(req.ActivityIDs))
		ids := make([]string, 0, len(req.ActivityIDs))
		for _, raw := range req.ActivityIDs {
			parsed, err := uuid.Parse(strings.TrimSpace(raw))
			if err != nil {
				return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("invalid activity_id %q: must be a valid UUID", raw)
			}
			norm := parsed.String()
			if _, ok := seen[norm]; ok {
				continue
			}
			seen[norm] = struct{}{}
			ids = append(ids, norm)
		}
		params.ActivityIDs = ids
	}

	mode := strings.TrimSpace(req.ConflictMode)
	if mode == "" {
		mode = "skip"
	}
	switch mode {
	case "skip":
		params.ConflictMode = "skip"
		params.Policy = activityutil.ConflictSkip
	case "most_complete":
		params.ConflictMode = "most_complete"
		params.Policy = activityutil.ConflictMostComplete
	default:
		return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("invalid conflict_mode %q: must be \"skip\" or \"most_complete\"", mode)
	}

	if after := strings.TrimSpace(req.AfterActivityID); after != "" {
		if len(params.ActivityIDs) > 0 {
			return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("after_activity_id cannot be combined with activity_ids")
		}
		parsed, err := uuid.Parse(after)
		if err != nil {
			return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("invalid after_activity_id: must be a valid UUID")
		}
		params.AfterActivityID = parsed.String()
	}

	var limit int
	if req.Limit == nil {
		if len(params.ActivityIDs) > 0 {
			limit = len(params.ActivityIDs)
		} else {
			limit = defaultStreamDedupLimit
		}
	} else {
		limit = *req.Limit
		if limit < 1 || limit > maxStreamDedupLimit {
			return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("limit must be between 1 and %d", maxStreamDedupLimit)
		}
	}
	params.Limit = limit

	var maxScanned int
	if req.MaxScanned == nil {
		if len(params.ActivityIDs) > 0 {
			maxScanned = len(params.ActivityIDs)
		} else {
			maxScanned = defaultStreamDedupMaxScanned
		}
	} else {
		maxScanned = *req.MaxScanned
		if maxScanned < 1 || maxScanned > maxStreamDedupMaxScanned {
			return parsedStreamDedupParams{}, http.StatusBadRequest, fmt.Errorf("max_scanned must be between 1 and %d", maxStreamDedupMaxScanned)
		}
	}
	params.MaxScanned = maxScanned

	return params, http.StatusOK, nil
}

func (h *Handler) startAdminStreamDedup(w http.ResponseWriter, r *http.Request, dryRun bool) {
	params, statusCode, err := parseStreamDedupRequest(w, r, dryRun)
	if err != nil {
		httputil.WriteError(w, statusCode, http.StatusText(statusCode), err.Error(), r.URL.Path)
		return
	}

	if !h.requireAdminWork(w, r) {
		return
	}
	entityName := "Stream Timestamp Dedup (apply)"
	if dryRun {
		entityName = "Stream Timestamp Dedup (dry-run)"
	}

	jobID, created, err := h.registerJobGuarded(
		dbaccount.System(r.Context(), dbaccount.Jobs),
		adminStreamDedupSystemUser,
		adminStreamDedupJobType,
		nil,
		&entityName,
		int64(params.MaxScanned),
	)
	if err != nil {
		slog.Error("stream dedup: create background job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to create stream deduplication job", r.URL.Path)
		return
	}
	if !created {
		runningID, _ := h.DB.GetRunningBackgroundJobID(dbaccount.System(r.Context(), dbaccount.Jobs), adminStreamDedupSystemUser, adminStreamDedupJobType)
		httputil.WriteJSON(w, http.StatusConflict, map[string]any{
			"status": "already_running",
			"job_id": runningID,
		})
		return
	}

	initialReport := StreamDedupReport{
		JobID:        jobID,
		Status:       "running",
		DryRun:       params.DryRun,
		ConflictMode: params.ConflictMode,
		Conflicts:    []StreamDedupConflictItem{},
		Errors:       []string{},
	}
	initCtx, cancel := context.WithTimeout(dbaccount.System(context.Background(), dbaccount.Jobs), 5*time.Second)
	_, _ = saveRunningStreamDedupReport(initCtx, h.DB, jobID, &initialReport)
	cancel()

	shutdown.Go("admin-stream-dedup:"+jobID, func(ctx context.Context) {
		h.runAdminStreamDedupJob(ctx, jobID, params)
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status":        "started",
		"job_id":        jobID,
		"dry_run":       params.DryRun,
		"conflict_mode": params.ConflictMode,
	})
}

func appendStreamDedupError(report *StreamDedupReport, msg string) {
	if len(report.Errors) >= maxStreamDedupReportErrors {
		report.ErrorsTruncated = true
		return
	}
	report.Errors = append(report.Errors, publicerr.Text(errors.New(msg)))
}

func appendStreamDedupConflict(report *StreamDedupReport, item StreamDedupConflictItem) {
	if len(report.Conflicts) >= maxStreamDedupReportConflicts {
		report.ConflictsTruncated = true
		return
	}
	report.Conflicts = append(report.Conflicts, item)
}

func appendCappedActivityID(dst *[]string, id string) {
	if len(*dst) >= maxStreamDedupReportIDs {
		return
	}
	*dst = append(*dst, id)
}

// streamDedupRun is the state of one deduplication job while it runs.
type streamDedupRun struct {
	h      *Handler
	jobID  string
	params parsedStreamDedupParams
	report StreamDedupReport

	affectedUsers     map[string]struct{}
	segments          database.SegmentCollector
	fatalErr          error // ends the scan and fails the job
	superseded        bool  // the job row was ended by someone else
	consecutiveErrors int
	lastProgressSave  time.Time
}

func (h *Handler) runAdminStreamDedupJob(ctx context.Context, jobID string, params parsedStreamDedupParams) {
	ctx, ok := h.jobContext(ctx, jobID, adminStreamDedupJobType, "")
	if !ok {
		return
	}
	run := &streamDedupRun{
		h:      h,
		jobID:  jobID,
		params: params,
		report: StreamDedupReport{
			JobID:        jobID,
			Status:       "running",
			DryRun:       params.DryRun,
			ConflictMode: params.ConflictMode,
			Conflicts:    []StreamDedupConflictItem{},
			Errors:       []string{},
		},
		affectedUsers: make(map[string]struct{}),
	}
	defer run.failOnPanic()

	// Cross-replica advisory lock prevents concurrent dedup execution even if a
	// peer restart marks an active job row as failed on startup.
	unlockCluster, acquired, lockErr := h.DB.TryAcquireAdminStreamDedupLock(dbaccount.System(ctx, dbaccount.Jobs))
	if lockErr != nil {
		run.fail(publicerr.Text(lockErr))
		return
	}
	if !acquired {
		run.fail("another stream deduplication job is already running on a cluster replica")
		return
	}
	defer unlockCluster()

	run.lastProgressSave = time.Now()
	if len(params.ActivityIDs) > 0 {
		run.scanRequested(ctx)
	} else {
		run.scanAll(ctx)
	}
	if run.fatalErr == nil && ctx.Err() != nil {
		run.fatalErr = ctx.Err()
	}

	if err := run.segments.Refresh(ctx, h.DB); err != nil {
		slog.Warn("stream dedup: refresh of the segments failed", "job_id", jobID, "error", err)
	}
	run.publishAnalyticsInvalidations()

	if run.superseded {
		slog.Warn("stream dedup: job no longer running (superseded externally); exiting without overwriting metadata", "job_id", jobID)
		return
	}
	failed, errText := run.conclude()

	// Release the cluster lock before the job is reported as finished. A
	// caller that starts the next batch as soon as it sees the final status
	// would otherwise still meet the lock of this run.
	unlockCluster()
	h.finishStreamDedupJob(jobID, &run.report, failed, errText)
}

// failOnPanic recovers any unexpected panic so the background_jobs row is always
// transitioned out of 'running' instead of permanently wedging the guard. It
// must be deferred directly.
func (run *streamDedupRun) failOnPanic() {
	if rec := recover(); rec != nil {
		slog.Error("stream dedup: panic in background job",
			"job_id", run.jobID,
			"panic", rec,
			"stack", string(debug.Stack()))
		run.fail(fmt.Sprintf("internal panic: %v", rec))
	}
}

// fail reports the job as failed.
func (run *streamDedupRun) fail(errMsg string) {
	run.report.Status = "failed"
	appendStreamDedupError(&run.report, errMsg)
	run.h.finishStreamDedupJob(run.jobID, &run.report, true, errMsg)
}

// scanRequested processes the activities named in the request.
func (run *streamDedupRun) scanRequested(ctx context.Context) {
	cands, err := run.h.DB.GetStreamDedupCandidatesByIDs(ctx, run.params.UserID, run.params.ActivityIDs)
	if err != nil {
		run.fatalErr = err
		return
	}
	found := make(map[string]struct{}, len(cands))
	for _, cand := range cands {
		found[cand.ActivityID] = struct{}{}
	}
	for _, requestedID := range run.params.ActivityIDs {
		if _, ok := found[requestedID]; !ok {
			appendCappedActivityID(&run.report.NotFoundActivityIDs, requestedID)
		}
	}
	if run.processCandidates(ctx, cands) {
		run.report.Exhausted = true
	}
}

// scanAll processes the activities in the order of their ids, beginning after
// the one named in the request.
func (run *streamDedupRun) scanAll(ctx context.Context) {
	cursor := run.params.AfterActivityID
	for {
		if ctx.Err() != nil {
			run.fatalErr = ctx.Err()
			return
		}
		batch, err := run.h.DB.ListStreamDedupCandidatesBatch(ctx, run.params.UserID, cursor, streamDedupKeysetBatchSize)
		if err != nil {
			run.fatalErr = err
			return
		}
		if !run.processCandidates(ctx, batch) {
			return
		}
		if len(batch) < streamDedupKeysetBatchSize {
			run.report.Exhausted = true
			return
		}
		cursor = batch[len(batch)-1].ActivityID
	}
}

// processCandidates processes the activities one after another. It returns false
// if the scan has to stop before or after one of them.
func (run *streamDedupRun) processCandidates(ctx context.Context, cands []database.StreamDedupCandidate) bool {
	for _, cand := range cands {
		if ctx.Err() != nil {
			run.fatalErr = ctx.Err()
			return false
		}
		run.report.ScannedActivities++
		run.processCandidate(dbaccount.As(ctx, cand.UserID), cand)
		run.saveProgress(dbaccount.System(ctx, dbaccount.Jobs))
		if run.superseded || run.fatalErr != nil ||
			run.report.AffectedActivities >= run.params.Limit || run.report.ScannedActivities >= run.params.MaxScanned {
			return false
		}
	}
	return true
}

// processCandidate looks for duplicates in one activity and, unless this is a
// dry run, removes them. It sets fatalErr after too many errors in a row.
func (run *streamDedupRun) processCandidate(ctx context.Context, cand database.StreamDedupCandidate) {
	report := &run.report
	unbounded := len(run.params.ActivityIDs) > 0
	_, extraRows, err := run.h.DB.CountActivityStreamDuplicates(ctx, cand, unbounded)
	if err != nil {
		report.FailedActivities++
		appendCappedActivityID(&report.FailedActivityIDs, cand.ActivityID)
		run.consecutiveErrors++
		appendStreamDedupError(report, fmt.Sprintf("activity %s: %v", cand.ActivityID, publicerr.Text(err)))
		slog.Warn("stream dedup: duplicate count failed", "job_id", run.jobID, "activity_id", cand.ActivityID, "error", err)
		if run.consecutiveErrors >= maxStreamDedupConsecutiveDBError {
			run.fatalErr = fmt.Errorf("aborted after %d consecutive database errors (last: %w)", run.consecutiveErrors, err)
		}
		return
	}
	run.consecutiveErrors = 0

	if extraRows > 0 && !run.dedupActivity(ctx, cand) {
		appendCappedActivityID(&report.FailedActivityIDs, cand.ActivityID)
		run.consecutiveErrors++
		if run.consecutiveErrors >= maxStreamDedupConsecutiveDBError {
			run.fatalErr = fmt.Errorf("aborted after %d consecutive activity errors", run.consecutiveErrors)
		}
		return
	}
	if ctx.Err() == nil {
		report.NextAfterActivityID = cand.ActivityID
	}
}

// dedupActivity handles an activity with duplicates as the mode of the run says
// and reports whether that succeeded.
func (run *streamDedupRun) dedupActivity(ctx context.Context, cand database.StreamDedupCandidate) bool {
	if run.params.DryRun {
		return run.h.dryRunStreamDedupActivity(ctx, run.jobID, cand, run.params.Policy, &run.report)
	}
	rewritten, succeeded := run.h.applyStreamDedupActivity(ctx, run.jobID, cand, run.params.Policy, &run.report, &run.segments)
	if rewritten {
		run.affectedUsers[cand.UserID] = struct{}{}
	}
	return succeeded
}

// saveProgress stores the report in the job row from time to time. It sets
// superseded if the job is no longer running.
func (run *streamDedupRun) saveProgress(ctx context.Context) {
	if run.report.ScannedActivities%streamDedupProgressSaveStride != 0 && time.Since(run.lastProgressSave) < streamDedupProgressSaveInterval {
		return
	}
	run.lastProgressSave = time.Now()
	_ = run.h.DB.UpdateBackgroundJobProgress(ctx, run.jobID, int64(run.report.ScannedActivities))
	stillRunning, err := saveRunningStreamDedupReport(ctx, run.h.DB, run.jobID, &run.report)
	if err != nil {
		slog.Warn("stream dedup: update job metadata failed", "job_id", run.jobID, "error", err)
		return
	}
	run.superseded = !stillRunning
}

// publishAnalyticsInvalidations emits at most one analytics invalidation event
// per affected user.
func (run *streamDedupRun) publishAnalyticsInvalidations() {
	if run.h.AnalyticsInvalidator == nil {
		return
	}
	for _, uid := range slices.Sorted(maps.Keys(run.affectedUsers)) {
		if err := run.h.AnalyticsInvalidator.PublishAnalyticsInvalidate(uid); err != nil {
			slog.Warn("stream dedup: publish analytics invalidate failed", "job_id", run.jobID, "user_id", uid, "error", err)
		}
	}
}

// conclude sets the final status in the report and returns the outcome of the
// job. A job whose activities have all failed has failed as well.
func (run *streamDedupRun) conclude() (failed bool, errText string) {
	report := &run.report
	if report.CleanedActivities > 0 {
		report.Note = streamDedupRecompressNote
	}
	allFailed := report.FailedActivities > 0 &&
		report.AffectedActivities == 0 &&
		report.CleanedActivities == 0 &&
		report.SkippedConflictActivities == 0 &&
		report.AlreadyCleanActivities == 0

	switch {
	case run.fatalErr != nil:
		report.Status = "failed"
		errText = publicerr.Text(run.fatalErr)
		appendStreamDedupError(report, errText)
		return true, errText
	case allFailed:
		report.Status = "failed"
		return true, fmt.Sprintf("all %d attempted activities failed", report.FailedActivities)
	default:
		report.Status = "completed"
		return false, ""
	}
}

func (h *Handler) finishStreamDedupJob(jobID string, report *StreamDedupReport, failed bool, errText string) {
	finishCtx, cancel := context.WithTimeout(dbaccount.System(context.Background(), dbaccount.Jobs), 10*time.Second)
	defer cancel()
	_, _ = saveRunningStreamDedupReport(finishCtx, h.DB, jobID, report)
	_ = h.DB.CompleteBackgroundJobWithOptions(finishCtx, jobID, failed, errText, database.CompleteJobOptions{
		SuppressSuccessNotification: true,
		SuppressFailureNotification: true,
	})
}

func extraRowsFromConsolidateReport(rep activityutil.ConsolidateReport) int64 {
	return int64(rep.ExactDuplicates + rep.LosslessMerged + (rep.ConflictRows - rep.ConflictGroups))
}

func (h *Handler) dryRunStreamDedupActivity(
	ctx context.Context,
	jobID string,
	cand database.StreamDedupCandidate,
	policy activityutil.ConflictPolicy,
	report *StreamDedupReport,
) (succeeded bool) {
	streams, err := h.DB.GetStreamPoints(ctx, cand.ActivityID)
	if err != nil {
		report.FailedActivities++
		appendStreamDedupError(report, fmt.Sprintf("activity %s: load streams: %v", cand.ActivityID, publicerr.Text(err)))
		slog.Warn("stream dedup dry-run: load streams failed", "job_id", jobID, "activity_id", cand.ActivityID, "error", err)
		return false
	}
	res := activityutil.ConsolidateStreamsByTime(streams, policy)
	extra := extraRowsFromConsolidateReport(res.Report)
	if extra == 0 {
		report.AlreadyCleanActivities++
		return true
	}
	report.AffectedActivities++
	report.TotalExtraRowsFound += extra
	if res.Report.ConflictGroups > 0 {
		if policy == activityutil.ConflictSkip {
			report.SkippedConflictActivities++
		}
		appendStreamDedupConflict(report, buildStreamDedupConflictItem(cand, res.Report))
	}
	return true
}

func (h *Handler) applyStreamDedupActivity(
	ctx context.Context,
	jobID string,
	cand database.StreamDedupCandidate,
	policy activityutil.ConflictPolicy,
	report *StreamDedupReport,
	segments *database.SegmentCollector,
) (rewritten bool, succeeded bool) {
	var (
		alreadyClean    bool
		skippedConflict bool
		conflictItem    StreamDedupConflictItem
		extraFound      int64
		rowsRemoved     int64
	)

	err := h.DB.WithActivityStreamsLock(ctx, cand.ActivityID, func(tx pgx.Tx) error {
		streams, err := h.DB.GetStreamPointsTx(ctx, tx, cand.ActivityID)
		if err != nil {
			return fmt.Errorf("load streams: %w", err)
		}
		res := activityutil.ConsolidateStreamsByTime(streams, policy)
		extraFound = extraRowsFromConsolidateReport(res.Report)
		if extraFound == 0 {
			alreadyClean = true
			return nil
		}
		if res.Report.ConflictGroups > 0 {
			conflictItem = buildStreamDedupConflictItem(cand, res.Report)
		}
		if policy == activityutil.ConflictSkip && res.Report.ConflictGroups > 0 {
			// Whole-activity skip under ConflictSkip: do NOT write back.
			skippedConflict = true
			return nil
		}
		if err := h.DB.ReplaceStreamsTx(ctx, tx, cand.ActivityID, res.Points); err != nil {
			return fmt.Errorf("replace streams: %w", err)
		}
		rowsRemoved = int64(res.Report.InputRows - res.Report.OutputRows)
		rewritten = true
		return nil
	})
	if err != nil {
		report.FailedActivities++
		appendStreamDedupError(report, fmt.Sprintf("activity %s: %v", cand.ActivityID, publicerr.Text(err)))
		slog.Warn("stream dedup apply: failed", "job_id", jobID, "activity_id", cand.ActivityID, "error", err)
		return false, false
	}

	if alreadyClean {
		report.AlreadyCleanActivities++
		return false, true
	}

	report.AffectedActivities++
	report.TotalExtraRowsFound += extraFound

	if skippedConflict {
		report.SkippedConflictActivities++
		appendStreamDedupConflict(report, conflictItem)
		return false, true
	}
	if rewritten {
		report.CleanedActivities++
		report.TotalRowsRemoved += rowsRemoved
		if conflictItem.ConflictGroups > 0 {
			// Under most_complete, still surface resolved conflicts for operator visibility.
			appendStreamDedupConflict(report, conflictItem)
		}
		// Run targeted derived recompute AFTER the stream lock transaction commits
		// using a decoupled bounded context so a shutdown/supersede right after
		// commit does not leave derived rows half-updated.
		recomputeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamDedupRecomputeTimeout)
		defer cancel()

		var recomputeErrs []error
		if conflictItem.ConflictGroups > 0 && hasGPSConflictColumn(conflictItem.Columns) {
			_, trackErr := h.DB.RebuildActivityTrack(recomputeCtx, cand.ActivityID)
			if trackErr != nil {
				slog.Warn("stream dedup: rebuild activity track and privacy mask failed",
					"job_id", jobID, "activity_id", cand.ActivityID, "error", trackErr)
				recomputeErrs = append(recomputeErrs, fmt.Errorf("rebuild track: %w", trackErr))
			} else if hmErr := h.DB.RebuildActivityHeatmapAtomic(recomputeCtx, cand.UserID, cand.ActivityID); hmErr != nil {
				slog.Warn("stream dedup: rebuild heatmap after GPS conflict failed",
					"job_id", jobID, "activity_id", cand.ActivityID, "error", hmErr)
				recomputeErrs = append(recomputeErrs, fmt.Errorf("rebuild heatmap: %w", hmErr))
			}
		}

		// The rewritten stream is a check input; the decisions must match it
		// before the derived results read the effective stream.
		if _, err := h.DB.ApplyActivityTotals(recomputeCtx, cand.ActivityID, database.TotalsOptions{ExistingOnly: true, Bulk: true}); err != nil {
			slog.Warn("stream dedup: apply totals failed",
				"job_id", jobID, "activity_id", cand.ActivityID, "error", err)
			recomputeErrs = append(recomputeErrs, fmt.Errorf("apply totals: %w", err))
		}
		if err := h.recomputeDerivedFromStoredStreams(recomputeCtx, cand.ActivityID, cand.UserID, cand.SportType, segments); err != nil {
			recomputeErrs = append(recomputeErrs, err)
		}
		if len(recomputeErrs) > 0 {
			report.RecomputeFailedActivities++
			appendCappedActivityID(&report.RecomputeFailedIDs, cand.ActivityID)
			appendStreamDedupError(report, fmt.Sprintf("activity %s: derived recompute: %v", cand.ActivityID, publicerr.Text(errors.Join(recomputeErrs...))))
		}
		return true, true
	}
	return false, true
}

func hasGPSConflictColumn(cols []string) bool {
	for _, col := range cols {
		if col == "lat" || col == "lng" || col == "lat_lng_partial" {
			return true
		}
	}
	return false
}

func buildStreamDedupConflictItem(cand database.StreamDedupCandidate, rep activityutil.ConsolidateReport) StreamDedupConflictItem {
	colSet := make(map[string]struct{})
	for _, c := range rep.Conflicts {
		for _, col := range c.Columns {
			colSet[col] = struct{}{}
		}
	}
	cols := make([]string, 0, len(colSet))
	for col := range colSet {
		cols = append(cols, col)
	}
	slices.Sort(cols)
	return StreamDedupConflictItem{
		ActivityID:     cand.ActivityID,
		UserID:         cand.UserID,
		ConflictGroups: rep.ConflictGroups,
		ConflictRows:   rep.ConflictRows,
		Columns:        cols,
	}
}

func saveRunningStreamDedupReport(ctx context.Context, db *database.DB, jobID string, report *StreamDedupReport) (bool, error) {
	encoded, err := json.Marshal(report)
	if err != nil {
		return true, err
	}
	return db.UpdateRunningBackgroundJobMetadata(ctx, jobID, encoded)
}

func writeStreamDedupReport(w http.ResponseWriter, job *database.BackgroundJob) {
	report := streamDedupReportFromJob(job)
	report.Error = publicerr.Stored(report.Error)
	for i := range report.Errors {
		report.Errors[i] = *publicerr.Stored(&report.Errors[i])
	}
	httputil.WriteJSON(w, http.StatusOK, report)
}

func streamDedupReportFromJob(job *database.BackgroundJob) StreamDedupReport {
	report := StreamDedupReport{
		Conflicts: []StreamDedupConflictItem{},
		Errors:    []string{},
	}
	if len(job.Metadata) > 0 {
		_ = json.Unmarshal(job.Metadata, &report)
	}
	if report.Conflicts == nil {
		report.Conflicts = []StreamDedupConflictItem{}
	}
	if report.Errors == nil {
		report.Errors = []string{}
	}
	report.JobID = job.ID
	report.Status = job.Status
	started := job.StartedAt
	report.StartedAt = &started
	report.FinishedAt = job.FinishedAt
	report.Error = job.Error
	return report
}
