package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// gearOperatingTimeSQL is what activity a adds to gear hours. The duration
// of an activity includes its pauses, up to a night between two stages; gear
// does not wear then. The device timer excludes them. Recordings without a
// timer count their moving time, and their duration only if that is unknown.
const gearOperatingTimeSQL = `COALESCE(a.timer_time_s, a.moving_time_s, a.elapsed_time_s)`

// UpdateGearStatsOwnerVerified refreshes the aggregate counters on the gear row
// for gearID (total_distance_m, total_time_s, total_moving_time_s,
// total_elevation_gain_m, total_elevation_loss_m, total_activities).
//
// The caller MUST verify ownership of gearID via VerifyGearOwnership
// (or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) UpdateGearStatsOwnerVerified(ctx context.Context, gearID string) error {
	return db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID)
}

// gearAssignments holds the assignments of gear items by their id, so that a
// refresh of an item and its parts loads them once.
type gearAssignments map[string][]workshop.Assignment

func (g gearAssignments) load(ctx context.Context, q Querier, userID, gearID string) ([]workshop.Assignment, error) {
	rows, ok := g[gearID]
	if !ok {
		var err error
		if rows, err = loadWorkshopAssignments(ctx, q, userID, []string{gearID}); err != nil {
			return nil, err
		}
		g[gearID] = rows
	}
	return rows, nil
}

func (db *DB) updateGearStatsOwnerVerifiedOn(ctx context.Context, q Querier, userID, gearID string, loaded gearAssignments) error {
	rows, err := loaded.load(ctx, q, userID, gearID)
	if err != nil {
		return err
	}
	usage, err := assignedUsage(rows, gearID)
	if err != nil {
		return err
	}
	totals := counterTotals(usage.Totals)
	_, err = q.Exec(ctx, `
		UPDATE gear SET total_distance_m=$3, total_moving_time_s=$4, total_time_s=$5,
		                total_elevation_gain_m=$6, total_elevation_loss_m=$7, total_activities=$8
		 WHERE user_id=$1 AND id=$2 AND `+workshop.NotConvertedSQL,
		userID, gearID, totals.Distance, totals.Moving, totals.Elapsed, totals.Gain, totals.Loss, totals.Uses)
	if err != nil {
		return fmt.Errorf("update gear stats: %w", err)
	}
	return nil
}

// UpdateComponentUsageStatsOwnerVerified refreshes per-component usage counters
// by aggregating activity_gear_assignments that fall within the component's
// installation window. Writes both gear_components.total_* aggregates and the
// per-assignment counters on component_assignments. Boundary uses the
// assignment's installed_at/removed_at, falling back to the component's
// installed_at/removed_at if no per-assignment row exists yet.
//
// The caller MUST verify ownership of componentID (e.g. via VerifyComponentOwnership
// or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) UpdateComponentUsageStatsOwnerVerified(ctx context.Context, componentID string) error {
	return db.updateComponentUsageStatsOwnerVerifiedOn(ctx, db.Pool, componentID, gearAssignments{})
}

func (db *DB) updateComponentUsageStatsOwnerVerifiedOn(ctx context.Context, q Querier, componentID string, loaded gearAssignments) error {
	var owner string
	var gearID, assignmentID *string
	var window mountWindow
	err := q.QueryRow(ctx, `
		SELECT gc.user_id::text, gc.gear_id::text, ca.id::text,
		       `+mountWindowSQL("COALESCE(ca.installed_at, gc.installed_at)", "gc.removed_at")+`
		FROM gear_components gc
		LEFT JOIN component_assignments ca ON ca.component_id = gc.id AND ca.removed_at IS NULL
		WHERE gc.id = $1 AND NOT `+workshopActiveSQL("gc.user_id")+`
		ORDER BY ca.installed_at DESC NULLS LAST
		LIMIT 1`, componentID).Scan(append([]any{&owner, &gearID, &assignmentID}, window.scanTargets()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("update component usage stats: %w", err)
	}
	totals, err := mountedUsage(ctx, q, loaded, owner, gearID, window)
	if err != nil {
		return fmt.Errorf("update component usage stats: %w", err)
	}
	if _, err := q.Exec(ctx, `
		WITH mounted AS (
			UPDATE component_assignments
			SET distance_m=$3, moving_time_s=$4, time_s=$5, elevation_gain_m=$6, elevation_loss_m=$7, activities_count=$8
			WHERE id = $2
		)
		UPDATE gear_components
		SET total_distance_m=$3, total_moving_time_s=$4, total_time_s=$5,
		    total_elevation_gain_m=$6, total_elevation_loss_m=$7, total_activities=$8
		WHERE id = $1`, componentID, assignmentID,
		totals.Distance, totals.Moving, totals.Elapsed, totals.Gain, totals.Loss, totals.Uses); err != nil {
		return fmt.Errorf("update component usage stats: %w", err)
	}
	return nil
}

// mountWindow is the time a part was mounted; a zero side is open. A window
// that starts after or ends before every date a calendar knows is empty.
type mountWindow struct {
	from, to time.Time
	empty    bool
}

// mountWindowSQL selects a mountWindow. Stored times can be infinite.
func mountWindowSQL(from, to string) string {
	return knownTimeSQL(from) + ", " + knownTimeSQL(to) + ", COALESCE(" + from + " >= " + legacyTimeUpperSQL + ", false) OR COALESCE(" + to + " < " + legacyTimeLowerSQL + ", false)"
}

func (w *mountWindow) scanTargets() []any { return []any{&w.from, &w.to, &w.empty} }

// mountedUsage is what the gear item passed on to a part that was mounted on it
// during the window. It counts like the totals of the gear item itself.
func mountedUsage(ctx context.Context, q Querier, loaded gearAssignments, userID string, gearID *string, w mountWindow) (storedTotals, error) {
	if gearID == nil || w.empty || !w.to.IsZero() && !w.to.After(w.from) {
		return storedTotals{}, nil
	}
	rows, err := loaded.load(ctx, q, userID, *gearID)
	if err != nil {
		return storedTotals{}, err
	}
	const part = "mounted"
	// A mount needs a start; this one is before every activity.
	mount := workshop.Span{PartID: part, GearID: *gearID, Start: w.from, End: w.to}
	if mount.Start.IsZero() {
		mount.Start = time.Time{}.Add(1)
	}
	uses, err := workshop.ResolveUsage(rows, []workshop.Span{mount})
	if err != nil {
		return storedTotals{}, fmt.Errorf("resolve usage of a part: %w", err)
	}
	totals, err := workshop.NewUsageIndex(uses, time.UTC).Counters(workshop.CounterQuery{Target: workshopPart(part), Mode: workshop.Lifetime})
	if err != nil {
		return storedTotals{}, fmt.Errorf("calculate totals of a part: %w", err)
	}
	return counterTotals(totals), nil
}

// UpdateChainRotationMemberStatsOwnerVerified refreshes per-member usage
// counters for a single chain-rotation member. Only activities that occurred
// AFTER the member's last swap (or after the rotation group's creation if never
// swapped) AND while the member's component was installed are counted. When the
// join produces no rows (e.g. the only assignment was deleted), the counters are
// reset to zero.
//
// The caller MUST verify ownership of memberID (via the parent gear's ownership
// or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) UpdateChainRotationMemberStatsOwnerVerified(ctx context.Context, memberID string) error {
	return db.updateChainRotationMemberStatsOwnerVerifiedOn(ctx, db.Pool, memberID, gearAssignments{})
}

func (db *DB) updateChainRotationMemberStatsOwnerVerifiedOn(ctx context.Context, q Querier, memberID string, loaded gearAssignments) error {
	var owner string
	var gearID *string
	var window mountWindow
	err := q.QueryRow(ctx, `
		SELECT g.user_id::text, g.id::text,
		       `+mountWindowSQL("GREATEST(COALESCE(cm.last_swapped_at, crg.created_at), gc.installed_at)", "gc.removed_at")+`
		FROM chain_rotation_members cm
		JOIN chain_rotation_groups crg ON crg.id = cm.group_id
		JOIN gear g ON g.id = crg.gear_id
		JOIN gear_components gc ON gc.id = cm.component_id
		WHERE cm.id = $1`, memberID).Scan(append([]any{&owner, &gearID}, window.scanTargets()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("update chain rotation member stats: %w", err)
	}
	totals, err := mountedUsage(ctx, q, loaded, owner, gearID, window)
	if err != nil {
		return fmt.Errorf("update chain rotation member stats: %w", err)
	}
	if _, err := q.Exec(ctx, `
		UPDATE chain_rotation_members
		SET total_distance_m=$2, total_moving_time_s=$3, total_time_s=$4,
		    total_elevation_gain_m=$5, total_elevation_loss_m=$6, total_activities=$7
		WHERE id = $1`, memberID,
		totals.Distance, totals.Moving, totals.Elapsed, totals.Gain, totals.Loss, totals.Uses); err != nil {
		return fmt.Errorf("update chain rotation member stats: %w", err)
	}
	return nil
}

// ListActiveComponentIDsForGearOwnerVerified returns the IDs of all
// currently-installed, non-retired components mounted on the given gear. Used
// to fan out usage-stat refreshes across all components when a gear's activity
// assignments change.
//
// The caller MUST verify ownership of gearID via VerifyGearOwnership
// (or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) ListActiveComponentIDsForGearOwnerVerified(ctx context.Context, gearID string) ([]string, error) {
	return db.listActiveComponentIDsForGearOwnerVerifiedOn(ctx, db.Pool, gearID)
}

func (db *DB) listActiveComponentIDsForGearOwnerVerifiedOn(ctx context.Context, q Querier, gearID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text
		FROM gear_components
		WHERE gear_id = $1
		  AND removed_at IS NULL
		  AND is_retired = false`, gearID)
	if err != nil {
		return nil, fmt.Errorf("list active components: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListImpactedChainRotationMemberIDsForGearOwnerVerified returns IDs of all
// chain-rotation members whose group is attached to the given gear and that are
// currently participating in the rotation (either marked active OR have a swap
// history). Used to fan out member-stat refreshes when a gear's activity totals
// change.
//
// The caller MUST verify ownership of gearID via VerifyGearOwnership
// (or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) ListImpactedChainRotationMemberIDsForGearOwnerVerified(ctx context.Context, gearID string) ([]string, error) {
	return db.listImpactedChainRotationMemberIDsForGearOwnerVerifiedOn(ctx, db.Pool, gearID)
}

func (db *DB) listImpactedChainRotationMemberIDsForGearOwnerVerifiedOn(ctx context.Context, q Querier, gearID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT cm.id::text
		FROM chain_rotation_members cm
		JOIN chain_rotation_groups crg ON crg.id = cm.group_id
		WHERE crg.gear_id = $1
		  AND (cm.is_active = true OR cm.last_swapped_at IS NOT NULL)`, gearID)
	if err != nil {
		return nil, fmt.Errorf("list impacted chain members: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RefreshGearAndDependentUsageStatsOwnerVerified maintains totals without delivery.
func (db *DB) RefreshGearAndDependentUsageStatsOwnerVerified(ctx context.Context, gearID string) error {
	var owner string
	if err := db.Pool.QueryRow(ctx, "SELECT user_id::text FROM gear WHERE id=$1 AND "+workshop.NotConvertedSQL, gearID).Scan(&owner); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	return db.refreshUsage(ctx, owner, "", []string{gearID}, false)
}

// refreshGearAndDependentUsageStatsOwnerVerifiedOn refreshes gear of one
// owner. The workshop history covers the whole account, so a taken-over
// account is read once for all of them.
func (db *DB) refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx context.Context, q Querier, gearIDs ...string) error {
	if len(gearIDs) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `SELECT id::text FROM gear WHERE id=ANY($1::uuid[]) AND `+workshop.NotConvertedSQL+` ORDER BY id FOR UPDATE`, gearIDs)
	if err != nil {
		return err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(locked) != len(gearIDs) {
		return pgx.ErrNoRows
	}
	// Read pending registrations only after acquiring the gear locks. The
	// import that registered a gear refreshes it when it finishes.
	var owner string
	var activated bool
	var ready []string
	if err := q.QueryRow(ctx, `SELECT g.user_id::text, `+workshopActiveSQL("g.user_id")+`, coalesce(array_agg(g.id::text ORDER BY g.id) FILTER (WHERE NOT EXISTS(
 SELECT FROM activities a WHERE a.user_id=g.user_id AND cardinality(a.rule_pending_gear_ids)>0 AND g.id=ANY(a.rule_pending_gear_ids))),'{}')
 FROM gear g WHERE g.id=ANY($1::uuid[]) GROUP BY g.user_id`, locked).Scan(&owner, &activated, &ready); err != nil {
		return err
	}
	if len(ready) == 0 {
		return nil
	}
	if activated {
		// A corrected activity can belong to a part that has since moved to
		// another gear item. Serialize across those roots before reading uses.
		if _, err := q.Exec(ctx, `SELECT id FROM gear_components WHERE user_id=$1 ORDER BY id FOR UPDATE`, owner); err != nil {
			return err
		}
		s, err := loadWorkshopEvidence(ctx, q, owner)
		if err != nil {
			return err
		}
		return s.projectCurrent(ctx, q, s.projection, ready)
	}
	for _, gearID := range ready {
		if err := db.refreshLegacyGearUsageOn(ctx, q, owner, gearID); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) refreshLegacyGearUsageOn(ctx context.Context, q Querier, owner, gearID string) error {
	loaded := gearAssignments{}
	if err := db.updateGearStatsOwnerVerifiedOn(ctx, q, owner, gearID, loaded); err != nil {
		return err
	}
	componentIDs, err := db.listActiveComponentIDsForGearOwnerVerifiedOn(ctx, q, gearID)
	if err != nil {
		return err
	}
	for _, componentID := range componentIDs {
		if err := db.updateComponentUsageStatsOwnerVerifiedOn(ctx, q, componentID, loaded); err != nil {
			return err
		}
	}
	memberIDs, err := db.listImpactedChainRotationMemberIDsForGearOwnerVerifiedOn(ctx, q, gearID)
	if err != nil {
		return err
	}
	for _, memberID := range memberIDs {
		if err := db.updateChainRotationMemberStatsOwnerVerifiedOn(ctx, q, memberID, loaded); err != nil {
			return err
		}
	}
	return nil
}

// RefreshGearUsageForActivityMetricChange refreshes usage stats for every gear
// assigned to the given activity. Called by UpdateActivityParserMetrics and
// UpdateActivityMetricsWithSportAndModifiers after the activity row is updated.
// The userID is enforced on both the assignment and the activity to keep the
// multi-user invariant; rows that do not match are silently ignored.
func (db *DB) RefreshGearUsageForActivityMetricChange(ctx context.Context, activityID string, userID string) ([]string, error) {
	return db.refreshGearUsageForActivities(ctx, []string{activityID}, userID, false)
}

// RefreshGearUsageForActivityVisibilityChange refreshes all assigned gear,
// including non-primary gear and immediate multisport children. Use it when a
// fusion or group operation changes which recordings contribute to usage;
// ordinary metric changes only need the activity's own assignments.
func (db *DB) RefreshGearUsageForActivityVisibilityChange(ctx context.Context, activityIDs []string, userID string) ([]string, error) {
	return db.refreshGearUsageForActivities(ctx, activityIDs, userID, true)
}

func (db *DB) refreshGearUsageForActivities(ctx context.Context, activityIDs []string, userID string, includeChildren bool) ([]string, error) {
	impacted, err := loadGearIDsForUsageActivities(ctx, db.Pool, activityIDs, userID, includeChildren)
	if err != nil {
		return nil, err
	}
	if len(impacted) > 0 {
		if err := db.refreshUsage(ctx, userID, "", impacted, false); err != nil {
			return nil, err
		}
	}
	return impacted, nil
}

func loadGearIDsForUsageActivities(ctx context.Context, q Querier, activityIDs []string, userID string, includeChildren bool) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT DISTINCT aga.gear_id::text
		FROM activity_gear_assignments aga
		JOIN activities a ON a.id = aga.activity_id AND a.user_id = aga.user_id
        JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id AND g.`+workshop.NotConvertedSQL+`
		WHERE (a.id = ANY($1::uuid[]) OR ($3 AND a.parent_id IN (
            SELECT id FROM activities WHERE user_id = $2 AND id = ANY($1::uuid[]))))
		  AND aga.user_id = $2
        ORDER BY 1`, activityIDs, userID, includeChildren)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// GearSummaryFilter holds filter parameters for the gear summary aggregation.
type GearSummaryFilter struct {
	Scope          *string
	TypeKey        *string
	Since          *string // YYYY-MM-DD
	Until          *string // YYYY-MM-DD (exclusive)
	IncludeRetired bool
}

// GearSummary holds aggregated gear usage totals.
type GearSummary struct {
	TotalDistanceM      float64 `json:"total_distance_m"`
	TotalMovingTimeS    int64   `json:"total_moving_time_s"`
	TotalTimeS          int64   `json:"total_time_s"`
	TotalElevationGainM float64 `json:"total_elevation_gain_m"`
	TotalElevationLossM float64 `json:"total_elevation_loss_m"`
	ActivityCount       int64   `json:"activity_count"`
	GearCount           int64   `json:"gear_count"`
}

// GetGearSummary returns aggregated usage statistics for a user's gear items.
func (db *DB) GetGearSummary(ctx context.Context, userID string, filter GearSummaryFilter) (summary *GearSummary, err error) {
	err = withMaintenanceReader(ctx, db.Pool, userID, func(tx pgx.Tx) error {
		s, err := takenOverEvidence(ctx, tx, userID)
		if err != nil {
			return err
		}
		if s != nil {
			summary, err = s.gearSummary(filter, time.Now())
		} else {
			summary, err = readGearSummary(ctx, tx, userID, filter)
		}
		return err
	})
	return summary, err
}

// readGearSummary is gearSummary for an account without a workshop journal.
func readGearSummary(ctx context.Context, q Querier, userID string, filter GearSummaryFilter) (*GearSummary, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text FROM gear
		WHERE user_id = $1
		  AND ($2::text IS NULL OR scope = $2)
		  AND ($3::text IS NULL OR type = $3)
		  AND ($4::bool OR is_retired = false)
		ORDER BY id`, userID, filter.Scope, filter.TypeKey, filter.IncludeRetired)
	if err != nil {
		return nil, fmt.Errorf("get gear summary: %w", err)
	}
	gearIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("get gear summary: %w", err)
	}
	assignments, err := loadWorkshopAssignments(ctx, q, userID, gearIDs)
	if err != nil {
		return nil, fmt.Errorf("get gear summary: %w", err)
	}
	uses, err := workshop.ResolveUsage(summaryAssignments(assignments), nil)
	if err != nil {
		return nil, fmt.Errorf("get gear summary: %w", err)
	}
	summary, err := newGearSummaryCount(workshop.NewUsageIndex(uses, time.UTC), filter)
	if err != nil {
		return nil, err
	}
	for _, gearID := range gearIDs {
		if err := summary.add(workshopGear(gearID), nil); err != nil {
			return nil, fmt.Errorf("get gear summary: %w", err)
		}
	}
	return summary.result(), nil
}
