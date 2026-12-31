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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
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
// GET /api/v1/fusion-queue?limit=20[&trigger=debounced]
//
// After a failure, automatic retries wait even on page visits. Reads with
// trigger=debounced also wait for uploads to settle. Both delays return
// computing=false until a job starts.
func (h *Handler) GetFusionQueue(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	limit := recordingQueryInt(r, "limit", 20, 1, 100)
	computing := h.fusionQueueComputing(r, userID)

	// Return cached results (may be empty on first load)
	rows, err := h.DB.GetCachedFusionCandidates(r.Context(), userID, limit)
	if err != nil {
		slog.Error("fusion queue: cache read failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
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

// GetFusionCases returns one decision per pair of sides. A zero limit
// still triggers comparison and returns the total and computing state.
func (h *Handler) GetFusionCases(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	limit := recordingQueryInt(r, "limit", 20, 0, 100)
	computing := h.fusionQueueComputing(r, userID)
	page, err := h.DB.GetFusionCases(r.Context(), userID, limit)
	if err != nil {
		slog.Error("get fusion cases", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get fusion cases", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, struct {
		database.FusionCasePage
		Computing bool `json:"computing"`
	}{page, computing})
}

func (h *Handler) fusionQueueComputing(r *http.Request, userID string) bool {
	// Page visits bypass only the upload debounce.
	trigger := fusionPageVisit
	if r.URL.Query().Get("trigger") == "debounced" {
		trigger = fusionDebounced
	}
	state, err := h.DB.GetFusionCacheState(r.Context(), userID)
	if err != nil {
		slog.Error("fusion queue: cache check failed", "error", err)
	}
	computing := false
	if err == nil && state.Stale {
		computing = h.triggerFusionQueueCompute(r.Context(), userID, state, trigger)
	} else if err == nil {
		running, _ := h.DB.HasRunningJob(r.Context(), userID, "fusion_queue_compute")
		computing = running
	}
	return computing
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
func (h *Handler) scheduleFusionQueueCompute(parent context.Context, userID string, delay time.Duration) {
	if userID == "" || shutdown.IsClosed() {
		return
	}
	work, ok := h.detachedJob(parent, "", "fusion_queue_compute", userID)
	if !ok {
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
		h.fusionQueueTimers = make(map[string]*dbaccount.Delayed)
	}
	if existing := h.fusionQueueTimers[userID]; existing != nil {
		existing.Stop()
	}
	var timer *dbaccount.Delayed
	timer = dbaccount.After(work, delay, func(work context.Context) {
		h.fusionQueueMu.Lock()
		if h.fusionQueueClosed || h.fusionQueueTimers[userID] != timer {
			h.fusionQueueMu.Unlock()
			return
		}
		delete(h.fusionQueueTimers, userID)
		h.fusionQueueMu.Unlock()

		ctx, cancel := context.WithTimeout(work, 30*time.Second)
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
	if err != nil {
		slog.Warn("fusion queue: cache staleness check failed", "error", err)
	} else if state.Stale {
		h.triggerFusionQueueCompute(ctx, userID, state, fusionDebounced)
	}
}

type fusionTrigger int

const (
	fusionDebounced fusionTrigger = iota
	fusionPageVisit
	fusionManualRescan
)

// triggerFusionQueueCompute enqueues a background fusion-queue recompute job using an
// already-loaded FusionCacheState. It returns true when a recompute job is running
// (newly started or already in progress), and false when skipped, fast-pathed (no
// possible pair), or deferred by debounce or failure backoff.
func (h *Handler) triggerFusionQueueCompute(ctx context.Context, userID string, state database.FusionCacheState, trigger fusionTrigger) bool {
	if !state.Stale || shutdown.IsClosed() {
		return false
	}

	// Fast-path when no pair can exist: atomically clear any stale non-dismissed
	// cache entries and advance fusion_computed_seq synchronously without creating
	// a background_jobs row or notification.
	hasPartners, err := h.DB.HasFusionPartners(ctx, userID)
	if err != nil {
		slog.Warn("fusion queue compute: check for partners failed", "user_id", userID, "error", err)
		return false
	}
	if !hasPartners {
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
	if trigger == fusionDebounced && debounce > 0 && state.InvalidatedAt != nil {
		age := max(state.DBNow.Sub(*state.InvalidatedAt), 0)
		if age < debounce {
			remaining := debounce - age + fusionQueueRescheduleSlack
			h.scheduleFusionQueueCompute(ctx, userID, remaining)
			return false
		}
	}

	insertCtx, cancel := jobInsertContext(ctx)
	defer cancel()
	start, err := h.DB.InsertFusionJob(insertCtx, userID, trigger == fusionManualRescan)
	if err != nil {
		slog.Warn("fusion queue compute: insert job failed", "user_id", userID, "error", err)
		return false
	}
	if start.RetryIn > 0 {
		h.scheduleFusionQueueCompute(ctx, userID, start.RetryIn+fusionQueueRescheduleSlack)
		return false
	}
	if start.JobID == "" {
		return start.Running
	}
	jobID := start.JobID

	h.cancelPendingFusionQueueTimer(userID)
	h.goLocalJob(ctx, "fusion-queue-compute-"+jobID, jobID, "fusion_queue_compute", userID, func(bgCtx context.Context) {
		h.runFusionQueueCompute(bgCtx, jobID, userID)
	})
	return true
}

// isTransientFusionError reports whether trying again can help. An error without
// SQLSTATE did not come from a statement, for example a lost connection.
func isTransientFusionError(err error) bool {
	if dbaccount.Refused(err) {
		return false
	}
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
	return !dbaccount.Refused(err) && (!ok || pgErr.Code == "57014")
}

func (h *Handler) completeFusionJob(jobID string, failed bool, errorText string, opts database.CompleteJobOptions) {
	if err := h.endJob(jobID, failed, errorText, opts); err != nil {
		slog.Warn("fusion queue compute: complete job failed", "job_id", jobID, "failed", failed, "error", err)
	}
}

func (h *Handler) completeFusionJobFailed(userID, jobID, errorText string) {
	suppressNotif := false
	checkCtx, cancel := context.WithTimeout(dbaccount.System(context.Background(), dbaccount.Jobs), fusionNotifyTimeout)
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
	h.DB.StartBackgroundJobPhase(dbaccount.System(ctx, dbaccount.Jobs), jobID, pass.JobPhase(), int64(len(pending))) //nolint:errcheck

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
			h.DB.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(done)) //nolint:errcheck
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

	// Group settled matches even when another pair needs a later pass.
	if outcome.Applied && len(pass.Pairs) > 0 {
		if err := h.runCliqueIntegration(ctx, userID, pass.Threshold, pass.TimeWindowMin, outcome.Unsettled); err != nil {
			if ctx.Err() != nil {
				return err
			}
			// Non-fatal: clique integration does not fail the job.
			slog.Warn("fusion queue compute: clique integration failed", "error", err)
			if database.IsRecordingGroupBusy(err) {
				// The pass counts as computed, so nothing would group the rest.
				if err := h.DB.InvalidateFusionCache(ctx, userID); err != nil {
					slog.Warn("fusion queue compute: repeat of the grouping not requested", "error", err)
				}
			}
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
			h.completeFusionJobFailed(userID, jobID, publicerr.Text(err))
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
	notifCtx, notifCancel := context.WithTimeout(context.WithoutCancel(ctx), fusionNotifyTimeout)
	totalNewCandidates, err := h.DB.AnnounceNewFusionCandidates(notifCtx, userID, func(tx pgx.Tx, count int) error {
		const title = "New possible recording groups found"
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
		h.scheduleFusionQueueCompute(ctx, userID, followUpDelay)
	}
}

// runCliqueIntegration proposes groups from the settled pairs of this pass.
func (h *Handler) runCliqueIntegration(ctx context.Context, userID string, threshold float64, timeWindowMin int, unsettled []database.FusionPair) error {
	rules := database.NewRecordingMatchRules(threshold, timeWindowMin, unsettled)
	pairs, err := h.DB.GetAllFusionCandidatePairs(ctx, userID, rules)
	if err != nil {
		return fmt.Errorf("load fusion candidate pairs: %w", err)
	}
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

	sets := make([][]string, len(cliques))
	for i, clique := range cliques {
		sets[i] = clique
	}
	if _, err := h.DB.GroupMatchingRecordings(ctx, userID, sets, rules); err != nil {
		return fmt.Errorf("group matching recordings: %w", err)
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
// no second one runs at the same time. Without a possible pair there is
// nothing to compare and computing is false.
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
		"computing": h.triggerFusionQueueCompute(r.Context(), userID, state, fusionManualRescan),
	})
}

// decodeFusionPair reads the two recordings of a pair from the request body
// {"activity_id_a": "<uuid>", "activity_id_b": "<uuid>"}, in any order. The
// result has the canonical spelling: uuid.Parse accepts more than the database.
// It answers a broken request itself and then returns false.
func decodeFusionPair(w http.ResponseWriter, r *http.Request) ([]string, *time.Time, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)

	var body struct {
		A           string          `json:"activity_id_a"`
		B           string          `json:"activity_id_b"`
		DismissedAt json.RawMessage `json:"dismissed_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Too Large", "body exceeds 1 KiB limit", r.URL.Path)
			return nil, nil, false
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return nil, nil, false
	}
	if body.A == "" || body.B == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id_a and activity_id_b required", r.URL.Path)
		return nil, nil, false
	}
	a, err := uuid.Parse(body.A)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id_a not a valid UUID", r.URL.Path)
		return nil, nil, false
	}
	b, err := uuid.Parse(body.B)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id_b not a valid UUID", r.URL.Path)
		return nil, nil, false
	}
	var stamp *time.Time
	if body.DismissedAt != nil {
		if err := json.Unmarshal(body.DismissedAt, &stamp); err != nil || stamp == nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid dismissed_at", r.URL.Path)
			return nil, nil, false
		}
	}
	return []string{a.String(), b.String()}, stamp, true
}

// DismissFusionCandidate keeps the two recordings of a pair separate: the queue
// no longer offers them, and they are not grouped automatically.
//
// POST /api/v1/fusion-candidates/dismiss
//
// Answers 200 with dismissed_at for a new decision, 204 if the pair is
// already dismissed or does not exist.
func (h *Handler) DismissFusionCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	pair, _, ok := decodeFusionPair(w, r)
	if !ok {
		return
	}
	stamp, err := h.DB.DismissFusionPair(r.Context(), userID, pair)
	if err != nil {
		slog.Error("dismiss fusion candidate: DB error", "user_id", userID, "pair", pair, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
		return
	}
	if stamp == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]time.Time{"dismissed_at": stamp.UTC()})
}

// RestoreFusionCandidate takes back a dismissal. A newer decision than
// the optional dismissed_at survives and returns 409.
//
// POST /api/v1/fusion-candidates/restore
//
// Answers 204 also when the pair was open already, and 404 when the user has no
// such pair.
func (h *Handler) RestoreFusionCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	pair, stamp, ok := decodeFusionPair(w, r)
	if !ok {
		return
	}
	err := h.DB.RestoreFusionPair(r.Context(), userID, pair, stamp)
	switch {
	case errors.Is(err, database.ErrNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "fusion candidate not found", r.URL.Path)
	case errors.Is(err, database.ErrFusionDismissalChanged):
		httputil.WriteError(w, http.StatusConflict, "Conflict", "fusion dismissal changed", r.URL.Path)
	case err != nil:
		slog.Error("restore fusion candidate: DB error", "user_id", userID, "pair", pair, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
