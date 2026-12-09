package database

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// SetValueTotalsChangedHook installs the function called after the commit of
// every background re-check (the value_check job, the detached re-apply)
// that changed the governed totals of an activity (nil removes it). It lets
// the caller refresh what lives outside the database, such as the .meta
// companion file. Dry runs never call it.
func (db *DB) SetValueTotalsChangedHook(fn func(ctx context.Context, userID, activityID string)) {
	if fn == nil {
		db.valueTotalsChanged.Store(nil)
		return
	}
	db.valueTotalsChanged.Store(&fn)
}

// notifyValueTotalsChanged calls the hook when the change altered governed
// totals.
func (db *DB) notifyValueTotalsChanged(ctx context.Context, ch TotalsChange) {
	if !ch.EffectiveChanged {
		return
	}
	if fn := db.valueTotalsChanged.Load(); fn != nil {
		(*fn)(ctx, ch.UserID, ch.ActivityID)
	}
}

// valueReapplyTimeout bounds one detached batch of re-evaluations.
const valueReapplyTimeout = 10 * time.Minute

// valueRecheckInlineMax is the largest set of activities re-checked by one
// detached, non-resumable batch. A re-check reads the streams of the
// activity, so a batch of this size stays well inside valueReapplyTimeout;
// larger sets go through the resumable value_check job, which survives a
// restart and reports progress.
const valueRecheckInlineMax = 200

// ReapplyActivityTotals re-evaluates the governed totals of the activities
// after one of their check inputs changed (lifts, sport/indoor flags, group
// membership, a deleted group sibling). It passes no file values, so the
// stored ones are re-checked. Activities that no longer exist are skipped;
// other failures are logged and do not stop the batch. It returns the number
// of activities whose effective totals changed.
func (db *DB) ReapplyActivityTotals(ctx context.Context, activityIDs []string) int {
	changed := 0
	seen := make(map[string]struct{}, len(activityIDs))
	for _, id := range activityIDs {
		if _, dup := seen[id]; dup || id == "" {
			continue
		}
		seen[id] = struct{}{}
		ch, err := db.ApplyActivityTotals(ctx, id, TotalsOptions{})
		// The transaction committed even when a follow-up step failed
		// (ch is then set), so the hook runs before the error is handled.
		db.notifyValueTotalsChanged(ctx, ch)
		if err != nil {
			slog.Warn("re-check activity totals failed", "activity_id", id, "error", err)
			continue
		}
		if ch.EffectiveChanged {
			changed++
		}
	}
	return changed
}

// ScheduleActivityTotalsReapply runs ReapplyActivityTotals after commit,
// detached from the caller's context, so a request that touches many
// activities does not wait for the checks.
func (db *DB) ScheduleActivityTotalsReapply(activityIDs []string) {
	if len(activityIDs) == 0 {
		return
	}
	ids := append([]string(nil), activityIDs...)
	shutdown.Go("value-totals-reapply:"+uuid.NewString(), func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(bgCtx, valueReapplyTimeout)
		defer cancel()
		db.ReapplyActivityTotals(ctx, ids)
	})
}

// ValueDecisionDependents returns the activities outside ids whose value
// decisions use one of ids as their group source. Call it before deleting
// ids: the delete clears source_activity_id.
func (db *DB) ValueDecisionDependents(ctx context.Context, userID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT activity_id::text
		  FROM activity_value_decisions
		 WHERE user_id = $1
		   AND source_activity_id = ANY($2::uuid[])
		   AND activity_id <> ALL($2::uuid[])`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("load value decision dependents: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan value decision dependent: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// recordingGroupMemberIDs lists the member activity IDs of a group.
func (db *DB) recordingGroupMemberIDs(ctx context.Context, q Querier, groupID string) ([]string, error) {
	rows, err := q.Query(ctx,
		`SELECT activity_id::text FROM recording_group_members WHERE group_id = $1`, groupID)
	if err != nil {
		return nil, fmt.Errorf("load recording group members: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan recording group member: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ScheduleGroupTotalsReapply re-checks the current members of a group after
// a membership change.
func (db *DB) ScheduleGroupTotalsReapply(ctx context.Context, groupID string) {
	members, err := db.recordingGroupMemberIDs(ctx, db.Pool, groupID)
	if err != nil {
		slog.Warn("re-check group totals: load members failed", "group_id", groupID, "error", err)
		return
	}
	db.ScheduleActivityTotalsReapply(members)
}

// ScheduleActivityTotalsRecheck re-checks the activities after a change
// that can affect an unbounded number of them (a device merge). Up to
// valueRecheckInlineMax activities run as a detached batch; more are handed
// to a resumable value_check job restricted to exactly these activities,
// with origin system, so it never reads as a device rule apply or a
// re-check the user started.
// The job never covers the whole account: ActivityIDs is non-empty on this
// path, because an empty list means "every activity of the user" and starts
// only on an explicit request. When a value_check job of the user is
// already running, the detached batch runs instead so no activity is lost.
func (db *DB) ScheduleActivityTotalsRecheck(ctx context.Context, userID string, activityIDs []string) {
	db.scheduleActivityTotalsRecheck(ctx, userID, activityIDs, valueRecheckInlineMax)
}

func (db *DB) scheduleActivityTotalsRecheck(ctx context.Context, userID string, activityIDs []string, inlineMax int) {
	if len(activityIDs) == 0 {
		return
	}
	if len(activityIDs) <= inlineMax {
		db.ScheduleActivityTotalsReapply(activityIDs)
		return
	}
	params, err := json.Marshal(ValueCheckJobParams{UserID: userID, Origin: ValueCheckOriginSystem, ActivityIDs: activityIDs})
	if err == nil {
		var started bool
		if _, started, err = db.InsertLeaseJob(ctx, userID, JobTypeValueCheck, params); err == nil && started {
			return
		}
	}
	if err != nil {
		slog.Warn("re-check activity totals: enqueue batch job failed, running detached", "user_id", userID, "error", err)
	}
	db.ScheduleActivityTotalsReapply(activityIDs)
}
