package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// FusionQueueEntry ist ein angereichter FusionCandidate für die API.
// sport_type_a und sport_type_b können unterschiedlich sein — z.B. wenn dieselbe
// Wanderung auf einem Radcomputer als "cycling" und auf einem GPSmap als "hiking" geloggt wurde.
// In diesem Fall wählt der Nutzer im DuplicateReviewPanel welchen Sport-Typ er behalten will.
type FusionQueueEntry struct {
	ActivityIDA         string  `json:"activity_id_a"`
	ActivityIDB         string  `json:"activity_id_b"`
	TitleA              string  `json:"title_a"`
	TitleB              string  `json:"title_b"`
	StartedAtA          string  `json:"started_at_a"`
	StartedAtB          string  `json:"started_at_b"`
	SportTypeA          string  `json:"sport_type_a"`
	SportTypeB          string  `json:"sport_type_b"`
	SubTypeA            string  `json:"sub_type_a"`
	SubTypeB            string  `json:"sub_type_b"`
	IsElectricA         bool    `json:"is_electric_a"`
	IsElectricB         bool    `json:"is_electric_b"`
	IsIndoorA           bool    `json:"is_indoor_a"`
	IsIndoorB           bool    `json:"is_indoor_b"`
	IsVirtualA          bool    `json:"is_virtual_a"`
	IsVirtualB          bool    `json:"is_virtual_b"`
	DistanceMa          float64 `json:"distance_m_a"`
	DistanceMb          float64 `json:"distance_m_b"`
	OverlapPercent      float64 `json:"overlap_percent"`
	FieldRichnessA      int     `json:"field_richness_a"`
	FieldRichnessB      int     `json:"field_richness_b"`
	TimeDiffSec         float64 `json:"time_diff_sec"`
	SourceDeviceA       string  `json:"source_device_a"`
	SourceA             string  `json:"source_a"`
	OriginalFileFormatA string  `json:"original_file_format_a"`
	SourceDeviceB       string  `json:"source_device_b"`
	SourceB             string  `json:"source_b"`
	OriginalFileFormatB string  `json:"original_file_format_b"`
	GroupIDA            *string `json:"group_id_a,omitempty"`
	GroupIDB            *string `json:"group_id_b,omitempty"`
}

type fusionQueueResponse struct {
	Items     []FusionQueueEntry `json:"items"`
	Computing bool               `json:"computing"`
}

func resolveTitle(title, titleAuto *string) string {
	if title != nil && *title != "" {
		return *title
	}
	if titleAuto != nil {
		return *titleAuto
	}
	return ""
}

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func fusionRowToEntry(row database.FusionCandidateRow) FusionQueueEntry {
	return FusionQueueEntry{
		ActivityIDA:         row.ActivityIDA,
		ActivityIDB:         row.ActivityIDB,
		TitleA:              resolveTitle(row.TitleA, row.TitleAutoA),
		TitleB:              resolveTitle(row.TitleB, row.TitleAutoB),
		StartedAtA:          row.StartedAtA.Format("2006-01-02T15:04:05Z"),
		StartedAtB:          row.StartedAtB.Format("2006-01-02T15:04:05Z"),
		SportTypeA:          row.SportTypeA,
		SportTypeB:          row.SportTypeB,
		SubTypeA:            derefStr(row.SubTypeA),
		SubTypeB:            derefStr(row.SubTypeB),
		IsElectricA:         row.IsElectricA,
		IsElectricB:         row.IsElectricB,
		IsIndoorA:           row.IsIndoorA,
		IsIndoorB:           row.IsIndoorB,
		IsVirtualA:          row.IsVirtualA,
		IsVirtualB:          row.IsVirtualB,
		DistanceMa:          derefFloat(row.DistanceMA),
		DistanceMb:          derefFloat(row.DistanceMB),
		OverlapPercent:      math.Round(row.OverlapPercent*10) / 10,
		FieldRichnessA:      row.FieldRichnessA,
		FieldRichnessB:      row.FieldRichnessB,
		TimeDiffSec:         row.TimeDiffSec,
		SourceDeviceA:       derefStr(row.SourceDeviceA),
		SourceA:             derefStr(row.SourceA),
		OriginalFileFormatA: derefStr(row.OriginalFileFormatA),
		SourceDeviceB:       derefStr(row.SourceDeviceB),
		SourceB:             derefStr(row.SourceB),
		OriginalFileFormatB: derefStr(row.OriginalFileFormatB),
		GroupIDA:            row.GroupIDA,
		GroupIDB:            row.GroupIDB,
	}
}

// GetFusionQueue gibt Tier-2 Fusionskandidaten zurück.
// GET /api/v1/fusion-queue?limit=20
func (h *Handler) GetFusionQueue(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	limit := 20
	if ls := r.URL.Query().Get("limit"); ls != "" {
		if n, err := strconv.Atoi(ls); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}

	// Check staleness and trigger an immediate background recompute when the user
	// explicitly opens the Fusion Queue page.
	state, err := h.DB.GetFusionCacheState(r.Context(), userID)
	if err != nil {
		slog.Error("fusion queue: cache check failed", "error", err)
	}
	computing := false
	if err == nil && state.Stale {
		computing = h.triggerFusionQueueCompute(r.Context(), userID, state, true)
	} else if err == nil {
		running, _ := h.DB.HasRunningJob(r.Context(), userID, "fusion_queue_compute")
		computing = running
	}

	// Return cached results (may be empty on first load)
	rows, err := h.DB.GetCachedFusionCandidates(r.Context(), userID, limit)
	if err != nil {
		slog.Error("fusion queue: cache read failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}

	entries := make([]FusionQueueEntry, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, fusionRowToEntry(row))
	}

	httputil.WriteJSON(w, http.StatusOK, fusionQueueResponse{
		Items:     entries,
		Computing: computing,
	})
}

const (
	defaultFusionQueueDebounce = 15 * time.Second
	fusionQueueRescheduleSlack = 100 * time.Millisecond
	fusionNotifyTimeout        = 5 * time.Second
	fusionFailureNotifyWindow  = 30 * time.Minute
	maxFusionCatchupPasses     = 2
	// Attempts of a step or pair that keeps failing with a transient error, and
	// the wait between them (see fusionRetryDelay): 1, 2, 4 and 8 seconds.
	maxFusionAttempts   = 5
	firstFusionRetry    = time.Second
	longestFusionRetry  = 10 * time.Second
	fusionOutageErrors  = 3 // failures in a row after which a pass checks the database
	fusionStoreBatch    = 50
	fusionStoreInterval = 5 * time.Second
	fusionStoreTimeout  = 5 * time.Second // for the results an unfinished pass still has
)

func (h *Handler) fusionQueueDebounce() time.Duration {
	if h.FusionQueueDebounce < 0 {
		return 0
	}
	if h.FusionQueueDebounce > 0 {
		return h.FusionQueueDebounce
	}
	return defaultFusionQueueDebounce
}

// StopPendingTimers stops and clears all pending debounced fusion-queue timers
// and prevents new timers from being armed during graceful shutdown.
func (h *Handler) StopPendingTimers() {
	h.fusionQueueMu.Lock()
	h.fusionQueueClosed = true
	for userID, timer := range h.fusionQueueTimers {
		timer.Stop()
		delete(h.fusionQueueTimers, userID)
	}
	h.fusionQueueMu.Unlock()
}

// scheduleFusionQueueCompute arms a process-local trailing timer for userID.
// Note: in multi-replica deployments, a timer lives only in the scheduling
// process and is lost on pod eviction/restart; users.fusion_invalidated_at
// remains stale in PostgreSQL so the next trigger or queue visit reconciles it
// (per-replica startup recovery is tracked separately in issue #172).
func (h *Handler) scheduleFusionQueueCompute(userID string, delay time.Duration) {
	if userID == "" || shutdown.IsClosed() {
		return
	}
	if delay < 0 {
		delay = 0
	}
	h.fusionQueueMu.Lock()
	if h.fusionQueueClosed {
		h.fusionQueueMu.Unlock()
		return
	}
	if h.fusionQueueTimers == nil {
		h.fusionQueueTimers = make(map[string]*time.Timer)
	}
	if existing := h.fusionQueueTimers[userID]; existing != nil {
		existing.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		h.fusionQueueMu.Lock()
		if h.fusionQueueClosed || h.fusionQueueTimers[userID] != timer {
			h.fusionQueueMu.Unlock()
			return
		}
		delete(h.fusionQueueTimers, userID)
		h.fusionQueueMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		h.MaybeTriggerFusionQueueCompute(ctx, userID)
	})
	h.fusionQueueTimers[userID] = timer
	h.fusionQueueMu.Unlock()
}

func (h *Handler) cancelPendingFusionQueueTimer(userID string) {
	h.fusionQueueMu.Lock()
	if existing := h.fusionQueueTimers[userID]; existing != nil {
		existing.Stop()
		delete(h.fusionQueueTimers, userID)
	}
	h.fusionQueueMu.Unlock()
}

// MaybeTriggerFusionQueueCompute starts a background fusion-queue recompute when
// the user's fusion cache is stale and the trailing debounce window has elapsed.
func (h *Handler) MaybeTriggerFusionQueueCompute(ctx context.Context, userID string) {
	state, err := h.DB.GetFusionCacheState(ctx, userID)
	if err != nil || !state.Stale {
		return
	}
	h.triggerFusionQueueCompute(ctx, userID, state, false)
}

// triggerFusionQueueCompute enqueues a background fusion-queue recompute job using an
// already-loaded FusionCacheState. It returns true when a recompute job is running
// (newly started or already in progress), and false when skipped, fast-pathed (< 2
// eligible activities), or deferred by the trailing debounce window.
func (h *Handler) triggerFusionQueueCompute(ctx context.Context, userID string, state database.FusionCacheState, forceImmediate bool) bool {
	if !state.Stale || shutdown.IsClosed() {
		return false
	}

	// Fast-path when fewer than 2 eligible GPS activities exist: no fusion pair can
	// exist, so atomically clear any stale non-dismissed cache entries and advance
	// fusion_computed_seq synchronously without creating a background_jobs row or
	// notification.
	sampleIDs, err := h.DB.GetFusionQueueActivities(ctx, userID, 2)
	if err != nil {
		slog.Warn("fusion queue compute: count candidate activities failed", "user_id", userID, "error", err)
		return false
	}
	if len(sampleIDs) < 2 {
		running, err := h.DB.HasRunningJob(ctx, userID, "fusion_queue_compute")
		if err != nil {
			slog.Warn("fusion queue compute: check running job failed", "user_id", userID, "error", err)
			return false
		}
		if running {
			return true
		}
		synced, err := h.DB.SyncEmptyFusionCandidatesIfUnchanged(ctx, userID, state.InvalidationSeq)
		if err != nil {
			slog.Warn("fusion queue compute: fast-path cache sync failed", "user_id", userID, "error", err)
			return false
		}
		if !synced {
			running, _ = h.DB.HasRunningJob(ctx, userID, "fusion_queue_compute")
			return running
		}
		return false
	}

	// Respect the DB-backed trailing debounce window for automatic/background triggers
	// so multi-file uploads coalesce even across multiple API replicas or concurrent
	// GET /recording-groups polls.
	debounce := h.fusionQueueDebounce()
	if !forceImmediate && debounce > 0 && state.InvalidatedAt != nil {
		age := max(state.DBNow.Sub(*state.InvalidatedAt), 0)
		if age < debounce {
			remaining := debounce - age + fusionQueueRescheduleSlack
			h.scheduleFusionQueueCompute(userID, remaining)
			return false
		}
	}

	jobID, created, err := h.registerJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil {
		slog.Warn("fusion queue compute: insert job failed", "user_id", userID, "error", err)
		return false
	}
	if !created {
		return true
	}

	h.cancelPendingFusionQueueTimer(userID)
	shutdown.Go("fusion-queue-compute-"+jobID, func(bgCtx context.Context) {
		h.runFusionQueueCompute(bgCtx, jobID, userID)
	})
	return true
}

// isTransientFusionError reports whether trying again can help. An error without
// SQLSTATE did not come from a statement, for example a lost connection.
func isTransientFusionError(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return true
	}
	switch pgErr.Code {
	case "55P03", "23503": // lock not available; an activity deleted meanwhile
		return true
	}
	switch pgErr.Code[:min(2, len(pgErr.Code))] {
	// Connection, transaction rollback (deadlock), resources, operator
	// intervention (shutdown, cancelled statement).
	case "08", "40", "53", "57":
		return true
	}
	return false
}

// isFusionPairError reports a transient error that may concern a single pair: a
// cancelled statement, as by a statement timeout with very long recordings, or
// an error that did not come from the server.
func isFusionPairError(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return !ok || pgErr.Code == "57014"
}

func (h *Handler) completeFusionJob(jobID string, failed bool, errorText string, opts database.CompleteJobOptions) {
	if err := h.endJob(jobID, failed, errorText, opts); err != nil {
		slog.Warn("fusion queue compute: complete job failed", "job_id", jobID, "failed", failed, "error", err)
	}
}

func (h *Handler) completeFusionJobFailed(userID, jobID, errorText string) {
	suppressNotif := false
	checkCtx, cancel := context.WithTimeout(context.Background(), fusionNotifyTimeout)
	recent, err := h.DB.HasRecentJobFailureNotification(checkCtx, userID, "fusion_queue_compute", fusionFailureNotifyWindow)
	cancel()
	if err == nil && recent {
		suppressNotif = true
	}
	h.completeFusionJob(jobID, true, errorText, database.CompleteJobOptions{
		SuppressFailureNotification: suppressNotif,
	})
}

func (h *Handler) completeFusionJobCancelled(jobID string) {
	slog.Info("fusion queue compute: cancelled", "job_id", jobID)
	h.completeFusionJob(jobID, true, "cancelled", database.CompleteJobOptions{
		SuppressFailureNotification: true,
	})
}

// fusionRetryDelay is the wait after the given number of failed attempts.
func fusionRetryDelay(failed int) time.Duration {
	return min(firstFusionRetry<<(failed-1), longestFusionRetry)
}

func (h *Handler) waitFusionRetry(ctx context.Context, failed int) error {
	delay := fusionRetryDelay
	if h.fusionRetryDelay != nil {
		delay = h.fusionRetryDelay
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay(failed)):
		return nil
	}
}

// retryFusionStep repeats a database step of a pass while it fails with a
// transient error.
func (h *Handler) retryFusionStep(ctx context.Context, step string, run func() error) error {
	for failed := 1; ; failed++ {
		err := run()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || errors.Is(err, database.ErrNotFound) || !isTransientFusionError(err) || failed == maxFusionAttempts {
			return fmt.Errorf("%s: %w", step, err)
		}
		slog.Warn("fusion queue compute: transient error, trying again", "step", step, "attempt", failed, "error", err)
		if err := h.waitFusionRetry(ctx, failed); err != nil {
			return err
		}
	}
}

// fusionPairCompare compares the recordings of one pair; nil means no match.
type fusionPairCompare func(ctx context.Context, activityIDA, activityIDB string) (*importer.FusionCandidate, error)

// fusionComparison compares the pending pairs of a pass and stores the results
// on the way.
type fusionComparison struct {
	h       *Handler
	compare fusionPairCompare
	store   func(ctx context.Context, results []database.FusionPairResult) error
	// ping reports whether the database answers.
	ping func(ctx context.Context) error
	// progress receives the number of pairs that are done.
	progress func(done int)

	done        int
	unstored    []database.FusionPairResult
	storedAt    time.Time
	storeFailed bool
	failed      []database.FusionPair
	failures    map[[2]string]int // by pair, while the database answered
}

// run returns the pairs that could not be compared because of an error of their
// own. They keep their stored candidate and are compared again by the next
// pass. A pair that fails with a transient error is tried again after the
// others and given up after maxFusionAttempts failures. Failures while the
// database does not answer do not count for the pair; if that lasts, run fails.
// Results it has are stored in any case, so the next pass continues there.
func (c *fusionComparison) run(ctx context.Context, pairs []database.FusionPair) (failed []database.FusionPair, err error) {
	c.storedAt = time.Now()
	defer func() {
		if err == nil || (c.storeFailed && ctx.Err() == nil) {
			return
		}
		storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fusionStoreTimeout)
		defer cancel()
		if storeErr := c.flush(storeCtx); storeErr != nil {
			slog.Warn("fusion queue compute: storing the results of an unfinished pass failed", "error", storeErr)
		}
	}()
	c.failures = make(map[[2]string]int)
	for attempt := 1; ; attempt++ {
		doneBefore := c.done
		round, err := c.round(ctx, pairs)
		if err != nil {
			return nil, err
		}
		if err := c.flush(ctx); err != nil {
			return nil, err
		}
		if c.done > doneBefore {
			attempt = 1
		}
		if pairs, err = c.remaining(round, attempt); err != nil {
			return nil, err
		}
		if len(pairs) == 0 {
			return c.failed, nil
		}
		if err := c.h.waitFusionRetry(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

// remaining returns the pairs of a round that are to be compared again and
// gives up those that failed too often. attempt counts the rounds without
// progress.
func (c *fusionComparison) remaining(round fusionRound, attempt int) ([]database.FusionPair, error) {
	pairs := slices.Clone(round.untried)
	for _, f := range round.failed {
		key := [2]string{f.pair.ActivityIDA, f.pair.ActivityIDB}
		if !round.outage {
			c.failures[key]++
		}
		switch {
		case round.outage && attempt >= maxFusionAttempts:
			return nil, f.err
		case c.failures[key] < maxFusionAttempts:
			pairs = append(pairs, f.pair)
		case isFusionPairError(f.err):
			c.failed = append(c.failed, f.pair)
			c.advance(1)
		default:
			return nil, f.err
		}
	}
	return pairs, nil
}

// fusionRound is what a round of comparisons has not finished.
type fusionRound struct {
	failed  []fusionPairFailure // with a transient error
	untried []database.FusionPair
	// outage is set when the database did not answer after a failure.
	outage bool
}

type fusionPairFailure struct {
	pair database.FusionPair
	err  error
}

// round compares each pair once. It leaves the rest untried when several pairs
// in a row have failed and the database does not answer.
func (c *fusionComparison) round(ctx context.Context, pairs []database.FusionPair) (round fusionRound, err error) {
	inARow := 0
	for i, pair := range pairs {
		if ctx.Err() != nil {
			return round, ctx.Err()
		}
		match, err := c.compare(ctx, pair.ActivityIDA, pair.ActivityIDB)
		if err != nil {
			if ctx.Err() != nil {
				return round, err
			}
			slog.Warn("fusion queue compute: tier-2 check failed",
				"id_a", pair.ActivityIDA, "id_b", pair.ActivityIDB, "error", err)
			if isTransientFusionError(err) {
				round.failed = append(round.failed, fusionPairFailure{pair, err})
				if inARow++; inARow == fusionOutageErrors {
					if c.ping(ctx) != nil {
						round.untried, round.outage = pairs[i+1:], true
						return round, nil
					}
					inARow = 0
				}
				continue
			}
			c.failed = append(c.failed, pair)
		} else {
			c.unstored = append(c.unstored, fusionPairResult(pair, match))
		}
		inARow = 0
		c.advance(1)
		if len(c.unstored) >= fusionStoreBatch || time.Since(c.storedAt) >= fusionStoreInterval {
			if err := c.flush(ctx); err != nil {
				return round, err
			}
		}
	}
	round.outage = inARow > 0 && c.ping(ctx) != nil
	return round, nil
}

func (c *fusionComparison) advance(pairs int) {
	c.done += pairs
	c.progress(c.done)
}

func (c *fusionComparison) flush(ctx context.Context) error {
	if len(c.unstored) > 0 {
		if err := c.store(ctx, c.unstored); err != nil {
			c.storeFailed = true
			return err
		}
	}
	c.unstored, c.storedAt = nil, time.Now()
	return nil
}

func fusionPairResult(pair database.FusionPair, match *importer.FusionCandidate) database.FusionPairResult {
	result := database.FusionPairResult{Pair: pair}
	if match != nil {
		result.Candidate = &database.FusionCandidateInsert{
			ActivityIDA:    pair.ActivityIDA,
			ActivityIDB:    pair.ActivityIDB,
			OverlapPercent: match.OverlapPercent,
			FieldRichnessA: match.FieldRichnessA,
			FieldRichnessB: match.FieldRichnessB,
			TimeDiffSec:    match.TimeDiffSec,
		}
	}
	return result
}

// runFusionPass compares the pairs whose result is not known yet, stores the
// outcome and groups the matching recordings.
func (h *Handler) runFusionPass(ctx context.Context, jobID, userID string) error {
	var pass database.FusionPass
	if err := h.retryFusionStep(ctx, "load fusion pairs", func() (err error) {
		pass, err = h.DB.LoadFusionPass(ctx, userID, importer.Tier2CompareVersion)
		return err
	}); err != nil {
		return err
	}
	pending := pass.Pending()
	slog.Info("fusion queue compute: comparing", "job_id", jobID, "pairs", len(pending), "listed", len(pass.Pairs))
	h.DB.StartBackgroundJobPhase(ctx, jobID, pass.JobPhase(), int64(len(pending))) //nolint:errcheck

	comparison := fusionComparison{
		h:       h,
		compare: h.fusionCompare,
		store: func(ctx context.Context, results []database.FusionPairResult) error {
			return h.retryFusionStep(ctx, "store fusion results", func() error {
				return h.DB.StoreFusionResults(ctx, userID, pass, results)
			})
		},
		ping: h.DB.Pool.Ping,
		progress: func(done int) {
			h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(done)) //nolint:errcheck
		},
	}
	if comparison.compare == nil {
		comparison.compare = importer.NewTier2Comparer(h.DB, userID, pass.Threshold).Compare
	}
	failed, err := comparison.run(ctx, pending)
	if err != nil {
		return err
	}
	var outcome database.FusionPassOutcome
	if err := h.retryFusionStep(ctx, "apply fusion pass", func() (err error) {
		outcome, err = h.DB.ApplyFusionPass(ctx, userID, pass, failed)
		return err
	}); err != nil {
		return err
	}

	// Clique integration: automatically group duplicate cliques into RecordingGroups.
	if outcome.Applied && len(pass.Pairs) > 0 {
		if err := h.runCliqueIntegration(ctx, userID, pass.Threshold, outcome.Unsettled); err != nil {
			if ctx.Err() != nil {
				return err
			}
			// Non-fatal: clique integration does not fail the job.
			slog.Warn("fusion queue compute: clique integration failed", "error", err)
		}
	}
	return nil
}

// runFusionQueueCompute executes Tier-2 duplicate detection in the background
// and handles bounded catch-up if activities change while the job is running.
// A pass compares only new and changed pairs (see database.LoadFusionPass), so
// a catch-up pass does not repeat the work of the pass before.
func (h *Handler) runFusionQueueCompute(ctx context.Context, jobID, userID string) {
	start := time.Now()

	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("fusion queue compute panicked", "panic", rec, "job_id", jobID)
			h.completeFusionJobFailed(userID, jobID, fmt.Sprintf("panic: %v", rec))
		}
	}()

	slog.Info("fusion queue compute: starting", "job_id", jobID, "user_id", userID)

	var followUpDelay time.Duration

	for pass := 0; pass <= maxFusionCatchupPasses; pass++ {
		if err := h.runFusionPass(ctx, jobID, userID); err != nil {
			if ctx.Err() != nil {
				h.completeFusionJobCancelled(jobID)
				return
			}
			if errors.Is(err, database.ErrNotFound) {
				slog.Info("fusion queue compute: the account no longer exists", "job_id", jobID)
				h.completeFusionJob(jobID, false, "", database.CompleteJobOptions{SuppressSuccessNotification: true})
				return
			}
			slog.Error("fusion queue compute: pass failed", "job_id", jobID, "error", err)
			h.completeFusionJobFailed(userID, jobID, err.Error())
			return
		}

		// Re-check staleness in case additional uploads arrived during this run.
		nextState, err := h.DB.GetFusionCacheState(ctx, userID)
		if err != nil {
			if ctx.Err() != nil {
				h.completeFusionJobCancelled(jobID)
				return
			}
			slog.Warn("fusion queue compute: staleness re-check failed, scheduling follow-up", "user_id", userID, "error", err)
			followUpDelay = max(h.fusionQueueDebounce(), fusionQueueRescheduleSlack)
			break
		}
		if !nextState.Stale {
			break
		}
		debounce := h.fusionQueueDebounce()
		if debounce > 0 && nextState.InvalidatedAt != nil {
			age := max(nextState.DBNow.Sub(*nextState.InvalidatedAt), 0)
			if age < debounce {
				// Writes are still arriving; finish this job and schedule a debounced follow-up.
				followUpDelay = debounce - age + fusionQueueRescheduleSlack
				break
			}
		}
		if pass == maxFusionCatchupPasses {
			followUpDelay = max(debounce, fusionQueueRescheduleSlack)
			break
		}
	}

	// Includes what interrupted passes have stored. The user is notified BEFORE
	// the job is marked completed, so clients observing completion immediately
	// see the updated unread count.
	notifCtx, notifCancel := context.WithTimeout(context.Background(), fusionNotifyTimeout)
	totalNewCandidates, err := h.DB.AnnounceNewFusionCandidates(notifCtx, userID, func(tx pgx.Tx, count int) error {
		title := fmt.Sprintf("%d possible fusion candidates found", count)
		if count == 1 {
			title = "1 possible fusion candidate found"
		}
		return database.NotifyUserKeyed(notifCtx, tx, userID, "fusion", title, "",
			"notifications.fusion.candidatesFound", map[string]any{"count": count})
	})
	if err != nil {
		slog.Warn("fusion queue compute: announce new candidates failed", "user_id", userID, "error", err)
	}
	notifCancel()

	slog.Info("fusion queue compute: done",
		"user_id", userID,
		"new_candidates", totalNewCandidates,
		"duration", time.Since(start),
	)

	h.completeFusionJob(jobID, false, "", database.CompleteJobOptions{
		SuppressSuccessNotification: true,
	})

	if followUpDelay > 0 && ctx.Err() == nil {
		h.scheduleFusionQueueCompute(userID, followUpDelay)
	}
}

// runCliqueIntegration lädt alle Fusion-Kandidatenpaare, baut Cliquen und
// legt für jede Clique eine RecordingGroup an (oder erweitert eine bestehende).
// The pairs in unsettled are left out: their stored coverage may be outdated.
func (h *Handler) runCliqueIntegration(ctx context.Context, userID string, threshold float64, unsettled []database.FusionPair) error {
	pairs, err := h.DB.GetAllFusionCandidatePairs(ctx, userID)
	if err != nil {
		return fmt.Errorf("load fusion candidate pairs: %w", err)
	}
	outdated := make(map[[2]string]bool, len(unsettled))
	for _, p := range unsettled {
		outdated[[2]string{p.ActivityIDA, p.ActivityIDB}] = true
	}
	pairs = slices.DeleteFunc(pairs, func(p model.PairData) bool {
		return outdated[[2]string{p.ActivityIDA, p.ActivityIDB}]
	})
	if len(pairs) == 0 {
		return nil
	}

	// Alle Aktivitäts-IDs aus den Paaren sammeln.
	idSet := make(map[string]bool, len(pairs)*2)
	for _, p := range pairs {
		idSet[p.ActivityIDA] = true
		idSet[p.ActivityIDB] = true
	}
	allIDs := make([]string, 0, len(idSet))
	for id := range idSet {
		allIDs = append(allIDs, id)
	}

	// Ausgeschlossene Aktivitäten herausfiltern: Multisport-Kinder (parent_id IS NOT NULL)
	// und Fusion-Quellen (source_id-Eintrag in activity_fusion_memberships, Spec §3.4).
	// Die Filterung erfolgt via GetMultisportChildIDs, das seit Phase 2a memberships nutzt.
	children, err := h.DB.GetMultisportChildIDs(ctx, allIDs)
	if err != nil {
		return fmt.Errorf("get multisport child ids: %w", err)
	}

	// Paare filtern: beide IDs dürfen weder Multisport-Kinder noch Fusion-Quellen sein.
	filtered := pairs[:0]
	for _, p := range pairs {
		if !children[p.ActivityIDA] && !children[p.ActivityIDB] {
			filtered = append(filtered, p)
		}
	}
	if len(filtered) == 0 {
		return nil
	}

	cliques := fusion.BuildCliques(filtered, threshold)

	// Collect all activity IDs across all cliques for a single batch membership lookup.
	allCliqueIDs := make([]string, 0)
	for _, clique := range cliques {
		if len(clique) >= 2 {
			allCliqueIDs = append(allCliqueIDs, clique...)
		}
	}
	if len(allCliqueIDs) == 0 {
		return nil
	}

	// Single query: activity_id → *RecordingGroup for all clique members.
	membershipMap, err := h.DB.GetRecordingGroupsForActivities(ctx, allCliqueIDs)
	if err != nil {
		return fmt.Errorf("batch load recording group memberships: %w", err)
	}

	// Snapshot is_group_secondary only for activities whose group changes in
	// this run: members of new groups and the new members of extended groups
	// (the snapshot adds the current members of their groups). Unchanged
	// cliques are skipped, so steady-state runs take no snapshot at all.
	changingIDs := make([]string, 0)
	for _, clique := range cliques {
		if len(clique) < 2 {
			continue
		}
		var newMembers []string
		groupedMember := ""
		for _, memberID := range clique {
			if membershipMap[memberID] == nil {
				newMembers = append(newMembers, memberID)
			} else if groupedMember == "" {
				groupedMember = memberID
			}
		}
		if len(newMembers) == 0 {
			continue
		}
		changingIDs = append(changingIDs, newMembers...)
		if groupedMember != "" {
			// Same group the loop below extends; the snapshot adds its members.
			changingIDs = append(changingIDs, groupedMember)
		}
	}
	if len(changingIDs) > 0 {
		flagsBefore, err := database.SnapshotRecordingGroupFlags(ctx, h.DB.Pool, userID, nil, changingIDs)
		if err != nil {
			return fmt.Errorf("snapshot recording group flags: %w", err)
		}
		// Detached from the job context: the refresh must finish even when the
		// compute job ends or is cancelled right after this function returns.
		defer h.DB.ScheduleRecordingGroupFlagRefresh(flagsBefore, "source", "clique integration")
	}

	for _, clique := range cliques {
		if len(clique) < 2 {
			continue
		}

		// Prüfen ob eines der Clique-Mitglieder bereits in einer Gruppe ist.
		var existingGroup *database.RecordingGroup
		for _, memberID := range clique {
			if g := membershipMap[memberID]; g != nil {
				existingGroup = g
				break
			}
		}

		if existingGroup != nil {
			// Extend the group with the clique members it lacks. For an
			// automatically chosen primary the membership trigger applies the
			// rule again; a user or legacy choice stays. The flag snapshot
			// above holds every current member, so a changed primary is
			// refreshed too.
			for _, memberID := range clique {
				if membershipMap[memberID] == nil {
					if err := h.DB.AddRecordingGroupMember(ctx, existingGroup.ID, memberID); err != nil {
						slog.Warn("clique integration: add member failed", "group_id", existingGroup.ID, "activity_id", memberID, "error", err)
					}
				}
			}
		} else {
			// Create a new group. The membership trigger chooses the primary
			// with the automatic rule (fn_recording_group_pick_primary).
			members := []string(clique)
			if _, err := h.DB.CreateRecordingGroup(ctx, userID, members, "", ""); err != nil {
				slog.Warn("clique integration: create recording group failed", "error", err)
			}
		}
	}
	return nil
}

// RescanFusionQueue compares all recordings of the user again, also the pairs
// whose result is stored. Dismissed pairs stay dismissed.
//
// POST /api/v1/fusion-queue/rescan
//
// Answers 202 {"computing": bool} like GetFusionQueue. A job that is already
// running does the rescan in its next pass or leaves it to a job that follows;
// no second one runs at the same time. With
// fewer than two recordings there is nothing to compare and computing is false.
func (h *Handler) RescanFusionQueue(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var state database.FusionCacheState
	err := h.DB.RequestFusionRescan(r.Context(), userID)
	if err == nil {
		state, err = h.DB.GetFusionCacheState(r.Context(), userID)
	}
	if err != nil {
		slog.Error("fusion queue: rescan failed", "user_id", userID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to start the rescan", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, map[string]bool{
		"computing": h.triggerFusionQueueCompute(r.Context(), userID, state, true),
	})
}

// DismissFusionCandidate markiert ein Fusion-Kandidatenpaar als ignoriert,
// sodass es nicht mehr in der Queue auftaucht.
//
// POST /fusion-candidates/dismiss
// Body: {"activity_id_a": "<uuid>", "activity_id_b": "<uuid>"}
//
// Die kanonische Reihenfolge (activity_id_a < activity_id_b) wird server-seitig
// normalisiert. Idempotent: ein bereits dismisstes Paar liefert ebenfalls 204.
func (h *Handler) DismissFusionCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1024)

	var body struct {
		A string `json:"activity_id_a"`
		B string `json:"activity_id_b"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Too Large", "body exceeds 1 KiB limit", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if body.A == "" || body.B == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id_a and activity_id_b required", r.URL.Path)
		return
	}
	if _, err := uuid.Parse(body.A); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id_a not a valid UUID", r.URL.Path)
		return
	}
	if _, err := uuid.Parse(body.B); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id_b not a valid UUID", r.URL.Path)
		return
	}

	// Kanonische Reihenfolge: A < B (entspricht dem PK/Unique-Index in fusion_candidates).
	a, b := body.A, body.B
	if a > b {
		a, b = b, a
	}

	tag, err := h.DB.Pool.Exec(r.Context(), `
		UPDATE fusion_candidates
		SET dismissed_at = NOW()
		WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3 AND dismissed_at IS NULL
	`, userID, a, b)
	if err != nil {
		slog.Error("dismiss fusion candidate: DB error", "user_id", userID, "a", a, "b", b, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
		return
	}
	// Idempotent: kein Match (bereits dismissed oder Paar existiert nicht) → 204.
	_ = tag
	w.WriteHeader(http.StatusNoContent)
}
