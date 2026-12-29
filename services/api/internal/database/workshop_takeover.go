package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/buildinfo"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Automatic takeover: a lease job switches each account to the dated
// workshop history once, without waiting for the user. Review points do
// not hold it back; they stay questions in the workshop afterwards. Only
// legacy data that does not reconcile, a blocking issue or an error keeps
// the account on the legacy data, and the outcome is stored in
// workshop_takeover_checks so it can be shown.
//
// The evaluation reads a repeatable snapshot without the workshop lock. The
// commit then takes the lock without waiting, plans the same request again
// and only writes when the digest is unchanged, so a change in between ends
// the attempt and the next sweep evaluates again. The request ID is fixed
// per account: a repeated commit replays the stored receipt, and the
// journal's unique first sequence admits a single takeover.

// JobTypeWorkshopTakeover is the lease job that switches one account.
const JobTypeWorkshopTakeover = "workshop_takeover"

// Outcomes stored in workshop_takeover_checks.outcome.
const (
	WorkshopTakeoverActivated  = "activated"
	WorkshopTakeoverUnbalanced = "unbalanced"
	WorkshopTakeoverBlocked    = "blocked"
	WorkshopTakeoverError      = "error"  // a transient failure, retried at next_attempt_at
	WorkshopTakeoverFailed     = "failed" // not retried, see the reasons below
)

// Reasons of WorkshopTakeoverFailed.
const (
	WorkshopTakeoverPermanent = "permanent" // repeating the attempt would fail the same way
	WorkshopTakeoverExhausted = "exhausted" // the last retry of a transient failure failed too
)

// workshopTakeoverAttempts bounds the attempts after transient failures;
// with 1, 5, 25 and 125 minutes in between they span about two and a half
// hours.
const workshopTakeoverAttempts = 5

// Reasons an attempt ended without storing an outcome. The sweep tries the
// account again when the reason no longer applies.
const (
	WorkshopTakeoverDisabled = "disabled" // switched off by the operator
	WorkshopTakeoverActive   = "active"   // the account was already switched
	WorkshopTakeoverDeferred = "deferred" // a restore, rule run or deletion is running
	WorkshopTakeoverChanged  = "changed"  // data changed between evaluation and commit
	WorkshopTakeoverBusy     = "busy"     // another writer holds the workshop lock
)

// Jobs that write legacy gear data in bulk or remove the account. A restore
// fails when the account switches while it runs; a restore without a job
// row holds the restore mark instead (HoldWorkshopRestore).
var workshopTakeoverDeferringJobs = []string{"data_import", JobTypeApplyRules, JobTypeApplyRule, "gdpr_purge"}

// A restore without a job row (the command line import) marks itself with
// a session-level advisory lock on this key for the account, held for the
// whole restore. The lock ends with its connection, also when the process
// dies, and pg_locks shows it to every process of the installation.
const workshopRestoreMarkKey = `hashtextextended('workshop_restore:' || %s, 0)`

// workshopTakeoverDeferredSQL is the condition that a job of the types in
// jobTypes or a marked restore keeps the account from switching. owner is
// the SQL expression of its ID as text.
func workshopTakeoverDeferredSQL(owner, jobTypes string) string {
	return `(EXISTS(SELECT FROM background_jobs j WHERE j.user_id=` + owner + ` AND j.status='running' AND j.job_type=ANY(` + jobTypes + `))
   OR ` + fmt.Sprintf(workshopRestoreMarkKey, owner) + ` IN (` + dbutil.HeldSessionLockKeysSQL + `))`
}

// ErrWorkshopRestoreRunning reports that another restore of the account
// holds the restore mark.
var ErrWorkshopRestoreRunning = errors.New("another restore of this account is running")

// HoldWorkshopRestore marks a restore of userID that runs without a
// data_import job row, so that no automatic takeover switches the account
// while the restore writes it. The mark lives on a dedicated connection
// until release is called. A second mark for the same account fails with
// ErrWorkshopRestoreRunning.
func (db *DB) HoldWorkshopRestore(ctx context.Context, userID string) (release func(), err error) {
	if _, err := uuid.Parse(userID); err != nil {
		return nil, ErrWorkshopTarget
	}
	// The server computes the key, so the mark and the statements that look
	// for it share one definition.
	name := "workshop restore of user " + userID
	key, err := dbutil.ServerAdvisoryLockKey(ctx, db.Pool, name, fmt.Sprintf(workshopRestoreMarkKey, "$1::uuid::text"), userID)
	if err != nil {
		return nil, fmt.Errorf("mark workshop restore: %w", err)
	}
	release, held, err := db.TryAcquireSessionAdvisoryLock(ctx, key, name)
	if err != nil {
		return nil, fmt.Errorf("mark workshop restore: %w", err)
	}
	if !held {
		return nil, fmt.Errorf("mark workshop restore: %w", ErrWorkshopRestoreRunning)
	}
	return release, nil
}

// workshopTakeoverRecentZones is the number of latest activities whose
// time zones decide the workshop zone.
const workshopTakeoverRecentZones = 50

var workshopTakeoverNamespace = uuid.MustParse("0d7f6c52-3b1e-4f43-9a0e-6c2f8d5b7a14")

// WorkshopTakeoverRequestID is the fixed request ID of an account's
// automatic takeover.
func WorkshopTakeoverRequestID(userID string) string {
	return uuid.NewSHA1(workshopTakeoverNamespace, []byte(userID)).String()
}

// WorkshopTakeoverOptions configure RunWorkshopTakeover.
type WorkshopTakeoverOptions struct {
	// Enabled is checked before the evaluation and again right before the
	// commit; nil means enabled.
	Enabled func() bool
	// beforeCommit runs between evaluation and commit (tests only).
	beforeCommit func()
}

// WorkshopTakeoverResult describes one attempt. Outcome is set when an
// outcome was stored; Skipped names why nothing was stored.
type WorkshopTakeoverResult struct {
	Outcome string `json:"outcome,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}

type workshopTakeoverPlan struct {
	request    WorkshopRequest
	revision   string
	zone       string
	zoneSource string
	active     bool
	blocking   []string
	// blockingItems names the gear or part of each blocking issue.
	blockingItems []workshopTakeoverItem
}

// workshopTakeoverItem is stored in workshop_takeover_checks.details:
// the gear or part that holds the takeover back, with the cause.
type workshopTakeoverItem struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Code   string `json:"code"`
	Metric string `json:"metric,omitempty"`
}

// workshopTakeoverItemLimit bounds the named items per outcome; the codes
// still cover every cause.
const workshopTakeoverItemLimit = 20

// workshopTakeoverSkip aborts a commit whose account must not switch now.
type workshopTakeoverSkip struct{ reason string }

func (s *workshopTakeoverSkip) Error() string { return "workshop takeover skipped: " + s.reason }

// RunWorkshopTakeover attempts the automatic takeover of one account. It
// returns an error only for a failed attempt, after storing it with its
// retry time where possible, or when ctx ended.
func (db *DB) RunWorkshopTakeover(ctx context.Context, userID string, o WorkshopTakeoverOptions) (WorkshopTakeoverResult, error) {
	enabled := func() bool { return o.Enabled == nil || o.Enabled() }
	if _, err := uuid.Parse(userID); err != nil {
		return WorkshopTakeoverResult{}, ErrWorkshopTarget
	}
	if !enabled() {
		return WorkshopTakeoverResult{Skipped: WorkshopTakeoverDisabled}, nil
	}
	reason, err := workshopTakeoverBlockers(ctx, db.Pool, userID)
	if err != nil {
		return db.failWorkshopTakeover(ctx, userID, "", err)
	}
	if reason != "" {
		return db.skipWorkshopTakeover(ctx, userID, reason)
	}
	plan, err := db.planWorkshopTakeover(ctx, userID)
	if reconcile, ok := errors.AsType[*workshop.LegacyReconcileError](err); ok {
		details := map[string]any{}
		if reconcile.Metric != "" {
			details["metric"] = reconcile.Metric
		}
		if reconcile.Target.ID != "" {
			details["items"] = []workshopTakeoverItem{{Kind: reconcile.Target.Kind, ID: reconcile.Target.ID, Code: reconcile.Code, Metric: string(reconcile.Metric)}}
		}
		check := workshopTakeoverCheck{outcome: WorkshopTakeoverUnbalanced, reason: reconcile.Code, details: details, revision: plan.revision, zone: plan.zone, zoneSource: plan.zoneSource}
		return db.storeWorkshopTakeover(ctx, userID, check)
	}
	if err != nil {
		return db.failWorkshopTakeover(ctx, userID, plan.revision, err)
	}
	if plan.active {
		return db.skipWorkshopTakeover(ctx, userID, WorkshopTakeoverActive)
	}
	if len(plan.blocking) > 0 {
		check := workshopTakeoverCheck{outcome: WorkshopTakeoverBlocked, reason: "blocking_issue", details: map[string]any{"codes": plan.blocking, "items": plan.blockingItems}, revision: plan.revision, zone: plan.zone, zoneSource: plan.zoneSource}
		return db.storeWorkshopTakeover(ctx, userID, check)
	}
	if o.beforeCommit != nil {
		o.beforeCommit()
	}
	if !enabled() {
		return WorkshopTakeoverResult{Skipped: WorkshopTakeoverDisabled}, nil
	}
	_, err = db.commitWorkshop(ctx, userID, plan.request, workshopCommit{
		tryLock: true,
		prepare: func(ctx context.Context, tx pgx.Tx) error {
			reason, err := workshopTakeoverBlockers(ctx, tx, userID)
			if err == nil && reason != "" {
				err = &workshopTakeoverSkip{reason}
			}
			return err
		},
		record: func(ctx context.Context, tx pgx.Tx, preview WorkshopPreview, revision string) error {
			return recordWorkshopTakeoverActivation(ctx, tx, userID, plan, preview, revision)
		},
	})
	var skip *workshopTakeoverSkip
	switch {
	case err == nil:
		return WorkshopTakeoverResult{Outcome: WorkshopTakeoverActivated}, nil
	case errors.As(err, &skip):
		return db.skipWorkshopTakeover(ctx, userID, skip.reason)
	case errors.Is(err, ErrWorkshopBusy):
		return db.skipWorkshopTakeover(ctx, userID, WorkshopTakeoverBusy)
	case errors.Is(err, ErrWorkshopStale):
		return db.skipWorkshopTakeover(ctx, userID, WorkshopTakeoverChanged)
	default:
		return db.failWorkshopTakeover(ctx, userID, plan.revision, err)
	}
}

// StartNewWorkshop switches an account that never held any equipment at
// once, so new accounts need not wait for the sweep. It reports whether
// the account uses the workshop now. Every other account, and an attempt
// that has to wait, is left to the background job.
func (db *DB) StartNewWorkshop(ctx context.Context, userID string, o WorkshopTakeoverOptions) (bool, error) {
	var due bool
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_takeover_checks c
 WHERE c.user_id=$1 AND c.outcome='pending' AND (c.skipped_until IS NULL OR c.skipped_until<=now()))
 AND NOT EXISTS(SELECT FROM gear WHERE user_id=$1)
 AND NOT EXISTS(SELECT FROM gear_components WHERE user_id=$1)`, userID).Scan(&due)
	})
	if err != nil || !due {
		return false, err
	}
	result, err := db.RunWorkshopTakeover(ctx, userID, o)
	return result.Outcome == WorkshopTakeoverActivated || result.Skipped == WorkshopTakeoverActive, err
}

// workshopTakeoverBlockers names the reason not to switch the account now,
// or "" when nothing stands in the way. An account without any data
// switches as well; a later archive restore resets that empty switch (see
// PrepareWorkshopRestore).
func workshopTakeoverBlockers(ctx context.Context, q Querier, userID string) (string, error) {
	var exists, deleted, active, deferred bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM users WHERE id=$1),
        EXISTS(SELECT FROM users WHERE id=$1 AND deleted_at IS NOT NULL),
        `+workshopActiveSQL("$1")+`,
        `+workshopTakeoverDeferredSQL("$1::uuid::text", "$2"),
		userID, workshopTakeoverDeferringJobs).Scan(&exists, &deleted, &active, &deferred)
	switch {
	case err != nil:
		return "", err
	case !exists || deleted || deferred:
		return WorkshopTakeoverDeferred, nil
	case active:
		return WorkshopTakeoverActive, nil
	}
	return "", nil
}

// planWorkshopTakeover evaluates the takeover in a read-only snapshot and
// returns the request a commit must reproduce. The time zone is derived in
// the same snapshot.
func (db *DB) planWorkshopTakeover(ctx context.Context, userID string) (workshopTakeoverPlan, error) {
	var plan workshopTakeoverPlan
	err := db.withWorkshopPreview(ctx, userID, func(tx pgx.Tx, s *workshopSnapshot) error {
		plan.revision = s.revision
		if plan.active = s.takeover != nil; plan.active {
			return nil
		}
		return plan.evaluate(ctx, tx, s)
	})
	return plan, err
}

func (plan *workshopTakeoverPlan) evaluate(ctx context.Context, tx pgx.Tx, s *workshopSnapshot) error {
	recent, profile, err := loadWorkshopZoneHints(ctx, tx, s.owner)
	if err != nil {
		return err
	}
	// The older records are read in the zone, so the database has to know it.
	unknown, err := unknownTimeZones(append(slices.Clone(recent), profile), func(zone string) error { return CheckTimeZone(ctx, tx, zone) })
	if err != nil {
		return err
	}
	recent = slices.DeleteFunc(recent, func(zone string) bool { return unknown[zone] != nil })
	if unknown[profile] != nil {
		profile = ""
	}
	plan.zone, plan.zoneSource = workshop.DeriveZone(recent, profile)
	data, err := json.Marshal(map[string]string{"zone": plan.zone})
	if err != nil {
		return err
	}
	r := WorkshopRequest{RequestID: WorkshopTakeoverRequestID(s.owner), Revision: s.revision, Changes: []WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC().Truncate(time.Microsecond), Target: WorkshopRef{Kind: "account"}, Data: data},
	}}
	hash, err := r.hash(s.owner)
	if err != nil {
		return err
	}
	preview, _, err := s.planRequest(ctx, tx, r, hash)
	if err != nil {
		return err
	}
	r.Digest = preview.Digest
	plan.request = r
	for _, issue := range preview.blocking() {
		if !slices.Contains(plan.blocking, issue.Code) {
			plan.blocking = append(plan.blocking, issue.Code)
		}
		item := workshopTakeoverItem{Kind: issue.Target.Kind, ID: issue.Target.ID, Code: issue.Code}
		if item.ID != "" && (item.Kind == workshop.GearTarget || item.Kind == workshop.PartTarget) &&
			len(plan.blockingItems) < workshopTakeoverItemLimit && !slices.Contains(plan.blockingItems, item) {
			plan.blockingItems = append(plan.blockingItems, item)
		}
	}
	slices.Sort(plan.blocking)
	return nil
}

// loadWorkshopZoneHints returns the zones of the latest activities, newest
// first, and the profile zone. Duplicate recordings of a group count once.
func loadWorkshopZoneHints(ctx context.Context, q Querier, userID string) ([]string, string, error) {
	var recent []string
	var profile string
	err := q.QueryRow(ctx, `SELECT coalesce((SELECT array_agg(timezone ORDER BY started_at DESC, id) FROM (
   SELECT timezone, started_at, id FROM activities
   WHERE user_id=$1 AND timezone IS NOT NULL AND NOT is_group_secondary
   ORDER BY started_at DESC, id LIMIT $2) recent), '{}'),
 coalesce((SELECT timezone FROM users WHERE id=$1), '')`, userID, workshopTakeoverRecentZones).Scan(&recent, &profile)
	return recent, profile, err
}

type workshopTakeoverCheck struct {
	outcome, reason  string
	details          map[string]any
	revision         string
	zone, zoneSource string
	lastError        string
}

func (db *DB) failWorkshopTakeover(ctx context.Context, userID, revision string, cause error) (WorkshopTakeoverResult, error) {
	if ctx.Err() != nil {
		return WorkshopTakeoverResult{}, ctx.Err()
	}
	result, err := db.storeWorkshopTakeover(ctx, userID, failedWorkshopTakeover(revision, cause, IsTransientDBError(cause) || IsWorkshopBusy(cause)))
	if err != nil {
		return result, fmt.Errorf("%w (storing the outcome failed: %v)", cause, err)
	}
	return result, cause
}

// RecordWorkshopTakeoverFailure stores a failed attempt that ended outside
// RunWorkshopTakeover. The end of the process can have any cause, so it is
// retried; a panic of the evaluation itself would only repeat.
func (db *DB) RecordWorkshopTakeoverFailure(ctx context.Context, userID string, cause error) error {
	_, err := db.storeWorkshopTakeover(ctx, userID, failedWorkshopTakeover("", cause, !errors.Is(cause, ErrLeaseItemPanicked)))
	return err
}

func failedWorkshopTakeover(revision string, cause error, transient bool) workshopTakeoverCheck {
	c := workshopTakeoverCheck{outcome: WorkshopTakeoverFailed, reason: WorkshopTakeoverPermanent, revision: revision, lastError: workshopTakeoverErrorText(cause)}
	if transient {
		c.outcome, c.reason = WorkshopTakeoverError, "error"
	}
	return c
}

func workshopTakeoverErrorText(cause error) string {
	msg := cause.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	return msg
}

// skipWorkshopTakeover returns an attempt that stopped without an outcome
// and records it, so the sweep does not pick the account again at once:
// it waits 1, 2, 4 … minutes, at most an hour, and the stored outcome
// stays. An account that has switched meanwhile leaves the sweep instead.
//
// While another transaction holds the workshop lock exclusively, nothing is
// recorded: it may be a switch that writes the same row in its serializable
// transaction, and each concurrent write would cost it one of its few
// attempts. The next sweep then looks at the account again.
func (db *DB) skipWorkshopTakeover(ctx context.Context, userID, reason string) (WorkshopTakeoverResult, error) {
	result := WorkshopTakeoverResult{Skipped: reason}
	if reason == WorkshopTakeoverDisabled {
		return result, nil
	}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if reason == WorkshopTakeoverActive {
			// A restore may have reset an empty switch in the meantime. The
			// sweep only finds the account again through its row.
			_, err := tx.Exec(ctx, `DELETE FROM workshop_takeover_checks WHERE user_id=$1 AND outcome<>'activated' AND `+workshopActiveSQL("$1"), userID)
			return err
		}
		if free, err := tryShareWorkshop(ctx, tx, userID); err != nil || !free {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO workshop_takeover_checks AS c (user_id,outcome,skips,skipped_until)
 SELECT id,'pending',1,now()+interval '1 minute' FROM users WHERE id=$1
 ON CONFLICT (user_id) DO UPDATE SET skips=c.skips+1,
   skipped_until=now()+least(interval '1 minute'*power(2,least(c.skips,6)),interval '1 hour')
 WHERE c.outcome<>'activated'`, userID)
		return err
	})
	if err != nil {
		return result, fmt.Errorf("record skipped workshop takeover: %w", err)
	}
	return result, nil
}

// storeWorkshopTakeover records an outcome other than the switch itself.
// It never replaces a stored switch, nor an outcome of a newer revision.
// An error is retried after 1, 5, 25 … minutes; the last of
// workshopTakeoverAttempts ends as failed. The administrators learn of the
// first failure in the same transaction.
func (db *DB) storeWorkshopTakeover(ctx context.Context, userID string, c workshopTakeoverCheck) (WorkshopTakeoverResult, error) {
	result := WorkshopTakeoverResult{Outcome: c.outcome, Reason: c.reason}
	if c.details == nil {
		c.details = map[string]any{}
	}
	if c.outcome == WorkshopTakeoverError || c.outcome == WorkshopTakeoverFailed {
		c.details["build"] = workshopTakeoverBuild()
	}
	details, err := json.Marshal(c.details)
	if err != nil {
		return result, err
	}
	err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		// Only an account row counts changes, which start the next evaluation.
		if err := ensureWorkshopAccount(ctx, tx, userID); err != nil {
			return err
		}
		// attempts counts the failures in a row and is 0 in any other outcome.
		err := tx.QueryRow(ctx, `INSERT INTO workshop_takeover_checks AS c
 (user_id,outcome,reason,details,checked_revision,zone,zone_source,attempts,next_attempt_at,last_error)
 VALUES($1,$2,$3,$4,coalesce(NULLIF($5,'')::bigint,(SELECT revision FROM workshop_accounts WHERE user_id=$1)),$6,$7,
        CASE WHEN $2 IN ('error','failed') THEN 1 ELSE 0 END,
        CASE WHEN $2='error' THEN now() + interval '1 minute' END,
        NULLIF($8,''))
 ON CONFLICT (user_id) DO UPDATE SET
   outcome=CASE WHEN excluded.outcome='error' AND c.outcome='error' AND c.attempts+1>=$9 THEN 'failed' ELSE excluded.outcome END,
   reason=CASE WHEN excluded.outcome='error' AND c.outcome='error' AND c.attempts+1>=$9 THEN $10 ELSE excluded.reason END,
   details=excluded.details, checked_revision=excluded.checked_revision, checked_at=now(),
   zone=excluded.zone, zone_source=excluded.zone_source, reconciliation=NULL,
   attempts=CASE WHEN c.outcome='error' AND excluded.attempts>0 THEN c.attempts+1 ELSE excluded.attempts END,
   next_attempt_at=CASE WHEN excluded.outcome='error' AND c.outcome<>'error' THEN excluded.next_attempt_at
     WHEN excluded.outcome='error' AND c.attempts+1<$9 THEN now() + interval '1 minute' * power(5, c.attempts) END,
   last_error=excluded.last_error, skips=0, skipped_until=NULL
 WHERE c.outcome<>'activated'
   AND (c.checked_revision IS NULL OR excluded.checked_revision>=c.checked_revision)
 RETURNING outcome, reason`,
			userID, c.outcome, c.reason, details, c.revision, c.zone, c.zoneSource, c.lastError,
			workshopTakeoverAttempts, WorkshopTakeoverExhausted).Scan(&result.Outcome, &result.Reason)
		if errors.Is(err, pgx.ErrNoRows) {
			// A switch or a newer outcome stays.
			return nil
		}
		if err != nil || result.Outcome != WorkshopTakeoverFailed {
			return err
		}
		return notifyWorkshopTakeoverFailure(ctx, tx, userID)
	})
	return result, err
}

// workshopTakeoverBuild identifies the running server. A failed account is
// evaluated again by another build, which may have solved the cause.
func workshopTakeoverBuild() string { return buildinfo.Snapshot().GitCommit }

// notifyWorkshopTakeoverFailure tells the administrators once that accounts
// could not be switched. One cause usually affects several accounts, so
// nothing follows until the reported failure is resolved; the server log
// names every account.
func notifyWorkshopTakeoverFailure(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('workshop_takeover_failure', 0))`); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE workshop_takeover_checks SET admin_notified_at=now() WHERE user_id=$1
 AND NOT EXISTS(SELECT FROM workshop_takeover_checks WHERE admin_notified_at IS NOT NULL AND outcome IN ('error','failed'))`, userID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = NotifyAdminsKeyed(ctx, tx, "gear", "Workshop history could not be set up",
		"At least one account keeps its previous equipment data. The server log names the cause.", "notifications.workshopTakeoverFailed", nil)
	return err
}

// takeoverCheckClearedSQL forgets the earlier attempts of an account when its
// check gets an outcome that does not depend on them.
const takeoverCheckClearedSQL = `reason='', details='{}', checked_at=now(),
   attempts=0, next_attempt_at=NULL, last_error=NULL, skips=0, skipped_until=NULL`

// recordWorkshopTakeoverActivation stores the switch with the
// reconciliation shown afterwards, inside the committing transaction.
func recordWorkshopTakeoverActivation(ctx context.Context, tx pgx.Tx, userID string, plan workshopTakeoverPlan, preview WorkshopPreview, revision string) error {
	if preview.Legacy == nil {
		return fmt.Errorf("takeover without reconciliation")
	}
	report := preview.Legacy
	fills, err := report.FillSummary()
	if err != nil {
		return err
	}
	reconciliation, err := json.Marshal(map[string]any{
		"at": report.At, "before": report.Before, "after": report.After,
		"readings": report.Reconciliation, "conflicts": len(report.Conflicts),
		"costs": summarizeLegacyCostDefaults(report.CostDefaults), "templates": len(report.Templates),
		"explanations": report.Explanations(), "fills": fills, "positions": report.Positions,
	})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO workshop_takeover_checks AS c
 (user_id,outcome,reason,details,checked_revision,zone,zone_source,reconciliation)
 VALUES($1,'activated','','{}',$2::bigint,$3,$4,$5)
 ON CONFLICT (user_id) DO UPDATE SET
   outcome='activated', checked_revision=excluded.checked_revision, zone=excluded.zone,
   zone_source=excluded.zone_source, reconciliation=excluded.reconciliation, `+takeoverCheckClearedSQL,
		userID, revision, plan.zone, plan.zoneSource, reconciliation)
	return err
}

// InsertWorkshopTakeoverJob inserts the user's workshop_takeover lease job.
// See insertUserLeaseJob for when the job is skipped.
func (db *DB) InsertWorkshopTakeoverJob(ctx context.Context, userID string) (bool, error) {
	_, started, err := db.insertUserLeaseJob(ctx, userID, JobTypeWorkshopTakeover)
	return started, err
}

// EnsureWorkshopTakeoverJobs starts a takeover job for at most limit
// accounts that still use the legacy data and are due: never evaluated,
// evaluated at an older revision, with an error whose retry time has
// passed, or failed under another build of the server. An attempt that
// stopped without an outcome waits for its skipped_until, if it recorded
// one (see skipWorkshopTakeover). Accounts with a deferring job or a held
// restore mark are left out. Every account that has not switched keeps a
// check row, so the sweep reads only those rows, not every account. It
// returns the number of started jobs; concurrent sweeps of several processes
// are safe.
func (db *DB) EnsureWorkshopTakeoverJobs(ctx context.Context, limit int) (int, error) {
	due := `SELECT c.user_id::text FROM workshop_takeover_checks c
 JOIN users u ON u.id=c.user_id
 LEFT JOIN workshop_accounts a ON a.user_id=c.user_id
 WHERE c.outcome<>'activated'
   AND u.deleted_at IS NULL
   AND NOT ` + workshopActiveSQL("c.user_id") + `
   AND (c.skipped_until IS NULL OR c.skipped_until<=now())
   AND (c.outcome='pending'
        OR (c.outcome='error' AND c.next_attempt_at<=now())
        OR (c.outcome<>'error' AND c.checked_revision IS DISTINCT FROM coalesce(a.revision,0))
        OR (c.outcome='failed' AND c.details->>'build' IS DISTINCT FROM $2))
   AND NOT ` + workshopTakeoverDeferredSQL("c.user_id::text", "$1")
	types := append([]string{JobTypeWorkshopTakeover}, workshopTakeoverDeferringJobs...)
	build := workshopTakeoverBuild()
	rows, err := db.Pool.Query(dbaccount.System(ctx, dbaccount.Jobs), due+`
 ORDER BY coalesce(c.skipped_until, c.checked_at), c.user_id LIMIT $3`, types, build, limit)
	if err != nil {
		return 0, fmt.Errorf("accounts due for a workshop takeover: %w", err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	return db.RunUserWork(ctx, users, func(account context.Context, id string) (bool, error) {
		var ready bool
		if err := db.Pool.QueryRow(account, "SELECT EXISTS ("+due+" AND c.user_id=$3)", types, build, id).Scan(&ready); err != nil || !ready {
			return false, err
		}
		return db.InsertWorkshopTakeoverJob(account, id)
	})
}
