package database

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Both the count and every page use the same visible activities. The
// cursor only narrows the page, so the count stays stable across pages.
const activityListScope = `WHERE user_id = $1
	AND parent_id IS NULL
	AND NOT is_group_secondary
	AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)`

type activityListOrder struct {
	column, direction, comparison string
}

func newActivityListOrder(sortBy, sortDir string) activityListOrder {
	// Only these columns may be interpolated into the query.
	switch sortBy {
	case "started_at", "distance_m", "elevation_gain_m", "elapsed_time_s":
	default:
		sortBy = "started_at"
	}
	if sortDir == "asc" {
		return activityListOrder{sortBy, "ASC", ">"}
	}
	return activityListOrder{sortBy, "DESC", "<"}
}

func (o activityListOrder) orderBy() string {
	nulls := ""
	if o.column != "started_at" {
		nulls = " NULLS LAST"
	}
	return fmt.Sprintf("%s %s%s, id %s", o.column, o.direction, nulls, o.direction)
}

// after returns the page boundary and its arguments. A malformed sort
// value or ID starts at the first page. An empty numeric value denotes SQL NULL.
func (o activityListOrder) after(cursor string, next int) (string, []any) {
	if cursor == "" {
		return "", nil
	}
	decoded, err := base64.URLEncoding.DecodeString(cursor)
	if err != nil {
		return "", nil
	}
	value, id, ok := strings.Cut(string(decoded), "|")
	// Cursors always carry a hyphenated UUID, including in the NULL group.
	if !ok || !model.IsCanonicalUUID(id) {
		return "", nil
	}

	pair := fmt.Sprintf("(%s, activities.id) %s ($%d, $%d)", o.column, o.comparison, next, next+1)
	if o.column == "started_at" {
		stamp, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return "", nil
		}
		return "AND " + pair, []any{stamp, id}
	}
	// Numeric columns sort nulls last in both directions. Once inside
	// that group only the ID can advance the cursor.
	if value == "" {
		return fmt.Sprintf("AND %s IS NULL AND activities.id %s $%d", o.column, o.comparison, next), []any{id}
	}
	var number any
	if o.column == "elapsed_time_s" {
		number, err = strconv.ParseInt(value, 10, 32)
	} else {
		number, err = strconv.ParseFloat(value, 64)
	}
	if err != nil {
		return "", nil
	}
	return "AND (" + pair + " OR " + o.column + " IS NULL)", []any{number, id}
}

func (o activityListOrder) cursor(last *model.Activity) string {
	var sortVal string
	switch o.column {
	case "started_at":
		sortVal = last.StartedAt.Format(time.RFC3339Nano)
	case "distance_m":
		if last.DistanceM != nil {
			sortVal = strconv.FormatFloat(*last.DistanceM, 'f', -1, 64)
		}
	case "elevation_gain_m":
		if last.ElevationGainM != nil {
			sortVal = strconv.FormatFloat(*last.ElevationGainM, 'f', -1, 64)
		}
	case "elapsed_time_s":
		if last.ElapsedTimeS != nil {
			sortVal = strconv.Itoa(*last.ElapsedTimeS)
		}
	}

	return base64.URLEncoding.EncodeToString([]byte(sortVal + "|" + last.ID))
}

// MaxActivityListLimit is the longest page of ListActivities. The calendar loads
// a whole year at once.
const MaxActivityListLimit = 2000

func (db *DB) ListActivities(ctx context.Context, userID string, cursor string, limit int, sortBy string, sortDir string, filters model.ActivityFilters) (*model.ActivityList, error) {
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, MaxActivityListLimit)

	order := newActivityListOrder(sortBy, sortDir)
	filterSQL, filterArgs := buildFilterSQL(filters, 1)
	where := activityListScope + " " + filterSQL
	args := append([]any{userID}, filterArgs...)
	var total int
	if err := db.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM activities "+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("count activities: %w", err)
	}

	activityTitleSQL := ActivityDisplayTitleSQL("activities")
	groupMemberTitleSQL := ActivityDisplayTitleSQL("a2")
	selectCols := `activities.id, sport_type, sub_type,
		COALESCE(
			NULLIF(` + activityTitleSQL + `, ''),
			(SELECT NULLIF(` + groupMemberTitleSQL + `, '')
			 FROM recording_group_members rgm2
			 JOIN activities a2 ON a2.id = rgm2.activity_id
			 WHERE rgm2.group_id = rgm.group_id
			   AND rgm2.activity_id != activities.id
			   AND (` + groupMemberTitleSQL + `) != ''
			 LIMIT 1)
		) AS title,
		activities.title_auto,
		COALESCE(activities.title_is_manual, false),
		started_at, distance_m,
		elapsed_time_s, timer_time_s, moving_time_s, elevation_gain_m, elevation_loss_m, is_indoor, is_electric, is_virtual, exclude_from_heatmap, exclude_from_stats, visibility,
		created_at, updated_at, sport_conflict_pending, timezone, rgm.group_id, visited_country_codes`

	boundary, cursorArgs := order.after(cursor, len(args)+1)
	args = append(args, cursorArgs...)
	args = append(args, limit+1)
	query := fmt.Sprintf(`
		SELECT %s
		FROM activities
		LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
		%s
		%s
		ORDER BY %s
		LIMIT $%d`, selectCols, where, boundary, order.orderBy(), len(args))
	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	defer rows.Close()

	var activities []model.Activity
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID, &a.SportType, &a.SubType, &a.Title, &a.TitleAuto, &a.TitleIsManual, &a.StartedAt, &a.DistanceM,
			&a.ElapsedTimeS, &a.TimerTimeS, &a.MovingTimeS, &a.ElevationGainM, &a.ElevationLossM, &a.IsIndoor, &a.IsElectric, &a.IsVirtual, &a.ExcludeFromHeatmap, &a.ExcludeFromStats, &a.Visibility,
			&a.CreatedAt, &a.UpdatedAt, &a.SportConflictPending, &a.Timezone, &a.RecordingGroupID, &a.VisitedCountryCodes,
		); err != nil {
			return nil, fmt.Errorf("scan activity: %w", err)
		}
		a.Tags = []string{}
		a.NeedsClassification = a.SportType == "unknown"
		activities = append(activities, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}

	result := &model.ActivityList{
		Activities: activities,
		Total:      total,
	}
	// Account-wide, so the first page carries it; a follow-up page (with
	// a cursor) does not count again.
	if filters.ValueReview == "open" && cursor == "" {
		n, err := db.CountValueBulkActivities(ctx, ValueBulkSelection{
			UserID:  userID,
			Action:  ValueBulkAcknowledge,
			Metrics: valueMetrics,
		})
		if err != nil {
			return nil, err
		}
		result.ValueReviewOpenAuto = &n
	}

	if len(activities) > limit {
		result.Activities = activities[:limit]
		result.NextCursor = order.cursor(&activities[limit-1])
	}

	if result.Activities == nil {
		result.Activities = []model.Activity{}
	}
	if err := db.addCountedTotals(ctx, userID, result.Activities); err != nil {
		return nil, err
	}

	return result, nil
}

// addCountedTotals sets CountedTotals of the listed activities that have legs. A
// client that adds up the list can then leave out the same legs as the
// statistics. The values include the lifts, like those of the activities.
func (db *DB) addCountedTotals(ctx context.Context, userID string, activities []model.Activity) error {
	listed := make(map[string]*model.Activity, len(activities))
	ids := make([]string, len(activities))
	for i := range activities {
		listed[activities[i].ID], ids[i] = &activities[i], activities[i].ID
	}
	rows, err := db.Pool.Query(ctx, `SELECT a.id::text FROM activities a
		WHERE a.id = ANY($2::uuid[]) AND a.user_id = $1 AND `+multisportParentSQL, userID, ids)
	if err != nil {
		return fmt.Errorf("list activities with legs: %w", err)
	}
	wholes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list activities with legs: %w", err)
	}
	if len(wholes) == 0 {
		return nil
	}
	for _, id := range wholes {
		if a, ok := listed[id]; ok {
			a.CountedTotals = &model.CountedTotals{}
		}
	}
	var filter OutingFilter
	filter.Only(wholes)
	rows, err = db.Pool.Query(ctx, `WITH `+CountedOutingsSQL(CountingTotals, filter)+`
		SELECT id::text, distance_m, elapsed_time_s, moving_time_s, elevation_gain_m FROM outings`, filter.QueryArgs(userID)...)
	if err != nil {
		return fmt.Errorf("counted totals of listed activities: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		totals := model.CountedTotals{Count: 1}
		if err := rows.Scan(&id, &totals.DistanceM, &totals.ElapsedTimeS, &totals.MovingTimeS, &totals.ElevationGainM); err != nil {
			return fmt.Errorf("counted totals of listed activities: %w", err)
		}
		if a, ok := listed[id]; ok {
			a.CountedTotals = &totals
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("counted totals of listed activities: %w", err)
	}
	return nil
}
