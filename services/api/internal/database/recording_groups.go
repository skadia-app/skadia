package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// fieldRichnessExpr counts the present optional summary fields of the
// activity row a. Used in all recording-group queries that return
// RecordingGroupMemberDetail.field_richness. It calls the same SQL function
// the automatic primary rule (fn_recording_group_pick_primary) ranks by, so
// the value shown for a member is the value the rule used.
const fieldRichnessExpr = `fn_recording_group_field_richness(a.avg_heart_rate, a.avg_power_w, a.has_gps,
				 a.avg_temperature_c, a.avg_cadence, a.elevation_gain_m)`

// Origins of a recording group's primary activity (recording_groups.primary_choice).
const (
	// PrimaryChoiceAuto: chosen by the automatic rule; the rule chooses again
	// whenever a member joins or leaves the group.
	PrimaryChoiceAuto = "auto"
	// PrimaryChoiceUser: chosen by the user (or the result of a fusion into
	// the group); the automatic rule keeps it while it is a member.
	PrimaryChoiceUser = "user"
	// PrimaryChoiceLegacy: the group predates the origin column; kept like a
	// user choice while it is a member.
	PrimaryChoiceLegacy = "legacy"
)

const (
	deviceNameSelect = "COALESCE(rd.custom_name, rd.product_name) AS recording_device_name"
	deviceNameJoin   = "LEFT JOIN devices rd ON rd.id = a.recording_device_id"
)

// RecordingGroup represents a group of N recordings of the same event.
type RecordingGroup struct {
	ID                string    `json:"id"`
	UserID            string    `json:"user_id"`
	PrimaryActivityID *string   `json:"primary_activity_id,omitempty"`
	SportType         *string   `json:"sport_type,omitempty"`
	SubType           *string   `json:"sub_type,omitempty"`
	IsElectric        bool      `json:"is_electric"`
	IsIndoor          bool      `json:"is_indoor"`
	IsVirtual         bool      `json:"is_virtual"`
	CreatedAt         time.Time `json:"created_at"`
	Confirmed         bool      `json:"confirmed"`
	// PrimaryChoice is the origin of PrimaryActivityID: PrimaryChoiceAuto,
	// PrimaryChoiceUser or PrimaryChoiceLegacy.
	PrimaryChoice string `json:"primary_choice"`
}

type RecordingGroupSportTuple struct {
	SportType  string
	SubType    *string
	IsElectric *bool
	IsIndoor   *bool
	IsVirtual  *bool
}

// RecordingGroupMember is a single member row from recording_group_members.
type RecordingGroupMember struct {
	GroupID    string `json:"group_id"`
	ActivityID string `json:"activity_id"`
	IsFused    bool   `json:"is_fused"`
}

// RecordingGroupMemberDetail augments a member with activity metadata for display.
type RecordingGroupMemberDetail struct {
	ActivityID          string    `json:"activity_id"`
	IsFused             bool      `json:"is_fused"`
	FusionSourceCount   int       `json:"fusion_source_count"`
	IsPrimary           bool      `json:"is_primary"`
	Title               *string   `json:"title,omitempty"`
	DisplayTitle        *string   `json:"display_title,omitempty"`
	TitleAuto           *string   `json:"title_auto,omitempty"`
	TitleIsManual       bool      `json:"title_is_manual,omitempty"`
	StartedAt           time.Time `json:"started_at"`
	SportType           string    `json:"sport_type"`
	SubType             *string   `json:"sub_type,omitempty"`
	IsElectric          bool      `json:"is_electric"`
	IsIndoor            bool      `json:"is_indoor"`
	IsVirtual           bool      `json:"is_virtual"`
	SourceDevice        *string   `json:"source_device,omitempty"`
	Source              *string   `json:"source,omitempty"`
	RecordingDeviceName *string   `json:"recording_device_name,omitempty"`
	OriginalFileFormat  *string   `json:"original_file_format,omitempty"`
	DistanceM           *float64  `json:"distance_m,omitempty"`
	TimerTimeS          *int      `json:"timer_time_s,omitempty"`
	ElapsedTimeS        *int      `json:"elapsed_time_s,omitempty"`
	FieldRichness       int       `json:"field_richness"`
	HasGPS              bool      `json:"has_gps"`
	ElevationGainM      *float64  `json:"elevation_gain_m,omitempty"`
	ElevationLossM      *float64  `json:"elevation_loss_m,omitempty"`
}

// RecordingGroupWithMembers is a RecordingGroup together with its member details.
type RecordingGroupWithMembers struct {
	RecordingGroup
	Members []RecordingGroupMemberDetail `json:"members"`
}

// CreateRecordingGroup creates a new recording group with the given member activity IDs.
// Uses a transaction so the DEFERRABLE CONSTRAINT TRIGGER fires only at commit,
// allowing all member inserts to complete before the trigger evaluates.
//
// An empty primaryActivityID lets the membership trigger choose the primary
// with the automatic rule (fn_recording_group_pick_primary) at commit; the
// origin is PrimaryChoiceAuto and the returned group carries the chosen
// primary. A non-empty primaryActivityID is an explicit choice by the caller
// and is stored as PrimaryChoiceUser, so the automatic rule keeps it; if it is
// not one of the members, the trigger replaces it with the rule's choice and
// the origin becomes PrimaryChoiceAuto. Either way the returned group is read
// back after the commit and reflects the stored primary and origin.
func (db *DB) CreateRecordingGroup(ctx context.Context, userID string, memberActivityIDs []string, primaryActivityID string, sportType string) (*RecordingGroup, error) {
	if len(memberActivityIDs) < 2 {
		return nil, fmt.Errorf("recording group requires at least 2 members, got %d", len(memberActivityIDs))
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := rejectMultisportLegsTx(ctx, tx, memberActivityIDs); err != nil {
		return nil, err
	}

	var groupID string
	var primaryArg any
	primaryChoice := PrimaryChoiceAuto
	if primaryActivityID != "" {
		primaryArg = primaryActivityID
		primaryChoice = PrimaryChoiceUser
	}
	var sportTypeArg any
	if sportType != "" {
		sportTypeArg = sportType
	}

	err = tx.QueryRow(ctx,
		`INSERT INTO recording_groups (user_id, primary_activity_id, sport_type, primary_choice)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id`,
		userID, primaryArg, sportTypeArg, primaryChoice,
	).Scan(&groupID)
	if err != nil {
		return nil, fmt.Errorf("insert recording group: %w", err)
	}

	batch := &pgx.Batch{}
	for _, actID := range memberActivityIDs {
		batch.Queue(
			`INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2)`,
			groupID, actID,
		)
	}
	br := tx.SendBatch(ctx, batch)
	for i := range memberActivityIDs {
		if _, err := br.Exec(); err != nil {
			br.Close() //nolint:errcheck
			return nil, fmt.Errorf("insert member %d: %w", i, err)
		}
	}
	if err := br.Close(); err != nil {
		return nil, fmt.Errorf("close member batch: %w", err)
	}
	// Group membership is a check input of the members' totals.
	recheckUsers, err := enqueueValueRecheckIDsTx(ctx, tx, memberActivityIDs, false)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit recording group: %w", err)
	}

	db.StartQueuedRecompute(ctx, recheckUsers...)

	// The membership trigger settles the primary and its origin at commit;
	// return the stored state.
	stored, err := db.GetRecordingGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, fmt.Errorf("recording group %s dissolved at commit", groupID)
	}
	return stored, nil
}

// GetRecordingGroup returns a single recording group by ID, or nil if not found.
func (db *DB) GetRecordingGroup(ctx context.Context, groupID string) (*RecordingGroup, error) {
	var g RecordingGroup
	err := db.Pool.QueryRow(ctx,
		`SELECT id, user_id, primary_activity_id, sport_type, sub_type, is_electric, is_indoor, is_virtual, created_at, confirmed, primary_choice
		 FROM recording_groups WHERE id = $1`,
		groupID,
	).Scan(&g.ID, &g.UserID, &g.PrimaryActivityID, &g.SportType, &g.SubType, &g.IsElectric, &g.IsIndoor, &g.IsVirtual, &g.CreatedAt, &g.Confirmed, &g.PrimaryChoice)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get recording group: %w", err)
	}
	return &g, nil
}

// GetRecordingGroupForActivity returns the recording group that contains the given
// activity, or nil if the activity is not part of any group.
func (db *DB) GetRecordingGroupForActivity(ctx context.Context, activityID string) (*RecordingGroup, error) {
	var g RecordingGroup
	err := db.Pool.QueryRow(ctx,
		`SELECT rg.id, rg.user_id, rg.primary_activity_id, rg.sport_type, rg.sub_type, rg.is_electric, rg.is_indoor, rg.is_virtual, rg.created_at, rg.confirmed, rg.primary_choice
		 FROM recording_groups rg
		 JOIN recording_group_members rgm ON rgm.group_id = rg.id
		 WHERE rgm.activity_id = $1`,
		activityID,
	).Scan(&g.ID, &g.UserID, &g.PrimaryActivityID, &g.SportType, &g.SubType, &g.IsElectric, &g.IsIndoor, &g.IsVirtual, &g.CreatedAt, &g.Confirmed, &g.PrimaryChoice)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get recording group for activity: %w", err)
	}
	return &g, nil
}

// GetRecordingGroupsForActivities returns a map of activityID → *RecordingGroup for all
// activity IDs in the given slice that belong to a recording group.
// Activities not in any group are absent from the returned map.
// A single WHERE activity_id = ANY($1) query replaces N individual lookups.
func (db *DB) GetRecordingGroupsForActivities(ctx context.Context, activityIDs []string) (map[string]*RecordingGroup, error) {
	if len(activityIDs) == 0 {
		return map[string]*RecordingGroup{}, nil
	}
	rows, err := db.Pool.Query(ctx,
		`SELECT rgm.activity_id, rg.id, rg.user_id, rg.primary_activity_id, rg.sport_type, rg.sub_type, rg.is_electric, rg.is_indoor, rg.is_virtual, rg.created_at, rg.confirmed, rg.primary_choice
		 FROM recording_group_members rgm
		 JOIN recording_groups rg ON rg.id = rgm.group_id
		 WHERE rgm.activity_id = ANY($1)`,
		activityIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("get recording groups for activities: %w", err)
	}
	defer rows.Close()

	result := make(map[string]*RecordingGroup, len(activityIDs))
	for rows.Next() {
		var actID string
		var g RecordingGroup
		if err := rows.Scan(&actID, &g.ID, &g.UserID, &g.PrimaryActivityID, &g.SportType, &g.SubType, &g.IsElectric, &g.IsIndoor, &g.IsVirtual, &g.CreatedAt, &g.Confirmed, &g.PrimaryChoice); err != nil {
			return nil, fmt.Errorf("scan recording group for activity: %w", err)
		}
		result[actID] = &g
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recording groups for activities: %w", err)
	}
	return result, nil
}

func recordingMemberActivityColumns() string {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	return `a.title, NULLIF(` + activityTitleSQL + `, ''), a.title_auto, COALESCE(a.title_is_manual, false), a.started_at, a.sport_type, a.sub_type,
		a.is_electric, a.is_indoor, a.is_virtual,
		a.source_device, a.source, ` + deviceNameSelect + `,
		a.original_file_format, a.distance_m, a.elapsed_time_s, a.timer_time_s,
		` + fieldRichnessExpr + ` AS field_richness,
		a.has_gps, a.elevation_gain_m, a.elevation_loss_m`
}

// GetRecordingGroupsForUser returns all recording groups for a user with member details.
// Uses a CTE to limit groups first, then JOINs members — prevents LIMIT applying to joined rows.
// When limit <= 0, all groups are returned (GDPR export). offset is ignored when limit <= 0.
func (db *DB) GetRecordingGroupsForUser(ctx context.Context, userID string, limit, offset int) ([]RecordingGroupWithMembers, error) {
	var (
		rows pgx.Rows
		err  error
	)

	if limit > 0 {
		rows, err = db.Pool.Query(ctx, `
			WITH limited_groups AS (
				SELECT id, user_id, primary_activity_id, sport_type, sub_type, is_electric, is_indoor, is_virtual, created_at, confirmed, primary_choice
				FROM recording_groups
				WHERE user_id = $1
				ORDER BY created_at DESC
				LIMIT $2 OFFSET $3
			)
			SELECT
				lg.id, lg.user_id, lg.primary_activity_id, lg.sport_type, lg.sub_type, lg.is_electric, lg.is_indoor, lg.is_virtual, lg.created_at, lg.confirmed, lg.primary_choice,
				rgm.activity_id, rgm.is_fused,
				(SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships WHERE source_id = a.id) AS fusion_source_count,
				(lg.primary_activity_id = rgm.activity_id) AS is_primary,
						`+recordingMemberActivityColumns()+`
			FROM limited_groups lg
			JOIN recording_group_members rgm ON rgm.group_id = lg.id
			JOIN activities a ON a.id = rgm.activity_id
			`+deviceNameJoin+`
			ORDER BY lg.created_at DESC, rgm.activity_id`,
			userID, limit, offset)
	} else {
		rows, err = db.Pool.Query(ctx, `
			SELECT
				rg.id, rg.user_id, rg.primary_activity_id, rg.sport_type, rg.sub_type, rg.is_electric, rg.is_indoor, rg.is_virtual, rg.created_at, rg.confirmed, rg.primary_choice,
				rgm.activity_id, rgm.is_fused, (SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships WHERE source_id = a.id) AS fusion_source_count,
				(rg.primary_activity_id = rgm.activity_id) AS is_primary,
						`+recordingMemberActivityColumns()+`
			FROM recording_groups rg
			JOIN recording_group_members rgm ON rgm.group_id = rg.id
			JOIN activities a ON a.id = rgm.activity_id
			`+deviceNameJoin+`
			WHERE rg.user_id = $1
			ORDER BY rg.created_at DESC, rgm.activity_id`,
			userID)
	}
	if err != nil {
		return nil, fmt.Errorf("query recording groups: %w", err)
	}
	defer rows.Close()

	// Collect into map keyed by group ID to merge member rows.
	groupOrder := []string{}
	groupMap := map[string]*RecordingGroupWithMembers{}

	for rows.Next() {
		var (
			g      RecordingGroup
			member RecordingGroupMemberDetail
		)
		if err := rows.Scan(
			&g.ID, &g.UserID, &g.PrimaryActivityID, &g.SportType, &g.SubType, &g.IsElectric, &g.IsIndoor, &g.IsVirtual, &g.CreatedAt, &g.Confirmed, &g.PrimaryChoice,
			&member.ActivityID, &member.IsFused, &member.FusionSourceCount, &member.IsPrimary,
			&member.Title, &member.DisplayTitle, &member.TitleAuto, &member.TitleIsManual, &member.StartedAt, &member.SportType, &member.SubType,
			&member.IsElectric, &member.IsIndoor, &member.IsVirtual,
			&member.SourceDevice, &member.Source, &member.RecordingDeviceName, &member.OriginalFileFormat, &member.DistanceM, &member.ElapsedTimeS, &member.TimerTimeS,
			&member.FieldRichness, &member.HasGPS, &member.ElevationGainM, &member.ElevationLossM,
		); err != nil {
			return nil, fmt.Errorf("scan recording group row: %w", err)
		}

		if _, ok := groupMap[g.ID]; !ok {
			groupOrder = append(groupOrder, g.ID)
			groupMap[g.ID] = &RecordingGroupWithMembers{
				RecordingGroup: g,
				Members:        []RecordingGroupMemberDetail{},
			}
		}
		groupMap[g.ID].Members = append(groupMap[g.ID].Members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recording groups: %w", err)
	}

	result := make([]RecordingGroupWithMembers, 0, len(groupOrder))
	for _, id := range groupOrder {
		result = append(result, *groupMap[id])
	}
	return result, nil
}

// ErrMultisportLeg means an activity is a leg of a multisport activity. A leg
// counts as part of that activity and cannot also belong to a recording group.
var ErrMultisportLeg = errors.New("a leg of a multisport activity cannot be a member of a recording group")

// AsMultisportLegError returns ErrMultisportLeg when err is the rejection of a
// leg by the database, which checks at commit, and err otherwise.
func AsMultisportLegError(err error) error {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if ok && pgErr.Code == "23514" && pgErr.ConstraintName == "multisport_leg_not_in_recording_group" {
		return ErrMultisportLeg
	}
	return err
}

// rejectMultisportLegsTx names the case before anything is written. It takes no
// lock: an activity that becomes a leg meanwhile is rejected at commit
// (AsMultisportLegError).
func rejectMultisportLegsTx(ctx context.Context, tx pgx.Tx, activityIDs []string) error {
	var isLeg bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM activities a WHERE a.id = ANY($1::uuid[]) AND `+multisportParentIDSQL+` IS NOT NULL)`,
		activityIDs).Scan(&isLeg); err != nil {
		return fmt.Errorf("check for multisport legs: %w", err)
	}
	if isLeg {
		return ErrMultisportLeg
	}
	return nil
}

// ReleaseMultisportLegsFromGroupsTx takes those of the given activities that
// are legs of a multisport activity out of their recording groups and returns
// their number. It serves data from before legs were kept out of groups. It
// queues a re-check of the legs and their former groups. The membership trigger
// settles the remaining group at commit but leaves the flag of a former member
// alone. Callers refresh what depends on the flags
// (RefreshRecordingGroupFlagChanges).
func ReleaseMultisportLegsFromGroupsTx(ctx context.Context, tx pgx.Tx, activityIDs []string) (int, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.id::text FROM activities a JOIN recording_group_members m ON m.activity_id = a.id
		WHERE a.id = ANY($1::uuid[]) AND `+multisportParentIDSQL+` IS NOT NULL`, activityIDs)
	if err != nil {
		return 0, fmt.Errorf("find multisport legs in recording groups: %w", err)
	}
	legs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("find multisport legs in recording groups: %w", err)
	}
	if len(legs) == 0 {
		return 0, nil
	}
	if _, err := EnqueueGroupPeersValueRecheckTx(ctx, tx, legs); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM recording_group_members WHERE activity_id = ANY($1::uuid[])`, legs); err != nil {
		return 0, fmt.Errorf("release multisport legs from recording groups: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET is_group_secondary = FALSE WHERE id = ANY($1::uuid[])`, legs); err != nil {
		return 0, fmt.Errorf("release multisport legs from recording groups: %w", err)
	}
	return len(legs), nil
}

// addMember inserts an activity into a recording group, optionally marking it as fused.
// Runs in its own transaction so the DEFERRABLE CONSTRAINT TRIGGER fires at commit.
func (db *DB) addMember(ctx context.Context, groupID, activityID string, isFused bool) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := rejectMultisportLegsTx(ctx, tx, []string{activityID}); err != nil {
		return err
	}
	var query string
	if isFused {
		query = `INSERT INTO recording_group_members (group_id, activity_id, is_fused) VALUES ($1, $2, TRUE)`
	} else {
		query = `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2)`
	}
	tag, err := tx.Exec(ctx, query, groupID, activityID)
	if err != nil {
		return fmt.Errorf("add recording group member: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("add recording group member: no rows affected")
	}
	recheckUsers, err := enqueueGroupValueRecheckTx(ctx, tx, groupID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// AddRecordingGroupMember adds an activity to an existing recording group.
// The DEFERRABLE CONSTRAINT TRIGGER fires at commit of the caller's transaction,
// so this function uses its own transaction to ensure trigger execution.
// When the group's primary origin is PrimaryChoiceAuto, the trigger applies
// the automatic rule to the enlarged group; user and legacy choices stay.
func (db *DB) AddRecordingGroupMember(ctx context.Context, groupID, activityID string) error {
	return db.addMember(ctx, groupID, activityID, false)
}

// AddRecordingGroupMemberFused adds an activity to an existing recording group with is_fused = TRUE.
// Used when a unified-timeline fusion result is added to its source group.
// Delegates to addMemberTx after opening its own transaction (preserves behaviour
// for callers that do not already hold a TX).
func (db *DB) AddRecordingGroupMemberFused(ctx context.Context, groupID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := db.addMemberTx(ctx, tx, groupID, activityID, true); err != nil {
		return err
	}
	var owner string
	if err := tx.QueryRow(ctx, `SELECT user_id::text FROM activities WHERE id = $1`, activityID).Scan(&owner); err != nil {
		return fmt.Errorf("add recording group member: load owner: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	db.StartQueuedRecompute(ctx, owner)
	return nil
}

// AddRecordingGroupMemberTx inserts a non-fused member inside an existing TX
// and queues a re-check of the group's members in it. The caller owns the TX
// and is responsible for Commit/Rollback, and calls StartQueuedRecompute
// for the user after the commit.
func (db *DB) AddRecordingGroupMemberTx(ctx context.Context, tx pgx.Tx, groupID, activityID string) error {
	return db.addMemberTx(ctx, tx, groupID, activityID, false)
}

// addMemberTx is the transaction-accepting variant of addMember. Group
// membership is a check input of the members' totals, so it queues a
// re-check of the members (the new one included) in tx.
// The caller owns the TX and is responsible for Commit/Rollback.
func (db *DB) addMemberTx(ctx context.Context, tx pgx.Tx, groupID, activityID string, isFused bool) error {
	if err := rejectMultisportLegsTx(ctx, tx, []string{activityID}); err != nil {
		return err
	}
	query := `INSERT INTO recording_group_members (group_id, activity_id, is_fused) VALUES ($1, $2, $3)`
	tag, err := tx.Exec(ctx, query, groupID, activityID, isFused)
	if err != nil {
		return fmt.Errorf("add recording group member (tx): %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("add recording group member (tx): no rows affected")
	}
	if _, err := enqueueGroupValueRecheckTx(ctx, tx, groupID); err != nil {
		return err
	}
	return nil
}

// AddRecordingGroupMemberFusedTx inserts a fused member inside an existing TX
// and queues a re-check of the group's members in it. The caller owns the TX
// and is responsible for Commit/Rollback, and calls StartQueuedRecompute
// for the user after the commit.
func (db *DB) AddRecordingGroupMemberFusedTx(ctx context.Context, tx pgx.Tx, groupID, activityID string) error {
	return db.addMemberTx(ctx, tx, groupID, activityID, true)
}

// SetRecordingGroupPrimaryTx validates membership and updates primary_activity_id
// inside an existing TX. The caller owns the TX and is responsible for Commit/Rollback.
// The choice is stored as PrimaryChoiceUser: its only caller makes the result
// of a user-started fusion the primary, and the automatic rule must keep it.
func (db *DB) SetRecordingGroupPrimaryTx(ctx context.Context, tx pgx.Tx, groupID, activityID string) error {
	var exists bool
	err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM recording_group_members WHERE group_id = $1 AND activity_id = $2)`,
		groupID, activityID,
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check group membership (tx): %w", err)
	}
	if !exists {
		return fmt.Errorf("activity %s in group %s: %w", activityID, groupID, ErrNotGroupMember)
	}

	tag, err := tx.Exec(ctx,
		`UPDATE recording_groups SET primary_activity_id = $2, primary_choice = $3 WHERE id = $1`,
		groupID, activityID, PrimaryChoiceUser,
	)
	if err != nil {
		return fmt.Errorf("set recording group primary (tx): %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set recording group primary (tx): group %s not found", groupID)
	}
	return nil
}

// RemoveRecordingGroupMember removes an activity from a recording group.
// If fewer than 2 members remain, the DB trigger dissolves the group automatically.
func (db *DB) RemoveRecordingGroupMember(ctx context.Context, groupID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Read the members first: removing the second-to-last one dissolves the
	// group, and every former member must be re-checked.
	formerMembers, err := db.recordingGroupMemberIDs(ctx, tx, groupID)
	if err != nil {
		return err
	}

	// Clear is_group_secondary before removal so the trigger sees the correct state.
	if _, err := tx.Exec(ctx,
		`UPDATE activities SET is_group_secondary = FALSE WHERE id = $1`,
		activityID,
	); err != nil {
		return fmt.Errorf("clear group secondary flag: %w", err)
	}

	tag, err := tx.Exec(ctx,
		`DELETE FROM recording_group_members WHERE group_id = $1 AND activity_id = $2`,
		groupID, activityID,
	)
	if err != nil {
		return fmt.Errorf("remove recording group member: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("remove recording group member: activity %s not found in group %s", activityID, groupID)
	}
	recheckUsers, err := enqueueValueRecheckIDsTx(ctx, tx, formerMembers, false)
	if err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// SetRecordingGroupPrimary sets the primary activity of a recording group owned
// by userID and stores it as PrimaryChoiceUser, so the automatic rule never
// replaces it while the activity stays a member. Validates that activityID is an actual member of the group before
// updating. The primary-sync trigger flips is_group_secondary for the old and
// new primary, so the stored gear totals of their gear are recomputed in the
// same transaction. Gear usage rules and the heatmap rows of the new primary
// are refreshed after commit in the background; the demoted primary keeps its
// rows (see #181).
//
// Returns ErrNotFound when the group does not exist or belongs to another user,
// ErrNotGroupMember when activityID is not a member, and
// ErrFusionOperationInProgress when another fusion operation of the user holds
// the per-user fusion lock.
func (db *DB) SetRecordingGroupPrimary(ctx context.Context, userID, groupID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := lockRecordingGroupForUpdate(ctx, tx, userID, groupID); err != nil {
		return err
	}

	before, err := recordingGroupSecondaryFlags(ctx, tx, groupID)
	if err != nil {
		return err
	}
	if _, ok := before[activityID]; !ok {
		return fmt.Errorf("activity %s in group %s: %w", activityID, groupID, ErrNotGroupMember)
	}

	tag, err := tx.Exec(ctx,
		`UPDATE recording_groups SET primary_activity_id = $2, primary_choice = $4 WHERE id = $1 AND user_id = $3`,
		groupID, activityID, userID, PrimaryChoiceUser,
	)
	if err != nil {
		return fmt.Errorf("set recording group primary: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	after, err := recordingGroupSecondaryFlags(ctx, tx, groupID)
	if err != nil {
		return err
	}
	changed, restored := diffRecordingGroupFlags(before, after)

	targets, err := loadRecordingGroupRefreshTargets(ctx, tx, userID, changed, restored)
	if err != nil {
		return err
	}
	if err := db.refreshRecordingGroupGearOn(ctx, tx, targets); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit set recording group primary: %w", err)
	}

	db.scheduleRecordingGroupRefreshTail(targets)
	return nil
}

// lockRecordingGroupForUpdate takes the per-user fusion advisory lock (the
// same key AddGroupMember, FusionMerge and RevertFusion use), then locks the
// group row and its member activities in id order so concurrent group
// operations cannot deadlock. Returns ErrFusionOperationInProgress on lock
// contention and ErrNotFound when the group does not belong to userID.
func lockRecordingGroupForUpdate(ctx context.Context, tx pgx.Tx, userID, groupID string) error {
	var acquired bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`,
		dbutil.AdvisoryLockKey("fusion:"+userID),
	).Scan(&acquired); err != nil {
		return fmt.Errorf("fusion advisory lock: %w", err)
	}
	if !acquired {
		return ErrFusionOperationInProgress
	}
	return lockOwnedRecordingGroupAndMembersTx(ctx, tx, userID, groupID, false)
}

// LockRecordingGroupForFusionTx takes the owned group row before any member
// activity row. The caller must already hold the per-user fusion lock. Do
// not wait on a member while holding the group: multisport ungroup can hold
// that activity first and need the group when its memberships are removed.
func LockRecordingGroupForFusionTx(ctx context.Context, tx pgx.Tx, userID, groupID string) error {
	return lockOwnedRecordingGroupAndMembersTx(ctx, tx, userID, groupID, true)
}

// LockAdHocFusionSourcesTx takes every affected group lock before any source
// or peer activity lock. Ad-hoc fusion detaches sources, which can dissolve
// their groups. Lock the group rows strongly enough to delete them without
// upgrading against a concurrent join's FK lock. The caller must already hold
// the per-user fusion lock, and roll back on any error.
func LockAdHocFusionSourcesTx(ctx context.Context, tx pgx.Tx, userID string, sourceIDs []string, sourceCount int) error {
	rows, err := tx.Query(ctx, `SELECT g.id::text FROM recording_groups g
		WHERE g.user_id = $1 AND EXISTS (
			SELECT 1 FROM recording_group_members m WHERE m.group_id = g.id AND m.activity_id = ANY($2::uuid[])
		) ORDER BY g.id FOR UPDATE OF g NOWAIT`, userID, sourceIDs)
	if err != nil {
		return fmt.Errorf("lock source recording groups: %w", err)
	}
	groupIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("lock source recording groups: %w", err)
	}

	// Group cleanup can update unselected peers as well as requested sources.
	// Do not wait on any activity while holding its group. FOR UPDATE also
	// fences new membership rows' FK locks until the visibility change commits.
	rows, err = tx.Query(ctx, `SELECT a.id = ANY($2::uuid[]) FROM activities a
		WHERE a.user_id = $1 AND (a.id = ANY($2::uuid[]) OR EXISTS (
			SELECT 1 FROM recording_group_members m WHERE m.activity_id = a.id AND m.group_id = ANY($3::uuid[])
		)) ORDER BY a.id FOR UPDATE OF a NOWAIT`, userID, sourceIDs, groupIDs)
	if err != nil {
		return fmt.Errorf("lock ad-hoc fusion activities: %w", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return fmt.Errorf("lock ad-hoc fusion activities: %w", err)
	}
	lockedSources := 0
	for _, source := range locked {
		if source {
			lockedSources++
		}
	}
	if lockedSources != sourceCount {
		return ErrNotFound
	}

	// At READ COMMITTED, a membership may have committed between the group
	// discovery and the activity locks. Start over rather than take a group
	// lock after taking the activity locks.
	var changed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM recording_group_members m JOIN activities a ON a.id = m.activity_id
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		AND NOT EXISTS (SELECT 1 FROM unnest($3::uuid[]) AS locked(id) WHERE locked.id = m.group_id)
	)`, userID, sourceIDs, groupIDs).Scan(&changed); err != nil {
		return fmt.Errorf("recheck source recording groups: %w", err)
	}
	if changed {
		return ErrFusionSourceGroupChanged
	}
	return nil
}

func lockOwnedRecordingGroupAndMembersTx(ctx context.Context, tx pgx.Tx, userID, groupID string, forFusion bool) error {
	groupLock, memberLock := "FOR UPDATE", "FOR UPDATE OF a"
	if forFusion {
		groupLock, memberLock = "FOR NO KEY UPDATE", "FOR UPDATE OF a NOWAIT"
	}
	var lockedID string
	if err := tx.QueryRow(ctx,
		`SELECT id::text FROM recording_groups WHERE id = $1 AND user_id = $2 `+groupLock,
		groupID, userID,
	).Scan(&lockedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("lock recording group: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		SELECT a.id
		  FROM recording_group_members rgm
		  JOIN activities a ON a.id = rgm.activity_id
		 WHERE rgm.group_id = $1
		   AND a.user_id = $2
		 ORDER BY a.id `+memberLock, groupID, userID); err != nil {
		return fmt.Errorf("lock recording group members: %w", err)
	}
	return nil
}

// recordingGroupSecondaryFlags returns is_group_secondary per member activity.
func recordingGroupSecondaryFlags(ctx context.Context, q Querier, groupID string) (map[string]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id::text, a.is_group_secondary
		  FROM recording_group_members rgm
		  JOIN activities a ON a.id = rgm.activity_id
		 WHERE rgm.group_id = $1`, groupID)
	if err != nil {
		return nil, fmt.Errorf("load recording group secondary flags: %w", err)
	}
	defer rows.Close()
	flags := make(map[string]bool)
	for rows.Next() {
		var id string
		var secondary bool
		if err := rows.Scan(&id, &secondary); err != nil {
			return nil, fmt.Errorf("scan recording group secondary flag: %w", err)
		}
		flags[id] = secondary
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recording group secondary flags: %w", err)
	}
	return flags, nil
}

// DissolveRecordingGroup dissolves a recording group owned by userID by first
// clearing the is_group_secondary flag on all members, then deleting the group.
// Must be done in a transaction: CASCADE delete removes members before the
// trigger can find their IDs to reset the flag.
//
// Fusion candidate pairs between two members of the group are dismissed in the
// same transaction. Otherwise the next fusion queue compute would rebuild the
// group from those pairs; an explicit AddGroupMember still works.
//
// Former secondaries count toward gear usage again, so the stored gear totals
// of their gear are recomputed in the same transaction. Gear usage rules and
// missing heatmap rows are refreshed after commit in the background.
//
// Returns ErrNotFound when the group does not exist or belongs to another user
// and ErrFusionOperationInProgress when another fusion operation of the user
// holds the per-user fusion lock.
func (db *DB) DissolveRecordingGroup(ctx context.Context, userID, groupID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := lockRecordingGroupForUpdate(ctx, tx, userID, groupID); err != nil {
		return err
	}

	formerMembers, err := db.recordingGroupMemberIDs(ctx, tx, groupID)
	if err != nil {
		return err
	}

	// Step 1: Clear is_group_secondary for all current members and remember
	// which of them were secondaries; only those change derived state. The
	// member rows are already locked in id order.
	rows, err := tx.Query(ctx,
		`UPDATE activities a
		    SET is_group_secondary = FALSE
		   FROM recording_group_members rgm
		  WHERE rgm.group_id = $1
		    AND a.id = rgm.activity_id
		    AND a.user_id = $2
		    AND a.is_group_secondary
		 RETURNING a.id::text`,
		groupID, userID,
	)
	if err != nil {
		return fmt.Errorf("clear group secondary flags: %w", err)
	}
	var formerSecondaryIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan former group secondary: %w", err)
		}
		formerSecondaryIDs = append(formerSecondaryIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("clear group secondary flags: %w", err)
	}

	targets, err := loadRecordingGroupRefreshTargets(ctx, tx, userID, formerSecondaryIDs, formerSecondaryIDs)
	if err != nil {
		return err
	}

	// Step 2: Dismiss candidate pairs whose two activities were both members,
	// so clique integration does not recreate the group.
	if _, err := tx.Exec(ctx, `
		UPDATE fusion_candidates fc
		   SET dismissed_at = NOW()
		 WHERE fc.user_id = $2
		   AND fc.dismissed_at IS NULL
		   AND fc.activity_id_a IN (SELECT activity_id FROM recording_group_members WHERE group_id = $1)
		   AND fc.activity_id_b IN (SELECT activity_id FROM recording_group_members WHERE group_id = $1)`,
		groupID, userID,
	); err != nil {
		return fmt.Errorf("dismiss recording group fusion candidates: %w", err)
	}

	// Step 3: Delete the group (CASCADE removes members, trigger won't find IDs anymore).
	tag, err := tx.Exec(ctx,
		`DELETE FROM recording_groups WHERE id = $1 AND user_id = $2`,
		groupID, userID,
	)
	if err != nil {
		return fmt.Errorf("delete recording group: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	// Step 4: Recompute stored gear totals with the cleared flags.
	if err := db.refreshRecordingGroupGearOn(ctx, tx, targets); err != nil {
		return err
	}

	// Step 5: Re-check the former members' totals; group membership is a
	// check input.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, formerMembers, false); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit dissolve recording group: %w", err)
	}

	db.scheduleRecordingGroupRefreshTail(targets)
	db.StartQueuedRecompute(ctx, userID)
	return nil
}

// GetRecordingGroupMembers returns the member details for a recording group.
func (db *DB) GetRecordingGroupMembers(ctx context.Context, groupID string) ([]RecordingGroupMemberDetail, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			rgm.activity_id, rgm.is_fused,
			(SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships WHERE source_id = a.id) AS fusion_source_count,
			(rg.primary_activity_id = rgm.activity_id) AS is_primary,
			`+recordingMemberActivityColumns()+`
		FROM recording_group_members rgm
		JOIN recording_groups rg ON rg.id = rgm.group_id
		JOIN activities a ON a.id = rgm.activity_id
		`+deviceNameJoin+`
		WHERE rgm.group_id = $1
		ORDER BY a.started_at`, groupID)
	if err != nil {
		return nil, fmt.Errorf("query recording group members: %w", err)
	}
	defer rows.Close()

	result := make([]RecordingGroupMemberDetail, 0)
	for rows.Next() {
		var m RecordingGroupMemberDetail
		if err := rows.Scan(
			&m.ActivityID, &m.IsFused, &m.FusionSourceCount, &m.IsPrimary,
			&m.Title, &m.DisplayTitle, &m.TitleAuto, &m.TitleIsManual, &m.StartedAt, &m.SportType, &m.SubType,
			&m.IsElectric, &m.IsIndoor, &m.IsVirtual,
			&m.SourceDevice, &m.Source, &m.RecordingDeviceName, &m.OriginalFileFormat, &m.DistanceM, &m.ElapsedTimeS, &m.TimerTimeS,
			&m.FieldRichness, &m.HasGPS, &m.ElevationGainM, &m.ElevationLossM,
		); err != nil {
			return nil, fmt.Errorf("scan recording group member: %w", err)
		}
		result = append(result, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recording group members: %w", err)
	}
	return result, nil
}

// SetRecordingGroupSportType updates the persisted sport tuple of a recording
// group owned by userID. The caller reconciles the returned members, see
// SetRecordingGroupSportTypeTx.
func (db *DB) SetRecordingGroupSportType(ctx context.Context, userID, groupID string, tuple RecordingGroupSportTuple) (map[string]*model.Activity, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := lockOwnedRecordingGroupAndMembersTx(ctx, tx, userID, groupID, false); err != nil {
		return nil, err
	}
	before, err := db.SetRecordingGroupSportTypeTx(ctx, tx, groupID, tuple)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	db.StartQueuedRecompute(ctx, userID)
	return before, nil
}

// SetRecordingGroupSportTypeTx updates a group's sport tuple and propagates the
// explicit user decision to standalone member activities in the same transaction.
// A multisport container and its individual legs retain their own sport types.
// The sport tuple and the indoor/virtual flags are check inputs of the
// members' totals, so a tuple that sets any of them queues a re-check of the
// members in tx; the caller calls StartQueuedRecompute after the commit.
//
// The caller holds the locks of the group and its members. It returns the
// affected members as they were before the change, so that after the commit
// the caller can bring their heatmap, records and library files in line.
func (db *DB) SetRecordingGroupSportTypeTx(ctx context.Context, tx pgx.Tx, groupID string, tuple RecordingGroupSportTuple) (map[string]*model.Activity, error) {
	var sportTypeArg any
	if tuple.SportType != "" {
		sportTypeArg = tuple.SportType
	}
	tag, err := tx.Exec(ctx,
		`UPDATE recording_groups
		 SET sport_type = COALESCE($2, sport_type),
		     sub_type = CASE WHEN $2 IS NULL THEN sub_type ELSE $3 END,
		     is_electric = COALESCE($4, is_electric),
		     is_indoor = COALESCE($5, is_indoor),
		     is_virtual = COALESCE($6, is_virtual)
		 WHERE id = $1`,
		groupID, sportTypeArg, tuple.SubType, tuple.IsElectric, tuple.IsIndoor, tuple.IsVirtual,
	)
	if err != nil {
		return nil, fmt.Errorf("set recording group sport type: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, fmt.Errorf("set recording group sport type: group %s not found", groupID)
	}

	rows, err := tx.Query(ctx, `
		SELECT a.id::text
		FROM recording_group_members rgm
		JOIN recording_groups rg ON rg.id = rgm.group_id
		JOIN activities a ON a.id = rgm.activity_id AND a.user_id = rg.user_id
		WHERE rgm.group_id = $1 AND a.sport_type <> 'multisport' AND a.parent_id IS NULL`, groupID)
	if err != nil {
		return nil, fmt.Errorf("set recording group sport type: list members: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("set recording group sport type: list members: %w", err)
	}
	before := make(map[string]*model.Activity, len(ids))
	for _, id := range ids {
		if before[id], err = getActivity(ctx, tx, id); err != nil {
			return nil, fmt.Errorf("set recording group sport type: load member: %w", err)
		}
	}

	_, err = tx.Exec(ctx,
		`UPDATE activities a
		 SET sport_type = COALESCE($2, a.sport_type),
		     sub_type = CASE WHEN $2 IS NULL THEN a.sub_type ELSE $3 END,
		     is_electric = COALESCE($4, a.is_electric),
		     is_indoor = COALESCE($5, a.is_indoor),
		     is_virtual = COALESCE($6, a.is_virtual),
		     exclude_from_heatmap = `+HeatmapExclusionSQL("a.", "$6::boolean")+`,
		     sport_type_is_manual = CASE
		       WHEN $2 IS NULL AND $4 IS NULL AND $5 IS NULL AND $6 IS NULL THEN a.sport_type_is_manual
		       ELSE TRUE
		     END,
		     has_edits = CASE
		       WHEN $2 IS NULL AND $4 IS NULL AND $5 IS NULL AND $6 IS NULL THEN a.has_edits
		       ELSE TRUE
		     END,
		     sport_conflict_pending = a.sport_conflict_pending
		       AND $2 IS NULL AND $4 IS NULL AND $5 IS NULL AND $6 IS NULL
		 FROM recording_group_members rgm
		 JOIN recording_groups rg ON rg.id = rgm.group_id
		 WHERE rgm.group_id = $1
		   AND rgm.activity_id = a.id
		   AND rg.user_id = a.user_id
		   AND a.sport_type <> 'multisport'
		   AND a.parent_id IS NULL`,
		groupID, sportTypeArg, tuple.SubType, tuple.IsElectric, tuple.IsIndoor, tuple.IsVirtual,
	)
	if err != nil {
		return nil, fmt.Errorf("set recording group member sport type: %w", err)
	}
	if tuple != (RecordingGroupSportTuple{}) {
		// As with a single activity, any choice answers what is still open.
		if _, err := tx.Exec(ctx,
			`UPDATE import_queue SET status = 'resolved', resolved_at = NOW()
			 WHERE `+openSportQuestionSQL+` AND (user_id, metadata->>'activity_id') IN (
			   SELECT a.user_id, a.id::text FROM recording_group_members rgm
			   JOIN activities a ON a.id = rgm.activity_id
			   WHERE rgm.group_id = $1 AND NOT a.sport_conflict_pending)`, groupID); err != nil {
			return nil, fmt.Errorf("resolve sport questions of recording group: %w", err)
		}
	}
	if tuple.SportType != "" || tuple.IsIndoor != nil || tuple.IsVirtual != nil {
		if _, err := enqueueGroupValueRecheckTx(ctx, tx, groupID); err != nil {
			return nil, err
		}
	}
	return before, nil
}
