package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// resourceLockKey is the advisory-lock key of a resource class, shared with
// database.BeginGeodataJob.
func resourceLockKey(class string) string { return database.ResourceLockName(class) }

type claimResult int

const (
	claimNone     claimResult = iota // nothing due
	claimSkipped                     // the selected schedule was left due
	claimDeferred                    // the schedule was changed and committed without a run
	claimStarted                     // a run was inserted
)

func (e *Engine) claimLoop() {
	ctx := e.loopsCtx
	e.claimPass(ctx)
	for {
		wait := e.t.Claim
		if j := e.t.ClaimJitter; j > 0 {
			wait += jitter(2*j) - j
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-e.pokeCh:
			t.Stop()
		case <-t.C:
		}
		e.claimPass(ctx)
	}
}

// claimPaused reports whether claiming pauses because no heartbeat
// succeeded within FenceAfter.
func (e *Engine) claimPaused() bool {
	last := time.Unix(0, e.lastHB.Load())
	return e.now().Sub(last) > e.t.FenceAfter
}

// claimPass claims due schedules until nothing is claimable (§4.6).
func (e *Engine) claimPass(ctx context.Context) {
	if !e.cfg.RunsTasks || e.closing.Load() || ctx.Err() != nil {
		return
	}
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	if e.closing.Load() || e.claimPaused() {
		return
	}
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	keys := e.cat.clusterKeys(e.cfg.Accounts.Enabled())
	if len(keys) == 0 {
		return
	}
	var skipped []string
	for range 10000 {
		// A claim transaction can take up to 2×StatementTO, so the pause is
		// checked before every claim, not once per pass.
		if e.closing.Load() || ctx.Err() != nil || e.claimPaused() {
			return
		}
		// The claim transaction does not end with the loops' context: a
		// cancellation hitting its commit would leave the outcome unknown
		// (a committed run nobody starts). closing stops the pass instead.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*e.t.StatementTO)
		res, id, err := e.claimOne(cctx, keys, skipped)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("tasks: claim failed", "error", err)
			}
			return
		}
		switch res {
		case claimNone:
			return
		case claimSkipped:
			skipped = append(skipped, id)
		}
	}
}

// claimOne runs one claim transaction. It returns the schedule id for skips.
func (e *Engine) claimOne(ctx context.Context, keys, skipped []string) (claimResult, string, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return claimNone, "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if skipped == nil {
		skipped = []string{}
	}
	var now time.Time
	s, err := scanSchedule(tx.QueryRow(ctx, `
		SELECT `+scheduleCols+`, now()
		  FROM task_schedules s
		 WHERE NOT s.retired AND ((s.enabled AND s.next_run_at <= now())
		       OR (NOT s.enabled AND s.disabled_run_requested_at IS NOT NULL))
		   AND s.id <> ALL($1::uuid[]) AND s.task_key = ANY($2::text[])
		 ORDER BY CASE WHEN s.enabled THEN s.next_run_at ELSE s.disabled_run_requested_at END
		 FOR UPDATE SKIP LOCKED
		 LIMIT 1`, skipped, keys), &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return claimNone, "", nil
	}
	if err != nil {
		return claimNone, "", fmt.Errorf("select due schedule: %w", err)
	}
	def, ok := e.cat.Lookup(s.TaskKey)
	if !ok || def.Locality != Cluster {
		return claimSkipped, s.ID, nil
	}

	if !s.Enabled {
		// Use the same execution path as an enabled manual request. Only
		// the explicit timestamp selected above can authorize this run.
		if err := s.checkRequest(directRunNow); err != nil {
			return claimSkipped, s.ID, nil
		}
		s.NextRunAt, s.NextTrigger = s.DisabledRunRequestedAt, new(TriggerManual)
		s.IgnoreWindowOnce, s.RetryAttempt = true, 0
	}

	// 1. Preconditions that leave the schedule due.
	if def.Enabled != nil && !e.cfg.Accounts.Enabled() {
		if ok, _ := def.Enabled(); !ok {
			return claimSkipped, s.ID, nil
		}
	}
	vols := def.NeedsVolumes
	if def.VolumesFn != nil {
		v, verr := e.claimVolumes(ctx, tx, def)
		if verr != nil {
			if errors.Is(verr, ErrNotThisWorker) {
				slog.Debug("tasks: task cannot run on this worker, leaving schedule due", "task", def.Key, "reason", verr)
			} else {
				slog.Warn("tasks: volume function failed, leaving schedule due", "task", def.Key, "error", verr)
			}
			return claimSkipped, s.ID, nil
		}
		vols = v
	}
	for _, v := range vols {
		if !e.hasVolume(v) {
			return claimSkipped, s.ID, nil
		}
	}
	for _, c := range def.BuildCapabilities {
		if e.cfg.CapabilityConfigured != nil && !e.cfg.CapabilityConfigured(c) {
			return claimSkipped, s.ID, nil
		}
	}
	var running bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM background_jobs WHERE schedule_id = $1::uuid AND status = 'running')`, s.ID,
	).Scan(&running); err != nil {
		return claimNone, "", err
	}
	if running {
		return claimSkipped, s.ID, nil
	}
	userID := SystemUserID
	if s.Scope == ScopeUser && s.UserID != nil {
		userID = *s.UserID
		permitted, perr := e.ownerPermitted(ctx, tx, userID, def)
		if perr != nil {
			return claimNone, "", perr
		}
		if !permitted {
			if _, err := tx.Exec(ctx, `
				UPDATE task_schedules SET enabled = false, next_run_at = NULL, next_trigger = NULL,
				       disabled_run_requested_at = NULL, requested_by = NULL, ignore_window_once = false,
				       rerun_requested = false, last_error = $2, updated_at = now()
				 WHERE id = $1::uuid`, s.ID, CodeOwnerNotAllow); err != nil {
				return claimNone, "", err
			}
			return claimDeferred, s.ID, tx.Commit(ctx)
		}
	}

	// 2. Maintenance window for geodata and offline map runs no admin
	// requested.
	if windowApplies(def.Resource) && !s.IgnoreWindowOnce {
		w := effectiveWindow(e.cfg.Settings)
		zone, loc := EffectiveTimezone(e.cfg.Settings)
		if w.Enabled && !WindowOpenAt(w, loc, now) {
			opening := NextWindowOpening(w, zone, now)
			if _, err := tx.Exec(ctx, `UPDATE task_schedules SET next_run_at = $2, updated_at = now() WHERE id = $1::uuid`, s.ID, opening); err != nil {
				return claimNone, "", err
			}
			slog.Info("tasks: run deferred to the maintenance window", "task", def.Key, "schedule_id", s.ID, "opens", opening)
			return claimDeferred, s.ID, tx.Commit(ctx)
		}
	}

	// 3. Resource class.
	if def.Resource != ResourceNone {
		var locked bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, resourceLockKey(def.Resource)).Scan(&locked); err != nil {
			return claimNone, "", err
		}
		if !locked {
			return claimSkipped, s.ID, nil
		}
		free, ferr := e.resourceFree(ctx, tx, def.Resource)
		if ferr != nil {
			return claimNone, "", ferr
		}
		if !free {
			return claimSkipped, s.ID, nil
		}
	}

	// 4. Insert the run.
	triggeredBy := TriggerSchedule
	if s.NextTrigger != nil {
		triggeredBy = *s.NextTrigger
	}
	continuesSince := time.Time{}
	if s.LastJobID != nil {
		var lastErr *string
		var lastCS *time.Time
		var lastStart time.Time
		err := tx.QueryRow(ctx, `
			SELECT error, (metadata->>'continues_since')::timestamptz, started_at
			  FROM background_jobs WHERE id = $1::uuid`, *s.LastJobID).Scan(&lastErr, &lastCS, &lastStart)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return claimNone, "", err
		}
		if err == nil && lastErr != nil && *lastErr == CodeShutdown {
			continuesSince = lastStart
			if lastCS != nil {
				continuesSince = *lastCS
			}
		}
	}
	meta := map[string]any{}
	if continuesSince.IsZero() {
		meta["continues_since"] = now
	} else {
		meta["continues_since"] = continuesSince
	}
	event := nilIfNull(s.PendingEvent)
	if event != nil {
		meta["event"] = rawJSON(event)
	}
	if err := dbaccount.SetLocal(ctx, tx, "skadia.worker_id", e.cfg.WorkerID); err != nil {
		return claimNone, "", err
	}
	var jobID string
	err = tx.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by,
		                             attempt, resource_class, cancellable, metadata)
		VALUES ($1, $2, 'running', $3, $4::uuid, $5, $6, NULLIF($7, ''), true, $8::jsonb)
		ON CONFLICT DO NOTHING
		RETURNING id::text`,
		userID, def.JobType, def.Key, s.ID, triggeredBy, s.RetryAttempt+1, def.Resource, mustJSON(meta),
	).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return claimSkipped, s.ID, nil
	}
	if err != nil {
		return claimNone, "", fmt.Errorf("insert run: %w", err)
	}

	// 5. Schedule bookkeeping.
	if _, err := tx.Exec(ctx, `
		UPDATE task_schedules
		   SET last_run_at = now(), last_job_id = $2::uuid, ignore_window_once = false,
		       next_run_at = NULL, next_trigger = NULL, disabled_run_requested_at = NULL,
		       pending_event = NULL, updated_at = now()
		 WHERE id = $1::uuid`, s.ID, jobID); err != nil {
		return claimNone, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return claimNone, "", err
	}
	if s.NextRunAt != nil {
		e.metrics.DueLag.WithLabelValues(def.Key).Observe(max(0, now.Sub(*s.NextRunAt).Seconds()))
	}
	if e.claimPaused() {
		// The heartbeat failed for FenceAfter while the claim ran: peers may
		// judge this worker dead before fencing would stop the run, so it is
		// not started (see endUnstartedRun).
		e.endUnstartedRun(ctx, jobID, s)
		return claimStarted, s.ID, nil
	}
	params := s.Params
	if len(params) == 0 {
		params = []byte("{}")
	}
	e.startRun(claimedRun{
		jobID:          jobID,
		def:            def,
		scheduleID:     s.ID,
		userID:         userID,
		scope:          s.Scope,
		accounts:       e.cfg.Accounts,
		triggeredBy:    triggeredBy,
		params:         params,
		event:          event,
		period:         periodOf(s.Timing),
		continuesSince: continuesSince,
	})
	return claimStarted, s.ID, nil
}

// Reuse the locked transaction for volume discovery. A claim must not
// wait for the map pool while it holds a connection from the main pool.
func (e *Engine) claimVolumes(ctx context.Context, tx pgx.Tx, d *Definition) (vols []string, err error) {
	if !e.cfg.Accounts.Enabled() {
		return d.VolumesFn(ctx, nil)
	}
	err = e.cfg.Accounts.InSystem(ctx, tx, dbaccount.Settings, func(ctx context.Context) error {
		var lookupErr error
		vols, lookupErr = d.VolumesFn(ctx, tx)
		return lookupErr
	})
	return vols, err
}

// endUnstartedRun ends a run committed by a claim whose worker paused
// claiming meanwhile, before it started, through the shutdown branch of
// §4.9: the schedule is due again at once (any worker can claim it), keeps
// its trigger and event, counts no failure and notifies nobody, and the
// next run continues the period of this one. A failure here leaves the
// row running on this worker for the heartbeat or the reaper to end.
func (e *Engine) endUnstartedRun(ctx context.Context, jobID string, before scheduleRow) {
	key := before.TaskKey
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.t.StatementTO)
	defer cancel()
	ok, err := e.completeRun(cctx, completion{unstarted: &before, jobID: jobID, expectedWorker: e.cfg.WorkerID, out: outcome{kind: outcomeShutdown}})
	if err != nil {
		slog.Warn("tasks: ending a run claimed while claiming paused failed", "job_id", jobID, "task", key, "error", err)
		return
	}
	if ok {
		slog.Warn("tasks: heartbeat lost during the claim, run not started", "job_id", jobID, "task", key)
	}
}

// rawJSON embeds already-encoded JSON in a map marshalled by mustJSON.
type rawJSON []byte

func (r rawJSON) MarshalJSON() ([]byte, error) { return r, nil }

// resourceFree evaluates the class rule (§4.6) inside the claim transaction.
func (e *Engine) resourceFree(ctx context.Context, tx pgx.Tx, class string) (bool, error) {
	switch class {
	case ResourceGeodata:
		if e.cfg.LegacyGeodataJobTypes == nil {
			busy, err := database.GeodataSlotBusy(ctx, tx)
			return !busy, err
		}
		var busy bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM background_jobs
			                WHERE status = 'running'
			                  AND (resource_class = 'geodata' OR job_type = ANY($1::text[])))`,
			e.legacyGeodataTypes()).Scan(&busy)
		return !busy, err
	case ResourceUserBulk, ResourceUserFetch:
		var n int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE status = 'running' AND resource_class = $1`, class).Scan(&n)
		return n < 2, err
	case ResourceOfflineMap:
		// One run cluster-wide; geodata runs do not count.
		var busy bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM background_jobs WHERE status = 'running' AND resource_class = 'offline_map')`).Scan(&busy)
		return !busy, err
	}
	return true, nil
}

func (e *Engine) legacyGeodataTypes() []string {
	if e.cfg.LegacyGeodataJobTypes == nil {
		return database.LegacyGeodataJobTypes
	}
	return e.cfg.LegacyGeodataJobTypes
}

// ownerPermitted checks the owner of a user-scope schedule.
func (e *Engine) ownerPermitted(ctx context.Context, tx pgx.Tx, userID string, def *Definition) (bool, error) {
	var deleted bool
	err := tx.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM users WHERE id = $1::uuid`, userID).Scan(&deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if deleted {
		return false, nil
	}
	if e.hooks.UserPermitted != nil {
		return e.hooks.UserPermitted(ctx, tx, userID, def)
	}
	return true, nil
}
