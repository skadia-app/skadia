package database

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// recordingGroupRefreshTimeout bounds one detached post-commit refresh.
const recordingGroupRefreshTimeout = 10 * time.Minute

// recordingGroupRefreshTargets lists the stored state that must be refreshed
// after activities.is_group_secondary changed for some activities of a user.
// Gear totals (gear, components, chain-rotation members) are persisted with
// group secondaries excluded, so every flag flip leaves them stale until they
// are recomputed. Heatmap rows are only restored for activities that stopped
// being secondaries: an earlier rebuild may have deleted them.
type recordingGroupRefreshTargets struct {
	userID string
	// gearIDs are the owner's gear assigned to any changed activity.
	gearIDs []string
	// heatmapActivityIDs are the GPS activities that stopped being group
	// secondaries and lack heatmap rows; their rows are restored.
	heatmapActivityIDs []string
}

// loadRecordingGroupRefreshTargets collects the owner's gear assigned to any
// activity in changedIDs (flag flipped in either direction) and the GPS
// activities in restoredIDs (flag went from secondary to not secondary). It
// reads only activities and gear assignments, so callers may run it after a
// cascade removed the membership rows they derived the IDs from.
//
// Activities that become secondaries keep their heatmap rows: all recordings
// of a group may be drawn on the heatmap, and counting each group once in
// frequency views is tracked in #181.
func loadRecordingGroupRefreshTargets(ctx context.Context, q Querier, userID string, changedIDs, restoredIDs []string) (recordingGroupRefreshTargets, error) {
	targets := recordingGroupRefreshTargets{userID: userID}
	if len(changedIDs) == 0 {
		return targets, nil
	}
	activityIDs := changedIDs

	gearRows, err := q.Query(ctx, `
		SELECT DISTINCT aga.gear_id::text
		  FROM activity_gear_assignments aga
		  JOIN activities a ON a.id = aga.activity_id AND a.user_id = aga.user_id
		  JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
		 WHERE aga.activity_id = ANY($1::uuid[])
		   AND aga.user_id = $2
		 ORDER BY 1`, activityIDs, userID)
	if err != nil {
		return targets, fmt.Errorf("load recording group gear: %w", err)
	}
	for gearRows.Next() {
		var id string
		if err := gearRows.Scan(&id); err != nil {
			gearRows.Close()
			return targets, fmt.Errorf("scan recording group gear: %w", err)
		}
		targets.gearIDs = append(targets.gearIDs, id)
	}
	gearRows.Close()
	if err := gearRows.Err(); err != nil {
		return targets, fmt.Errorf("iterate recording group gear: %w", err)
	}

	actRows, err := q.Query(ctx, `
		SELECT id::text
		  FROM activities
		 WHERE id = ANY($1::uuid[])
		   AND user_id = $2
		   AND has_gps
		   AND NOT is_group_secondary
		   AND (NOT EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = activities.id)
		        OR NOT EXISTS (SELECT 1 FROM heatmap_points h WHERE h.activity_id = activities.id))
		 ORDER BY 1`, restoredIDs, userID)
	if err != nil {
		return targets, fmt.Errorf("load recording group gps activities: %w", err)
	}
	for actRows.Next() {
		var id string
		if err := actRows.Scan(&id); err != nil {
			actRows.Close()
			return targets, fmt.Errorf("scan recording group gps activity: %w", err)
		}
		targets.heatmapActivityIDs = append(targets.heatmapActivityIDs, id)
	}
	actRows.Close()
	if err := actRows.Err(); err != nil {
		return targets, fmt.Errorf("iterate recording group gps activities: %w", err)
	}
	return targets, nil
}

// refreshRecordingGroupGearOn recomputes gear, component and chain-rotation
// usage totals for the targets on q. Callers run it inside the transaction
// that changed is_group_secondary so the totals commit atomically with the
// flag change.
func (db *DB) refreshRecordingGroupGearOn(ctx context.Context, q Querier, targets recordingGroupRefreshTargets) error {
	for _, gearID := range targets.gearIDs {
		if err := db.refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx, q, gearID); err != nil {
			return fmt.Errorf("refresh recording group gear usage: %w", err)
		}
	}
	return nil
}

// runRecordingGroupRefreshDetached runs fn after commit in a goroutine
// tracked by the shutdown supervisor, with its own bounded context. A client
// disconnect or a finished background job therefore cannot cancel a refresh
// half-way, for example between removing and rebuilding heatmap rows.
func runRecordingGroupRefreshDetached(userID string, fn func(ctx context.Context)) {
	shutdown.Go("recording-group-refresh:"+userID+":"+uuid.NewString(), func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(bgCtx, recordingGroupRefreshTimeout)
		defer cancel()
		fn(ctx)
	})
}

// scheduleRecordingGroupRefreshTail runs the post-commit steps that cannot
// share the mutation transaction (gear usage rule evaluation and the heatmap
// restore) detached from the caller's context.
func (db *DB) scheduleRecordingGroupRefreshTail(targets recordingGroupRefreshTargets) {
	if len(targets.gearIDs) == 0 && len(targets.heatmapActivityIDs) == 0 {
		return
	}
	runRecordingGroupRefreshDetached(targets.userID, func(ctx context.Context) {
		db.completeRecordingGroupRefresh(ctx, targets)
	})
}

// completeRecordingGroupRefresh evaluates gear usage rules and restores
// missing heatmap rows for the targets. Failures are logged and do not undo
// the committed group change. The terra incognita cache is derived from
// heatmap_lines only, so it is invalidated only when rows were restored.
func (db *DB) completeRecordingGroupRefresh(ctx context.Context, targets recordingGroupRefreshTargets) {
	if len(targets.gearIDs) > 0 {
		if err := db.EvaluateGearUsageRulesForGear(ctx, targets.gearIDs); err != nil {
			slog.Warn("recording group refresh: evaluate gear usage rules", "user_id", targets.userID, "error", err)
		}
	}
	restoredAny := false
	for _, activityID := range targets.heatmapActivityIDs {
		restored, err := db.RestoreHeatmapDataIfMissing(ctx, activityID)
		if err != nil {
			slog.Warn("recording group refresh: restore heatmap", "user_id", targets.userID, "activity_id", activityID, "error", err)
			continue
		}
		restoredAny = restoredAny || restored
	}
	if restoredAny {
		db.InvalidateTerraIncognitaCache(ctx, targets.userID)
	}
}

// RecordingGroupFlagSnapshot records is_group_secondary for a user's
// activities before a group mutation. RefreshRecordingGroupFlagChanges compares
// it with the state after commit, which also covers flags that the deferred
// membership trigger only settles at commit time.
type RecordingGroupFlagSnapshot struct {
	userID string
	flags  map[string]bool
}

// SnapshotRecordingGroupFlags captures is_group_secondary for the owner's
// activityIDs plus every current member of the groups those activities belong
// to, plus every member of groupIDs. Pass the mutation's transaction as q so
// the snapshot sees the state the mutation starts from.
func SnapshotRecordingGroupFlags(ctx context.Context, q Querier, userID string, groupIDs, activityIDs []string) (RecordingGroupFlagSnapshot, error) {
	snap := RecordingGroupFlagSnapshot{userID: userID, flags: map[string]bool{}}
	if len(groupIDs) == 0 && len(activityIDs) == 0 {
		return snap, nil
	}
	rows, err := q.Query(ctx, `
		WITH touched_groups AS (
			SELECT unnest($2::uuid[]) AS group_id
			UNION
			SELECT rgm.group_id
			  FROM recording_group_members rgm
			 WHERE rgm.activity_id = ANY($3::uuid[])
		), ids AS (
			SELECT rgm.activity_id AS id
			  FROM recording_group_members rgm
			  JOIN touched_groups tg ON tg.group_id = rgm.group_id
			UNION
			SELECT unnest($3::uuid[])
		)
		SELECT a.id::text, a.is_group_secondary
		  FROM activities a
		  JOIN ids ON ids.id = a.id
		 WHERE a.user_id = $1`, userID, groupIDs, activityIDs)
	if err != nil {
		return snap, fmt.Errorf("snapshot recording group flags: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var secondary bool
		if err := rows.Scan(&id, &secondary); err != nil {
			return snap, fmt.Errorf("scan recording group flag: %w", err)
		}
		snap.flags[id] = secondary
	}
	if err := rows.Err(); err != nil {
		return snap, fmt.Errorf("iterate recording group flags: %w", err)
	}
	return snap, nil
}

// RefreshRecordingGroupFlagChanges runs after the mutation committed. It
// re-reads the flags of the snapshot's activities, and for every activity whose
// flag changed recomputes the owner's gear totals and re-evaluates gear usage
// rules. Heatmap rows are restored only for activities that stopped being
// group secondaries; new secondaries keep theirs (see #181). Activities
// deleted in the meantime are skipped. Gear refresh errors are returned; rule
// and heatmap failures are logged. It runs synchronously in ctx; request paths
// use ScheduleRecordingGroupFlagRefresh instead.
func (db *DB) RefreshRecordingGroupFlagChanges(ctx context.Context, before RecordingGroupFlagSnapshot) error {
	if len(before.flags) == 0 {
		return nil
	}
	ids := make([]string, 0, len(before.flags))
	for id := range before.flags {
		ids = append(ids, id)
	}
	after, err := SnapshotRecordingGroupFlags(ctx, db.Pool, before.userID, nil, ids)
	if err != nil {
		return err
	}
	changed, restored := diffRecordingGroupFlags(before.flags, after.flags)
	if len(changed) == 0 {
		return nil
	}
	targets, err := loadRecordingGroupRefreshTargets(ctx, db.Pool, before.userID, changed, restored)
	if err != nil {
		return err
	}
	if err := db.refreshRecordingGroupGearOn(ctx, db.Pool, targets); err != nil {
		return err
	}
	db.completeRecordingGroupRefresh(ctx, targets)
	return nil
}

// ScheduleRecordingGroupFlagRefresh runs RefreshRecordingGroupFlagChanges
// after commit, detached from the caller's context. logAttrs are added to the
// warning logged on failure.
func (db *DB) ScheduleRecordingGroupFlagRefresh(before RecordingGroupFlagSnapshot, logAttrs ...any) {
	if len(before.flags) == 0 {
		return
	}
	runRecordingGroupRefreshDetached(before.userID, func(ctx context.Context) {
		if err := db.RefreshRecordingGroupFlagChanges(ctx, before); err != nil {
			attrs := append([]any{"user_id", before.userID, "error", err}, logAttrs...)
			slog.Warn("recording group refresh failed", attrs...)
		}
	})
}

// snapshotRecordingGroupFlagsBestEffort takes the snapshot inside tx behind a
// savepoint. A failed snapshot is logged and yields an empty snapshot, so the
// caller's mutation still proceeds; only the follow-up refresh is skipped.
func snapshotRecordingGroupFlagsBestEffort(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) RecordingGroupFlagSnapshot {
	empty := RecordingGroupFlagSnapshot{userID: userID}
	if _, err := tx.Exec(ctx, "SAVEPOINT sp_group_flag_snapshot"); err != nil {
		slog.Warn("recording group snapshot: savepoint", "user_id", userID, "activity_ids", activityIDs, "error", err)
		return empty
	}
	snap, err := SnapshotRecordingGroupFlags(ctx, tx, userID, nil, activityIDs)
	if err != nil {
		slog.Warn("recording group snapshot failed; group refresh skipped", "user_id", userID, "activity_ids", activityIDs, "error", err)
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_group_flag_snapshot"); rbErr != nil {
			slog.Warn("recording group snapshot: rollback savepoint", "user_id", userID, "error", rbErr)
		}
		return empty
	}
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT sp_group_flag_snapshot"); err != nil {
		slog.Warn("recording group snapshot: release savepoint", "user_id", userID, "error", err)
	}
	return snap
}

// diffRecordingGroupFlags returns the activities whose is_group_secondary flag
// differs between before and after, and the subset that went from secondary to
// not secondary. Activities missing from after (deleted) are skipped.
func diffRecordingGroupFlags(before, after map[string]bool) (changed, restored []string) {
	for id, wasSecondary := range before {
		isSecondary, ok := after[id]
		if !ok || isSecondary == wasSecondary {
			continue
		}
		changed = append(changed, id)
		if wasSecondary {
			restored = append(restored, id)
		}
	}
	return changed, restored
}
