package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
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
	fusionJobCompleteTimeout   = 5 * time.Second
	fusionFailureNotifyWindow  = 30 * time.Minute
	maxFusionCatchupPasses     = 2
	maxFusionReplaceRetries    = 3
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
		age := state.DBNow.Sub(*state.InvalidatedAt)
		if age < 0 {
			age = 0
		}
		if age < debounce {
			remaining := debounce - age + fusionQueueRescheduleSlack
			h.scheduleFusionQueueCompute(userID, remaining)
			return false
		}
	}

	jobID, created, err := h.DB.InsertBackgroundJobGuarded(ctx, userID, "fusion_queue_compute", nil, nil, 0)
	if err != nil {
		slog.Warn("fusion queue compute: insert job failed", "user_id", userID, "error", err)
		return false
	}
	if !created {
		return true
	}

	h.cancelPendingFusionQueueTimer(userID)
	shutdown.Go("fusion-queue-compute-"+jobID, func(bgCtx context.Context) {
		h.runFusionQueueCompute(bgCtx, jobID, userID, state.InvalidationSeq)
	})
	return true
}

func isFusionCtxCancelled(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func isRetryableFusionReplaceError(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	return pgErr.Code == "40P01" || pgErr.Code == "40001" || pgErr.Code == "23503"
}

func isTransientFusionTier2Error(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr != nil {
		return true
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		if pgErr.Code == "40P01" || pgErr.Code == "40001" {
			return true
		}
		// Class 08 (connection exception), 53 (insufficient resources),
		// 57 (operator intervention / admin shutdown).
		if strings.HasPrefix(pgErr.Code, "08") || strings.HasPrefix(pgErr.Code, "53") || strings.HasPrefix(pgErr.Code, "57") {
			return true
		}
	}
	return false
}

func (h *Handler) completeFusionJob(jobID string, failed bool, errorText string, opts database.CompleteJobOptions) {
	completeCtx, cancel := context.WithTimeout(context.Background(), fusionJobCompleteTimeout)
	defer cancel()
	if err := h.DB.CompleteBackgroundJobWithOptions(completeCtx, jobID, failed, errorText, opts); err != nil {
		slog.Warn("fusion queue compute: complete job failed", "job_id", jobID, "failed", failed, "error", err)
	}
}

func (h *Handler) completeFusionJobFailed(userID, jobID, errorText string) {
	suppressNotif := false
	checkCtx, cancel := context.WithTimeout(context.Background(), fusionJobCompleteTimeout)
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

func (h *Handler) replaceFusionCandidatesWithRetry(ctx context.Context, userID string, candidates []database.FusionCandidateInsert, computedSeq int64) (int, error) {
	var lastErr error
	for attempt := 0; attempt < maxFusionReplaceRetries; attempt++ {
		newCount, err := h.DB.ReplaceFusionCandidatesReturningNewCount(ctx, userID, candidates, computedSeq)
		if err == nil {
			return newCount, nil
		}
		lastErr = err
		if isFusionCtxCancelled(ctx, err) || !isRetryableFusionReplaceError(err) || attempt == maxFusionReplaceRetries-1 {
			return 0, err
		}
		slog.Warn("fusion queue compute: retryable DB error replacing candidates, retrying replace step",
			"user_id", userID, "attempt", attempt+1, "error", err)
		backoff := time.Duration(25*(1<<attempt)) * time.Millisecond
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(backoff):
		}
	}
	return 0, lastErr
}

// runFusionQueueCompute executes Tier-2 duplicate detection in the background,
// updates fusion_candidates, runs clique integration, and handles bounded
// catch-up if new activities arrive while the job is running.
func (h *Handler) runFusionQueueCompute(ctx context.Context, jobID, userID string, startSeq int64) {
	start := time.Now()

	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("fusion queue compute panicked", "panic", rec, "job_id", jobID)
			h.completeFusionJobFailed(userID, jobID, fmt.Sprintf("panic: %v", rec))
		}
	}()

	slog.Info("fusion queue compute: starting", "job_id", jobID, "user_id", userID)

	currentSeq := startSeq
	totalNewCandidates := 0
	lastCandidateCount := 0
	var followUpDelay time.Duration

	for pass := 0; pass <= maxFusionCatchupPasses; pass++ {
		if ctx.Err() != nil {
			h.completeFusionJobCancelled(jobID)
			return
		}

		settings, err := h.DB.GetImportSettings(ctx, userID)
		if err != nil && isFusionCtxCancelled(ctx, err) {
			h.completeFusionJobCancelled(jobID)
			return
		}
		threshold := 75.0
		timeWindowMin := 30
		if settings != nil {
			threshold = float64(settings.GPSDuplicateThreshold)
			if settings.FusionTimeWindowMin > 0 {
				timeWindowMin = settings.FusionTimeWindowMin
			}
		}

		activityIDs, err := h.DB.GetFusionQueueActivities(ctx, userID, 0)
		if err != nil {
			if isFusionCtxCancelled(ctx, err) {
				h.completeFusionJobCancelled(jobID)
				return
			}
			slog.Error("fusion queue compute: load activities failed", "error", err)
			h.completeFusionJobFailed(userID, jobID, err.Error())
			return
		}

		if len(activityIDs) < 2 {
			if _, err := h.replaceFusionCandidatesWithRetry(ctx, userID, nil, currentSeq); err != nil {
				if isFusionCtxCancelled(ctx, err) {
					h.completeFusionJobCancelled(jobID)
					return
				}
				slog.Error("fusion queue compute: clear candidates failed", "error", err)
				h.completeFusionJobFailed(userID, jobID, err.Error())
				return
			}
			lastCandidateCount = 0
		} else {
			maxDurationSec, err := h.DB.GetMaxFusionActivityDurationSec(ctx, userID)
			if err != nil {
				if isFusionCtxCancelled(ctx, err) {
					h.completeFusionJobCancelled(jobID)
					return
				}
				slog.Warn("fusion queue compute: load max activity duration failed, computing on demand", "error", err)
				maxDurationSec = 0
			}

			h.DB.UpdateBackgroundJobTotal(ctx, jobID, int64(len(activityIDs))) //nolint:errcheck
			if pass > 0 {
				h.DB.UpdateBackgroundJobProgress(ctx, jobID, 0) //nolint:errcheck
			}

			seen := make(map[string]bool)
			var candidates []database.FusionCandidateInsert
			var transientTier2Err error

			for i, actID := range activityIDs {
				if ctx.Err() != nil {
					h.completeFusionJobCancelled(jobID)
					return
				}

				matches, err := importer.CheckTier2WithMaxDuration(ctx, h.DB, userID, actID, threshold, timeWindowMin, maxDurationSec)
				if err != nil {
					if isFusionCtxCancelled(ctx, err) {
						h.completeFusionJobCancelled(jobID)
						return
					}
					slog.Warn("fusion queue compute: tier-2 check failed", "id", actID, "error", err)
					if isTransientFusionTier2Error(err) && transientTier2Err == nil {
						transientTier2Err = err
					}
					continue
				}
				for _, c := range matches {
					actA, actB := c.ActivityIDA, c.ActivityIDB
					richA, richB := c.FieldRichnessA, c.FieldRichnessB
					if actA > actB {
						actA, actB = actB, actA
						richA, richB = richB, richA
					}
					key := actA + ":" + actB
					if seen[key] {
						continue
					}
					seen[key] = true
					candidates = append(candidates, database.FusionCandidateInsert{
						ActivityIDA:    actA,
						ActivityIDB:    actB,
						OverlapPercent: c.OverlapPercent,
						FieldRichnessA: richA,
						FieldRichnessB: richB,
						TimeDiffSec:    c.TimeDiffSec,
					})
				}
				h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(i+1)) //nolint:errcheck
			}

			if ctx.Err() != nil {
				h.completeFusionJobCancelled(jobID)
				return
			}

			if transientTier2Err != nil {
				// Retry transient DB/network errors within the catch-up budget without
				// advancing fusion_computed_seq on partial results; non-transient
				// per-activity errors are logged and skipped above.
				if pass < maxFusionCatchupPasses {
					continue
				}
				slog.Error("fusion queue compute: persistent transient tier-2 error", "job_id", jobID, "error", transientTier2Err)
				h.completeFusionJobFailed(userID, jobID, transientTier2Err.Error())
				return
			}

			newCount, err := h.replaceFusionCandidatesWithRetry(ctx, userID, candidates, currentSeq)
			if err != nil {
				if isFusionCtxCancelled(ctx, err) {
					h.completeFusionJobCancelled(jobID)
					return
				}
				slog.Error("fusion queue compute: replace candidates failed", "error", err)
				h.completeFusionJobFailed(userID, jobID, err.Error())
				return
			}
			totalNewCandidates += newCount
			lastCandidateCount = len(candidates)

			// Clique integration: automatically group duplicate cliques into RecordingGroups.
			if len(candidates) > 0 {
				if err := h.runCliqueIntegration(ctx, userID, threshold); err != nil {
					if isFusionCtxCancelled(ctx, err) {
						h.completeFusionJobCancelled(jobID)
						return
					}
					// Non-fatal: clique integration does not fail the job.
					slog.Warn("fusion queue compute: clique integration failed", "error", err)
				}
			}
		}

		// Re-check staleness in case additional uploads arrived during this run.
		nextState, err := h.DB.GetFusionCacheState(ctx, userID)
		if err != nil {
			if isFusionCtxCancelled(ctx, err) {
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
			age := nextState.DBNow.Sub(*nextState.InvalidatedAt)
			if age < 0 {
				age = 0
			}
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
		currentSeq = nextState.InvalidationSeq
	}

	slog.Info("fusion queue compute: done",
		"user_id", userID,
		"candidates", lastCandidateCount,
		"new_candidates", totalNewCandidates,
		"duration", time.Since(start),
	)

	// Emit the user-facing notification BEFORE marking the job completed so clients
	// observing completion immediately see the updated unread count.
	if totalNewCandidates > 0 {
		fallbackTitle := fmt.Sprintf("%d possible fusion candidates found", totalNewCandidates)
		if totalNewCandidates == 1 {
			fallbackTitle = "1 possible fusion candidate found"
		}
		notifCtx, notifCancel := context.WithTimeout(context.Background(), fusionJobCompleteTimeout)
		if err := h.DB.CreateNotificationKeyed(
			notifCtx,
			userID,
			"fusion",
			fallbackTitle,
			"",
			"notifications.fusion.candidatesFound",
			map[string]any{"count": totalNewCandidates},
		); err != nil {
			slog.Warn("fusion queue compute: create candidates notification failed", "user_id", userID, "error", err)
		}
		notifCancel()
	}

	h.completeFusionJob(jobID, false, "", database.CompleteJobOptions{
		SuppressSuccessNotification: true,
	})

	if followUpDelay > 0 && ctx.Err() == nil {
		h.scheduleFusionQueueCompute(userID, followUpDelay)
	}
}

// runCliqueIntegration lädt alle Fusion-Kandidatenpaare, baut Cliquen und
// legt für jede Clique eine RecordingGroup an (oder erweitert eine bestehende).
func (h *Handler) runCliqueIntegration(ctx context.Context, userID string, threshold float64) error {
	pairs, err := h.DB.GetAllFusionCandidatePairs(ctx, userID)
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
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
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
