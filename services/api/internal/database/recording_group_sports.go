package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type recordingSport struct {
	id, state string
	sport.Snapshot
	comparable, fixed, edited bool
	manual                    []string
}

func (m recordingSport) protected() bool {
	return m.fixed || m.edited
}

// refinedBy completes the recording from the group. Modifiers set by hand stay.
func (m recordingSport) refinedBy(group sport.Snapshot) sport.Snapshot {
	refined := m.RefinedBy(group)
	if slices.Contains(m.manual, "is_electric") {
		refined.IsElectric = m.IsElectric
	}
	if slices.Contains(m.manual, "is_indoor") {
		refined.IsIndoor = m.IsIndoor
	}
	return refined
}

type recordingSports struct {
	choice            string
	chosen            sport.Snapshot
	primary, previous string
	members           []recordingSport
}

// Load every group in one snapshot. The same primary (including the fallback
// for a multisport container) drives the comparison, suggestion and fusion.
// A new primary needs a reference among the previously matched members.
func loadRecordingSports(ctx context.Context, q Querier, userID string, groupIDs []string) (map[string]*recordingSports, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, recordingSportsSQL("g.id=ANY($2::uuid[])"), userID, groupIDs)
	if err != nil {
		return nil, fmt.Errorf("read recording sports: %w", err)
	}
	return scanRecordingSports(rows)
}

func recordingSportsSQL(filter string) string {
	return `WITH members AS (
		SELECT g.id AS gid,g.primary_activity_id, m.activity_id, m.sport_sync, m.sport_from_rule,
			m.sport_baseline IS NOT NULL AND m.sport_baseline <> ` + recordingSportSnapshot + ` AS edited,
			a.sport_type,a.sub_type,a.is_electric,a.is_indoor,a.sport_type_is_manual IS TRUE AS manual,a.manual_fields,
			` + comparableRecording + ` AS comparable, a.sport_conflict_pending OR EXISTS (
				SELECT FROM import_queue WHERE user_id=g.user_id AND ` + openSportQuestionSQL + `
				AND metadata->>'activity_id'=a.id::text) AS pending
		FROM recording_groups g JOIN recording_group_members m ON m.group_id=g.id
		JOIN activities a ON a.id=m.activity_id AND a.user_id=g.user_id
		WHERE g.user_id=$1 AND (` + filter + `)
	), picks AS (
		SELECT gid, CASE WHEN bool_or(comparable AND activity_id=primary_activity_id) THEN primary_activity_id
			ELSE fn_recording_group_pick_primary(array_agg(activity_id) FILTER (WHERE comparable)) END AS current,
			fn_recording_group_pick_primary(array_agg(activity_id) FILTER (WHERE comparable AND sport_sync='matched')) AS previous
		FROM members GROUP BY gid,primary_activity_id
	)
	SELECT g.id::text,g.sport_choice,coalesce(g.sport_type,''),coalesce(g.sub_type,''),g.is_electric,g.is_indoor,
		coalesce(p.current::text,''),coalesce(p.previous::text,''),m.activity_id::text,m.sport_sync,
		m.sport_type,coalesce(m.sub_type,''),m.is_electric,m.is_indoor,m.comparable,
		m.pending OR (m.manual AND NOT m.sport_from_rule),m.edited,m.manual_fields
	FROM members m JOIN picks p USING(gid) JOIN recording_groups g ON g.id=m.gid
	ORDER BY g.id,m.activity_id`
}

func scanRecordingSports(rows pgx.Rows) (map[string]*recordingSports, error) {
	defer rows.Close()
	result := make(map[string]*recordingSports)
	for rows.Next() {
		var id string
		var group recordingSports
		var m recordingSport
		b := &group.chosen
		if err := rows.Scan(&id, &group.choice, &b.Sport, &b.SubType, &b.IsElectric, &b.IsIndoor,
			&group.primary, &group.previous, &m.id, &m.state, &m.Sport, &m.SubType, &m.IsElectric, &m.IsIndoor,
			&m.comparable, &m.fixed, &m.edited, &m.manual); err != nil {
			return nil, err
		}
		if result[id] == nil {
			// A legacy merge can copy an empty sport over a previous choice.
			if group.choice == "chosen" && b.Sport == "" {
				group.choice = "auto"
			}
			result[id] = &group
		}
		result[id].members = append(result[id].members, m)
	}
	return result, rows.Err()
}

func (g *recordingSports) primaryRecording() recordingSport {
	for _, m := range g.members {
		if m.id == g.primary {
			return m
		}
	}
	return recordingSport{}
}

// FusionGroupSport identifies the recording whose comparison the fused
// result inherits. A pending sport is not a decision.
type FusionGroupSport struct {
	RecordingGroupSportTuple
	primaryID string
	fromRule  bool
}

// PrimaryRecordingSportTx reads the actual primary after locking all
// members, even when the primary is not one of the selected sources.
func PrimaryRecordingSportTx(ctx context.Context, tx pgx.Tx, userID, groupID string) (*FusionGroupSport, error) {
	groups, err := loadRecordingSports(ctx, tx, userID, []string{groupID})
	if err != nil {
		return nil, err
	}
	group := groups[groupID]
	if group == nil {
		return nil, ErrNotFound
	}
	primary := group.primaryRecording()
	if !primary.comparable {
		return nil, ErrRecordingGroupsChanged
	}
	return &FusionGroupSport{
		RecordingGroupSportTuple: memberSportTuple(primary.Snapshot),
		primaryID:                primary.id,
		// The fused activity is always marked manual for reprocessing.
		// Preserve automatic eligibility separately from later edits, which
		// remain detectable through the inherited comparison snapshot.
		fromRule: !primary.fixed,
	}, nil
}

// Only pending members and one reference participate. After a decision to
// keep different sports, every previously accepted sport is a reference.
func (g *recordingSports) compare() sport.RecordingSports {
	primary := g.primaryRecording()
	if !primary.comparable || g.choice == "chosen" {
		return sport.RecordingSports{}
	}
	var pending, matched []sport.Snapshot
	for _, m := range g.members {
		if !m.comparable {
			continue
		}
		if m.state != "matched" {
			pending = append(pending, m.Snapshot)
		} else if g.choice == "keep" || (primary.state != "matched" && m.id == g.previous) {
			matched = append(matched, m.Snapshot)
		}
	}
	if len(pending) == 0 {
		return sport.RecordingSports{}
	}
	if g.choice == "keep" && len(matched) > 0 {
		ask := slices.ContainsFunc(pending, func(s sport.Snapshot) bool {
			return s.DisagreesWithAll(matched)
		})
		if !ask {
			return sport.RecordingSports{}
		}
	}
	result := sport.CompareRecordings(primary.Snapshot, append(pending, matched...))
	if len(result.Choices) == 0 && primary.protected() {
		result.Sport.Sport, result.Sport.SubType = primary.Sport, primary.SubType
	}
	return result
}

func memberSportTuple(s sport.Snapshot) RecordingGroupSportTuple {
	return RecordingGroupSportTuple{SportType: s.Sport, SubType: nullString(s.SubType), IsIndoor: &s.IsIndoor, IsElectric: &s.IsElectric}
}

// Omitted modifiers stay local on current recordings. Future arrivals need
// a complete choice: keep any stored selection, otherwise use the comparable
// primary under the same locks as the PATCH.
func groupChoiceForArrivalsTx(ctx context.Context, tx pgx.Tx, groupID string, choice RecordingGroupSportTuple) (RecordingGroupSportTuple, error) {
	if choice.SportType == "" || choice.IsElectric != nil && choice.IsIndoor != nil {
		return choice, nil
	}
	group, err := getRecordingGroup(ctx, tx, groupID)
	if err != nil || group == nil || derefOr(group.SportType, "") != "" {
		return choice, err
	}
	groups, err := loadRecordingSports(ctx, tx, group.UserID, []string{group.ID})
	if err != nil || groups[group.ID] == nil {
		return choice, err
	}
	primary := groups[group.ID].primaryRecording()
	if !primary.comparable {
		return choice, nil
	}
	if choice.IsElectric == nil {
		choice.IsElectric = &primary.IsElectric
	}
	if choice.IsIndoor == nil {
		choice.IsIndoor = &primary.IsIndoor
	}
	return choice, nil
}

// ReconcileRecordingSports rechecks the work under all locks. The transaction
// includes both queues, the baseline and the membership states. A busy group
// is left untouched for the next sweep.
func (db *DB) ReconcileRecordingSports(ctx context.Context, userID, groupID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockGroupSportTx(ctx, tx, userID, groupID); err != nil {
			return err
		}
		var due bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 `+dueRecordingSports+` AND g.user_id=$1 AND g.id=$2)`, userID, groupID).Scan(&due); err != nil || !due {
			return err
		}
		groups, err := loadRecordingSports(ctx, tx, userID, []string{groupID})
		if err != nil {
			return err
		}
		g := groups[groupID]
		if g == nil {
			return ErrNotFound
		}
		if g.choice == "chosen" {
			if _, err := applyGroupChoiceTx(ctx, tx, userID, groupID, memberSportTuple(g.chosen), true); err != nil {
				return err
			}
		} else if err := g.reconcileTx(ctx, tx, userID, groupID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE recording_groups SET sport_attempts=0,sport_retry_at=NULL
			WHERE user_id=$1 AND id=$2 AND (sport_attempts<>0 OR sport_retry_at IS NOT NULL)`, userID, groupID); err != nil {
			return err
		}
		return FinishGroupSportTx(ctx, tx, userID)
	})
}

const dueRecordingSports = ` FROM recording_groups g JOIN users u ON u.id=g.user_id
	WHERE u.deleted_at IS NULL AND (g.sport_retry_at IS NULL OR g.sport_retry_at<=now())
	AND EXISTS (SELECT FROM recording_group_members m WHERE m.group_id=g.id AND m.sport_sync='new')`

func (g *recordingSports) reconcileTx(ctx context.Context, tx pgx.Tx, userID, groupID string) error {
	result := g.compare()
	update := g.choice == "auto" && len(result.Choices) == 0 && result.Sport.Sport != ""
	changed := []string{}
	for _, m := range g.members {
		if !update || !m.comparable || m.protected() {
			continue
		}
		refined := m.refinedBy(result.Sport)
		if m.Snapshot == refined {
			continue
		}
		queued, err := writeMemberSportTx(ctx, tx, userID, m.id, memberSportTuple(refined), false)
		if err != nil {
			return err
		}
		if queued {
			changed = append(changed, m.id)
		}
	}
	if err := saveComparisonTx(ctx, tx, userID, groupID, changed, len(result.Choices) > 0); err != nil {
		return err
	}
	if len(changed) > 0 {
		_, err := enqueueGroupValueRecheckTx(ctx, tx, groupID)
		return err
	}
	return nil
}

// On the first comparison, remember the recording even if it stays unchanged
// or a question remains open. Only our own writes advance an existing snapshot.
// A later correction therefore survives more comparisons and group moves.
func saveComparisonTx(ctx context.Context, tx pgx.Tx, userID, groupID string, changed []string, conflict bool) error {
	_, err := tx.Exec(ctx, `UPDATE recording_group_members m SET
		sport_sync=CASE WHEN $4 AND m.sport_sync<>'matched' AND `+comparableRecording+` THEN 'open' ELSE 'matched' END,
		sport_from_rule=m.sport_from_rule OR coalesce(m.activity_id=ANY($3::uuid[]),false),
		sport_baseline=CASE WHEN m.sport_baseline IS NULL OR m.activity_id=ANY($3::uuid[])
			THEN `+recordingSportSnapshot+` ELSE m.sport_baseline END
		FROM activities a WHERE m.group_id=$2 AND a.id=m.activity_id AND a.user_id=$1`,
		userID, groupID, changed, conflict)
	return err
}
