package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	// RecordingDeviceNameSQL selects the activity's linked recorder name (alias rd).
	// A stored empty name is distinct from a missing custom name.
	RecordingDeviceNameSQL = "COALESCE(rd.custom_name, rd.product_name)"
	deviceNameSelect       = RecordingDeviceNameSQL + " AS recording_device_name"
	deviceNameJoin         = "LEFT JOIN devices rd ON rd.id = a.recording_device_id"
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
	Timezone            *string   `json:"timezone,omitempty"`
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
	Members       []RecordingGroupMemberDetail `json:"members"`
	SportQuestion *RecordingSportQuestion      `json:"sport_question"`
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
//
// It neither takes the per-user fusion lock nor checks who owns the members;
// the tests set up groups with it. GroupRecordings does both.
func (db *DB) CreateRecordingGroup(ctx context.Context, userID string, memberActivityIDs []string, primaryActivityID string, sportType string) (*RecordingGroup, error) {
	if len(memberActivityIDs) < 2 {
		return nil, fmt.Errorf("recording group requires at least 2 members, got %d", len(memberActivityIDs))
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	groupID, err := createRecordingGroupTx(ctx, tx, userID, memberActivityIDs, primaryActivityID, sportType)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit recording group: %w", err)
	}
	db.StartQueuedRecompute(ctx, userID)
	return db.settledRecordingGroup(ctx, groupID)
}

// settledRecordingGroup returns a group that was just created. The membership
// trigger settles the primary and its origin at commit, so it reads the stored
// state.
func (db *DB) settledRecordingGroup(ctx context.Context, groupID string) (*RecordingGroup, error) {
	stored, err := db.GetRecordingGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, fmt.Errorf("recording group %s dissolved at commit", groupID)
	}
	return stored, nil
}

// createRecordingGroupTx inserts a group with its members in tx, as described
// at CreateRecordingGroup, and queues a re-check of the members' totals. The
// caller calls StartQueuedRecompute for the user after the commit.
func createRecordingGroupTx(ctx context.Context, tx pgx.Tx, userID string, memberActivityIDs []string, primaryActivityID string, sportType string) (string, error) {
	if err := rejectMultisportLegsTx(ctx, tx, memberActivityIDs); err != nil {
		return "", err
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

	err := tx.QueryRow(ctx,
		`INSERT INTO recording_groups (user_id, primary_activity_id, sport_type, primary_choice)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id`,
		userID, primaryArg, sportTypeArg, primaryChoice,
	).Scan(&groupID)
	if err != nil {
		return "", fmt.Errorf("insert recording group: %w", err)
	}

	// Every writer of members inserts them in the same order.
	memberActivityIDs = slices.Sorted(slices.Values(memberActivityIDs))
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
			return "", fmt.Errorf("insert member %d: %w", i, err)
		}
	}
	if err := br.Close(); err != nil {
		return "", fmt.Errorf("close member batch: %w", err)
	}
	// Group membership is a check input of the members' totals.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, memberActivityIDs, false); err != nil {
		return "", err
	}
	return groupID, nil
}

// GetRecordingGroup returns a single recording group by ID, or nil if not found.
func (db *DB) GetRecordingGroup(ctx context.Context, groupID string) (*RecordingGroup, error) {
	return getRecordingGroup(ctx, db.Pool, groupID)
}

func getRecordingGroup(ctx context.Context, q rowQuerier, groupID string) (*RecordingGroup, error) {
	var g RecordingGroup
	err := q.QueryRow(ctx,
		`SELECT id, user_id, primary_activity_id, sport_type, sub_type, is_electric, is_indoor, is_virtual, created_at, confirmed, primary_choice
		 FROM recording_groups WHERE id = $1`,
		groupID,
	).Scan(recordingGroupDest(&g)...)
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
	).Scan(recordingGroupDest(&g)...)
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
		if err := rows.Scan(append([]any{&actID}, recordingGroupDest(&g)...)...); err != nil {
			return nil, fmt.Errorf("scan recording group for activity: %w", err)
		}
		result[actID] = &g
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recording groups for activities: %w", err)
	}
	return result, nil
}

func recordingGroupDest(g *RecordingGroup) []any {
	return []any{
		&g.ID, &g.UserID, &g.PrimaryActivityID, &g.SportType, &g.SubType,
		&g.IsElectric, &g.IsIndoor, &g.IsVirtual, &g.CreatedAt, &g.Confirmed, &g.PrimaryChoice,
	}
}

func recordingMemberDest(m *RecordingGroupMemberDetail) []any {
	return []any{
		&m.ActivityID, &m.IsFused, &m.FusionSourceCount, &m.IsPrimary,
		&m.Title, &m.DisplayTitle, &m.TitleAuto, &m.TitleIsManual, &m.StartedAt, &m.Timezone, &m.SportType, &m.SubType,
		&m.IsElectric, &m.IsIndoor, &m.IsVirtual,
		&m.SourceDevice, &m.Source, &m.RecordingDeviceName, &m.OriginalFileFormat, &m.DistanceM, &m.ElapsedTimeS, &m.TimerTimeS,
		&m.FieldRichness, &m.HasGPS, &m.ElevationGainM, &m.ElevationLossM,
	}
}

// fusionSourceCountSQL counts the merged recordings that the activity `a` went
// into, within the account that owns it. A recording with a count above zero
// cannot be fused again.
const fusionSourceCountSQL = `(SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships WHERE source_id = a.id AND user_id = a.user_id)`

func recordingMemberColumns() string {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	return `rgm.activity_id, rgm.is_fused,
		` + fusionSourceCountSQL + ` AS fusion_source_count,
		(rg.primary_activity_id = rgm.activity_id) AS is_primary,
		a.title, NULLIF(` + activityTitleSQL + `, ''), a.title_auto, COALESCE(a.title_is_manual, false), a.started_at,
		a.timezone, a.sport_type, a.sub_type,
		a.is_electric, a.is_indoor, a.is_virtual,
		a.source_device, a.source, ` + deviceNameSelect + `,
		a.original_file_format, a.distance_m, a.elapsed_time_s, a.timer_time_s,
		` + fieldRichnessExpr + ` AS field_richness,
		a.has_gps, a.elevation_gain_m, a.elevation_loss_m`
}

const recordingMemberJoin = `
		JOIN recording_group_members rgm ON rgm.group_id = rg.id
		JOIN activities a ON a.id = rgm.activity_id AND a.user_id = rg.user_id
		` + deviceNameJoin + ` AND rd.user_id = rg.user_id`

// GetRecordingGroupsForUser limits groups before joining their members.
// A nonpositive limit returns all groups, ignoring offset.
func (db *DB) GetRecordingGroupsForUser(ctx context.Context, userID string, limit, offset int) ([]RecordingGroupWithMembers, error) {
	return db.recordingGroups(ctx, userID, nil, limit, offset)
}

// GetRecordingGroupDetails reads the members and sport question in a single
// snapshot, preserving the chronological member order of the detail view.
func (db *DB) GetRecordingGroupDetails(ctx context.Context, userID, groupID string) (*RecordingGroupWithMembers, error) {
	groups, err := db.recordingGroups(ctx, userID, &groupID, 1, 0)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, ErrNotFound
	}
	return &groups[0], nil
}

func (db *DB) recordingGroups(ctx context.Context, userID string, groupID *string, limit, offset int) ([]RecordingGroupWithMembers, error) {
	var groups []RecordingGroupWithMembers
	err := withUserTx(ctx, db.Pool, userID, requestReadSnapshot, func(tx pgx.Tx) error {
		var err error
		groups, err = recordingGroupsTx(ctx, tx, userID, groupID, limit, offset)
		return err
	})
	return groups, err
}

func recordingGroupsTx(ctx context.Context, tx pgx.Tx, userID string, groupID *string, limit, offset int) ([]RecordingGroupWithMembers, error) {
	var pageSize *int
	if limit > 0 {
		pageSize = &limit
	} else {
		offset = 0
	}
	rows, err := tx.Query(ctx, `
		WITH limited_groups AS (
			SELECT id, user_id, primary_activity_id, sport_type, sub_type, is_electric, is_indoor, is_virtual, created_at, confirmed, primary_choice
			FROM recording_groups WHERE user_id = $1 AND ($4::uuid IS NULL OR id = $4)
			ORDER BY created_at DESC, id LIMIT $2 OFFSET $3
		)
		SELECT rg.id, rg.user_id, rg.primary_activity_id, rg.sport_type, rg.sub_type, rg.is_electric, rg.is_indoor, rg.is_virtual,
			rg.created_at, rg.confirmed, rg.primary_choice, `+recordingMemberColumns()+`
		FROM limited_groups rg `+recordingMemberJoin+`
		ORDER BY rg.created_at DESC, rg.id, CASE WHEN $4 IS NOT NULL THEN a.started_at END, rgm.activity_id`,
		userID, pageSize, offset, groupID)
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
		dest := append(recordingGroupDest(&g), recordingMemberDest(&member)...)
		if err := rows.Scan(dest...); err != nil {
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

	sports, err := loadRecordingSports(ctx, tx, userID, groupOrder)
	if err != nil {
		return nil, err
	}
	result := make([]RecordingGroupWithMembers, 0, len(groupOrder))
	for _, id := range groupOrder {
		groupMap[id].SportQuestion = sports[id].question()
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
// alone.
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

// AddRecordingGroupMemberTx inserts a non-fused member inside an existing TX
// and queues a re-check of the group's members in it. The caller owns the TX
// and is responsible for Commit/Rollback, and calls StartQueuedRecompute
// for the user after the commit.
func (db *DB) AddRecordingGroupMemberTx(ctx context.Context, tx pgx.Tx, groupID, activityID string) error {
	return db.addMemberTx(ctx, tx, groupID, activityID, recordingMemberOrigin{})
}

// A split keeps the source's comparison and sport origin. An implicit
// fusion also inherits the comparison, but marks the result manual for
// reprocessing and therefore supplies its own refinement eligibility.
type recordingMemberOrigin struct {
	fused    bool
	sourceID *string
	fromRule *bool
}

// addMemberTx inserts a member, marked as fused or not. Group
// membership is a check input of the members' totals, so it queues a
// re-check of the members (the new one included) in tx.
// The caller owns the TX and is responsible for Commit/Rollback.
func (db *DB) addMemberTx(ctx context.Context, tx pgx.Tx, groupID, activityID string, origin recordingMemberOrigin) error {
	if err := insertMemberTx(ctx, tx, groupID, activityID, origin); err != nil {
		return err
	}
	_, err := enqueueGroupValueRecheckTx(ctx, tx, groupID)
	return err
}

func insertMemberTx(ctx context.Context, tx pgx.Tx, groupID, activityID string, origin recordingMemberOrigin) error {
	if err := rejectMultisportLegsTx(ctx, tx, []string{activityID}); err != nil {
		return err
	}
	// Copy even a missing or superseded snapshot. An explicit fusion
	// choice was applied before this member was inserted.
	query := `INSERT INTO recording_group_members (group_id, activity_id, is_fused, sport_sync, sport_from_rule, sport_baseline)
		SELECT $1, a.id, $3, COALESCE(p.sport_sync, CASE WHEN $3 THEN 'matched' ELSE 'new' END),
			COALESCE($5,p.sport_from_rule,false),
			CASE WHEN p.activity_id IS NOT NULL THEN p.sport_baseline WHEN $3 THEN ` + recordingSportSnapshot + ` END
		FROM activities a JOIN recording_groups g ON g.id=$1 AND g.user_id=a.user_id
		LEFT JOIN recording_group_members p ON p.group_id=g.id AND p.activity_id=$4
		WHERE a.id=$2 AND ($4 IS NULL OR p.activity_id IS NOT NULL)`
	tag, err := tx.Exec(ctx, query, groupID, activityID, origin.fused, origin.sourceID, origin.fromRule)
	if err != nil {
		return fmt.Errorf("add recording group member (tx): %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("add recording group member (tx): no rows affected")
	}
	return nil
}

// AddRecordingGroupMemberFusedTx inserts a fused member inside an existing TX
// and queues a re-check of the group's members in it. The caller owns the TX
// and is responsible for Commit/Rollback, and calls StartQueuedRecompute
// for the user after the commit.
func (db *DB) AddRecordingGroupMemberFusedTx(ctx context.Context, tx pgx.Tx, groupID, activityID string, inherited *FusionGroupSport) error {
	origin := recordingMemberOrigin{fused: true}
	if inherited != nil {
		origin.sourceID, origin.fromRule = &inherited.primaryID, &inherited.fromRule
	}
	return db.addMemberTx(ctx, tx, groupID, activityID, origin)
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
// replaces it while the activity stays a member.
//
// Returns the errors of changeRecordingGroupPrimary, and ErrNotGroupMember when
// activityID is not a member.
func (db *DB) SetRecordingGroupPrimary(ctx context.Context, userID, groupID, activityID string) error {
	return db.changeRecordingGroupPrimary(ctx, userID, groupID, func(tx pgx.Tx) error {
		members, err := db.recordingGroupMemberIDs(ctx, tx, groupID)
		if err != nil {
			return err
		}
		if !slices.Contains(members, activityID) {
			return fmt.Errorf("activity %s in group %s: %w", activityID, groupID, ErrNotGroupMember)
		}
		_, err = tx.Exec(ctx,
			`UPDATE recording_groups SET primary_activity_id = $2, primary_choice = $3 WHERE id = $1`,
			groupID, activityID, PrimaryChoiceUser)
		return err
	})
}

// SetRecordingGroupPrimaryAuto hands the choice of the primary activity of a
// recording group owned by userID back to the automatic rule. The rule chooses
// from the current members right away and again whenever one joins or leaves.
//
// Returns the errors of changeRecordingGroupPrimary.
func (db *DB) SetRecordingGroupPrimaryAuto(ctx context.Context, userID, groupID string) error {
	return db.changeRecordingGroupPrimary(ctx, userID, groupID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE recording_groups
			   SET primary_activity_id = fn_recording_group_pick_primary(
			           (SELECT array_agg(activity_id) FROM recording_group_members WHERE group_id = $1)),
			       primary_choice = $2
			 WHERE id = $1`, groupID, PrimaryChoiceAuto)
		return err
	})
}

// changeRecordingGroupPrimary locks a recording group owned by userID and runs
// change, which stores a new primary. The primary-sync trigger flips
// is_group_secondary for the old and new primary; the counting refresh follows
// up on that after the commit. The demoted primary keeps its heatmap rows (see
// #181).
//
// Returns ErrNotFound when the group does not exist or belongs to another user
// and ErrFusionOperationInProgress when another fusion operation of the user
// holds the per-user fusion lock.
func (db *DB) changeRecordingGroupPrimary(ctx context.Context, userID, groupID string, change func(tx pgx.Tx) error) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := lockRecordingGroupForUpdate(ctx, tx, userID, groupID); err != nil {
		return err
	}

	if err := change(tx); err != nil {
		return fmt.Errorf("set recording group primary: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit set recording group primary: %w", err)
	}

	db.StartCountingRefresh(ctx, userID)
	return nil
}

// lockRecordingGroupForUpdate takes the per-user fusion lock, then locks the
// group row and its member activities in id order so concurrent group
// operations cannot deadlock. Returns ErrFusionOperationInProgress on lock
// contention and ErrNotFound when the group does not belong to userID.
func lockRecordingGroupForUpdate(ctx context.Context, tx pgx.Tx, userID, groupID string) error {
	if err := requireFusionLockTx(ctx, tx, userID); err != nil {
		return err
	}
	return lockOwnedRecordingGroupAndMembersTx(ctx, tx, userID, groupID)
}

// LockRecordingGroupForFusionTx takes the owned group row before any member
// activity row. The caller must already hold the per-user fusion lock. Do
// not wait on a member while holding the group: multisport ungroup can hold
// that activity first and need the group when its memberships are removed.
func LockRecordingGroupForFusionTx(ctx context.Context, tx pgx.Tx, userID, groupID string) error {
	groups := []string{groupID}
	if err := lockOwnedRecordingGroupsTx(ctx, tx, userID, groups, "FOR UPDATE NOWAIT"); err != nil {
		return err
	}
	_, err := lockCurrentMembersTx(ctx, tx, userID, groups, nil)
	return err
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

func lockOwnedRecordingGroupAndMembersTx(ctx context.Context, tx pgx.Tx, userID, groupID string, joining ...string) error {
	groups := []string{groupID}
	if err := lockOwnedRecordingGroupsTx(ctx, tx, userID, groups, "FOR UPDATE"); err != nil {
		return err
	}
	return lockRecordingGroupActivitiesTx(ctx, tx, userID, groups, joining, "FOR UPDATE OF a")
}

// Lock groups before reading their members. FOR UPDATE also excludes a
// concurrent membership insert through its foreign key.
func lockOwnedRecordingGroupsTx(ctx context.Context, tx pgx.Tx, userID string, groups []string, lock string) error {
	tag, err := tx.Exec(ctx, `SELECT id FROM recording_groups
		WHERE id = ANY($1::uuid[]) AND user_id = $2 ORDER BY id `+lock, groups, userID)
	if err != nil {
		return fmt.Errorf("lock recording groups: %w", err)
	}
	if tag.RowsAffected() != int64(len(groups)) {
		return ErrNotFound
	}
	return nil
}

func lockRecordingGroupActivitiesTx(ctx context.Context, tx pgx.Tx, userID string, groups, joining []string, memberLock string) error {
	// The primary choice at commit may update every member, including new
	// ones. Lock them together in the same order as tag edits. A recording
	// already in the group still counts once towards the ownership check.
	var owned int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE candidate) FROM (
			SELECT a.id = ANY($3::uuid[]) AS candidate
			  FROM activities a
			 WHERE a.user_id = $2 AND a.id = ANY(ARRAY(
				SELECT activity_id FROM recording_group_members WHERE group_id = ANY($1::uuid[])
				UNION ALL SELECT unnest($3::uuid[])
			 ))
			 ORDER BY a.id `+memberLock+`
		) locked`, groups, userID, joining).Scan(&owned); err != nil {
		return fmt.Errorf("lock recording group members: %w", err)
	}
	if owned != len(joining) {
		return ErrActivityNotFound
	}
	return nil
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
// Former secondaries count again; the counting refresh updates the stored
// results after the commit.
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

	// Step 1: Clear is_group_secondary for all current members. Their rows are
	// already locked in id order.
	if _, err := tx.Exec(ctx,
		`UPDATE activities a
		    SET is_group_secondary = FALSE
		   FROM recording_group_members rgm
		  WHERE rgm.group_id = $1
		    AND a.id = rgm.activity_id
		    AND a.user_id = $2
		    AND a.is_group_secondary`,
		groupID, userID,
	); err != nil {
		return fmt.Errorf("clear group secondary flags: %w", err)
	}

	// Step 2: Dismiss candidate pairs whose two activities were both members,
	// so clique integration does not recreate the group.
	if err := DismissFusionCandidates(ctx, tx, userID, formerMembers); err != nil {
		return err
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

	// Step 4: Re-check the former members' totals; group membership is a
	// check input.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, formerMembers, false); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit dissolve recording group: %w", err)
	}

	db.StartQueuedRecompute(ctx, userID)
	return nil
}

// GetRecordingGroupMembers returns the member details for a recording group.
func (db *DB) GetRecordingGroupMembers(ctx context.Context, groupID string) ([]RecordingGroupMemberDetail, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+recordingMemberColumns()+`
		FROM recording_groups rg `+recordingMemberJoin+`
		WHERE rg.id = $1 ORDER BY a.started_at`, groupID)
	if err != nil {
		return nil, fmt.Errorf("query recording group members: %w", err)
	}
	defer rows.Close()

	result := make([]RecordingGroupMemberDetail, 0)
	for rows.Next() {
		var m RecordingGroupMemberDetail
		if err := rows.Scan(recordingMemberDest(&m)...); err != nil {
			return nil, fmt.Errorf("scan recording group member: %w", err)
		}
		result = append(result, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recording group members: %w", err)
	}
	return result, nil
}

// SetRecordingGroupSportType returns the activities queued for refresh.
func (db *DB) SetRecordingGroupSportType(ctx context.Context, userID, groupID string, tuple RecordingGroupSportTuple) ([]string, error) {
	var changed []string
	err := db.changeGroupSport(ctx, userID, groupID, func(tx pgx.Tx) error {
		var err error
		changed, err = db.SetRecordingGroupSportTypeTx(ctx, tx, groupID, tuple)
		return err
	})
	if err != nil {
		return nil, err
	}
	// The request refreshes the changed recordings before it answers. A job
	// started now would take some of them away from it.
	db.startRecomputeJobs(ctx, userID)
	return changed, nil
}

func (db *DB) changeGroupSport(ctx context.Context, userID, groupID string, change func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockGroupSportTx(ctx, tx, userID, groupID); err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		return FinishGroupSportTx(ctx, tx, userID)
	})
	if IsRecordingGroupBusy(err) {
		return ErrFusionOperationInProgress
	}
	return err
}

func lockGroupSportTx(ctx context.Context, tx pgx.Tx, userID, groupID string) error {
	if err := LockSportChoiceTx(ctx, tx, userID); err != nil {
		return err
	}
	if err := requireFusionLockTx(ctx, tx, userID); err != nil {
		return err
	}
	return LockRecordingGroupForFusionTx(ctx, tx, userID, groupID)
}

func FinishGroupSportTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
		return err
	}
	return CheckGroupRestoreTx(ctx, tx, userID)
}

// SetRecordingGroupSportTypeTx records a choice while the caller holds the
// group and member locks. Older clients also send virtual status. It belongs
// to the recording, so neither the group nor another member inherits it.
func (db *DB) SetRecordingGroupSportTypeTx(ctx context.Context, tx pgx.Tx, groupID string, tuple RecordingGroupSportTuple) ([]string, error) {
	if tuple.SportType == "" && tuple.IsElectric == nil && tuple.IsIndoor == nil {
		return nil, nil
	}
	stored, err := groupChoiceForArrivalsTx(ctx, tx, groupID, tuple)
	if err != nil {
		return nil, err
	}
	var userID string
	if tuple.SportType == "" {
		// Mentioning sport_type in SET would signal a legacy sport choice.
		err = tx.QueryRow(ctx, `UPDATE recording_groups SET
			is_electric=COALESCE($2,is_electric),is_indoor=COALESCE($3,is_indoor)
			WHERE id=$1 RETURNING user_id::text`, groupID, tuple.IsElectric, tuple.IsIndoor).Scan(&userID)
	} else {
		err = tx.QueryRow(ctx, `UPDATE recording_groups SET
			sport_type=$2,sub_type=$3,is_electric=COALESCE($4,is_electric),is_indoor=COALESCE($5,is_indoor),
			sport_choice='chosen',sport_attempts=0,sport_retry_at=NULL
			WHERE id=$1 RETURNING user_id::text`,
			groupID, stored.SportType, stored.SubType, stored.IsElectric, stored.IsIndoor).Scan(&userID)
	}
	if err != nil {
		return nil, fmt.Errorf("set recording group sport type: %w", err)
	}
	return applyGroupChoiceTx(ctx, tx, userID, groupID, tuple, false)
}

const recordingSportSnapshot = `public.recording_sport_snapshot(a.sport_type,a.sub_type,a.is_electric,a.is_indoor)`
const comparableRecording = `a.sport_type <> 'multisport' AND ` + multisportParentIDSQL + ` IS NULL`

// A later arrival inherits the decision, including answers to import
// questions. Never reapply it to a recording already in the group.
func applyGroupChoiceTx(ctx context.Context, tx pgx.Tx, userID, groupID string, tuple RecordingGroupSportTuple, arrivalsOnly bool) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT a.id::text FROM recording_group_members m
		JOIN activities a ON a.id=m.activity_id AND a.user_id=$1
		WHERE m.group_id=$2 AND (NOT $3 OR m.sport_sync='new') AND `+comparableRecording+` ORDER BY a.id`,
		userID, groupID, arrivalsOnly)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, id := range ids {
		queued, err := writeMemberSportTx(ctx, tx, userID, id, tuple, true)
		if err != nil {
			return nil, err
		}
		if queued {
			changed = append(changed, id)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE import_queue SET status='resolved',resolved_at=now()
		WHERE user_id=$1 AND `+openSportQuestionSQL+` AND metadata->>'activity_id'=ANY($2::text[])`, userID, ids); err != nil {
		return nil, fmt.Errorf("resolve sport questions of recording group: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE recording_group_members m SET
		sport_sync=CASE WHEN $3 THEN 'matched' ELSE m.sport_sync END,
		sport_from_rule=false, sport_baseline=CASE WHEN $3 THEN `+recordingSportSnapshot+` ELSE m.sport_baseline END
		FROM activities a WHERE m.group_id=$1 AND (NOT $2 OR m.sport_sync='new')
			AND a.id=m.activity_id AND a.user_id=$4`, groupID, arrivalsOnly, tuple.SportType != "", userID); err != nil {
		return nil, err
	}
	if tuple.SportType != "" || tuple.IsIndoor != nil {
		if _, err := enqueueGroupValueRecheckTx(ctx, tx, groupID); err != nil {
			return nil, err
		}
	}
	return changed, nil
}

// Both a refinement and a user choice survive reprocessing. Only the choice
// is an edit and answers import questions. Callers recheck the group once.
func writeMemberSportTx(ctx context.Context, tx pgx.Tx, userID, id string, tuple RecordingGroupSportTuple, chosen bool) (bool, error) {
	before, err := getActivity(ctx, tx, id)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE activities a SET
		sport_type=COALESCE($3,a.sport_type),
		sub_type=CASE WHEN $3 IS NULL THEN a.sub_type ELSE $4 END,
		is_electric=COALESCE($5,a.is_electric),is_indoor=COALESCE($6,a.is_indoor),
		sport_type_is_manual=true,has_edits=a.has_edits OR $7,
		sport_conflict_pending=a.sport_conflict_pending AND NOT $7
		WHERE a.user_id=$1 AND a.id=$2 AND `+comparableRecording,
		userID, id, nullString(tuple.SportType), tuple.SubType, tuple.IsElectric, tuple.IsIndoor, chosen)
	if err != nil {
		return false, fmt.Errorf("set member sport: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return false, ErrRecordingGroupsChanged
	}
	after, err := getActivity(ctx, tx, id)
	if err != nil {
		return false, err
	}
	return queueSportChangeTx(ctx, tx, before, after, false)
}
