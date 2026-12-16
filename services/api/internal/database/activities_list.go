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

// allowedSortColumns maps allowed sort_by parameter values to SQL column names.
var allowedSortColumns = map[string]string{
	"started_at":       "started_at",
	"distance_m":       "distance_m",
	"elevation_gain_m": "elevation_gain_m",
	"elapsed_time_s":   "elapsed_time_s",
}

func (db *DB) ListActivities(ctx context.Context, userID string, cursor string, limit int, sortBy string, sortDir string, filters model.ActivityFilters) (*model.ActivityList, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	// Validate sort parameters
	sqlCol, ok := allowedSortColumns[sortBy]
	if !ok {
		sortBy = "started_at"
		sqlCol = "started_at"
	}
	if sortDir != "asc" && sortDir != "desc" {
		sortDir = "desc"
	}

	// Determine comparison operator for cursor-based pagination.
	// DESC order: we want rows "less than" the cursor value → use <
	// ASC order: we want rows "greater than" the cursor value → use >
	cmpOp := "<"
	if sortDir == "asc" {
		cmpOp = ">"
	}

	// Parse cursor: base64(sortValue|id)
	// For started_at: sortValue is RFC3339Nano timestamp
	// For numeric columns: sortValue is the string representation of the number
	var cursorSortVal string
	var cursorID string
	hasCursor := false

	if cursor != "" {
		decoded, err := base64.URLEncoding.DecodeString(cursor)
		if err == nil {
			parts := strings.SplitN(string(decoded), "|", 2)
			if len(parts) == 2 {
				cursorSortVal = parts[0]
				cursorID = parts[1]
				hasCursor = true
			}
		}
	}

	var rows pgx.Rows
	var err error

	// Count with filters: $1 = userID, filter args start at $1
	countFilterSQL, countFilterArgs := buildFilterSQL(filters, 1)
	countArgs := []any{userID}
	countArgs = append(countArgs, countFilterArgs...)

	var total int
	if err := db.Pool.QueryRow(ctx,
		fmt.Sprintf(`SELECT COUNT(*) FROM activities WHERE user_id = $1 AND parent_id IS NULL AND NOT is_group_secondary AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id) %s`, countFilterSQL), countArgs...,
	).Scan(&total); err != nil {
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
		elapsed_time_s, elevation_gain_m, elevation_loss_m, is_indoor, is_electric, is_virtual, exclude_from_heatmap, exclude_from_stats, visibility,
		created_at, updated_at, sport_conflict_pending, timezone, rgm.group_id, visited_country_codes`

	// Build ORDER BY: primary sort column + tiebreaker id (same direction)
	orderClause := fmt.Sprintf("%s %s, id %s", sqlCol, strings.ToUpper(sortDir), strings.ToUpper(sortDir))

	// For nullable numeric columns, push NULLs to the end regardless of sort direction.
	// DESC → NULLS LAST (default for DESC, but be explicit)
	// ASC  → NULLS LAST (override default which is NULLS FIRST for ASC)
	if sqlCol != "started_at" {
		orderClause = fmt.Sprintf("%s %s NULLS LAST, id %s", sqlCol, strings.ToUpper(sortDir), strings.ToUpper(sortDir))
	}

	if hasCursor {
		if sortBy == "started_at" {
			// Parse cursor value as time
			cursorTime, parseErr := time.Parse(time.RFC3339Nano, cursorSortVal)
			if parseErr != nil {
				// Invalid cursor, fall through to no-cursor path
				hasCursor = false
			} else {
				// Base args: $1=userID, $2=cursorTime, $3=cursorID, then filters, then limit
				filterSQL, filterArgs := buildFilterSQL(filters, 3)
				allArgs := []any{userID, cursorTime, cursorID}
				allArgs = append(allArgs, filterArgs...)
				limitIdx := len(allArgs) + 1
				allArgs = append(allArgs, limit+1)

				query := fmt.Sprintf(`
					SELECT %s
					FROM activities
					LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
					WHERE user_id = $1
						AND parent_id IS NULL
						AND NOT is_group_secondary
						AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
						AND (%s, activities.id) %s ($2, $3)
						%s
					ORDER BY %s
					LIMIT $%d`, selectCols, sqlCol, cmpOp, filterSQL, orderClause, limitIdx)
				rows, err = db.Pool.Query(ctx, query, allArgs...)
			}
		} else if cursorSortVal == "" {
			// NULL cursor: the sort column was NULL for the last item.
			// Base args: $1=userID, $2=cursorID, then filters, then limit
			filterSQL, filterArgs := buildFilterSQL(filters, 2)
			allArgs := []any{userID, cursorID}
			allArgs = append(allArgs, filterArgs...)
			limitIdx := len(allArgs) + 1
			allArgs = append(allArgs, limit+1)

			query := fmt.Sprintf(`
				SELECT %s
				FROM activities
				LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
				WHERE user_id = $1
					AND parent_id IS NULL
					AND NOT is_group_secondary
					AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
					AND %s IS NULL
					AND activities.id %s $2
					%s
				ORDER BY %s
				LIMIT $%d`, selectCols, sqlCol, cmpOp, filterSQL, orderClause, limitIdx)
			rows, err = db.Pool.Query(ctx, query, allArgs...)
		} else {
			// Numeric column: parse as float64
			cursorNum, parseErr := strconv.ParseFloat(cursorSortVal, 64)
			if parseErr != nil {
				hasCursor = false
			} else {
				// Base args: $1=userID, $2=cursorNum, $3=cursorID, then filters, then limit
				filterSQL, filterArgs := buildFilterSQL(filters, 3)
				allArgs := []any{userID, cursorNum, cursorID}
				allArgs = append(allArgs, filterArgs...)
				limitIdx := len(allArgs) + 1
				allArgs = append(allArgs, limit+1)

				nullClause := fmt.Sprintf(`AND ((%s, activities.id) %s ($2, $3) OR %s IS NULL)`, sqlCol, cmpOp, sqlCol)
				query := fmt.Sprintf(`
					SELECT %s
					FROM activities
					LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
					WHERE user_id = $1
						AND parent_id IS NULL
						AND NOT is_group_secondary
						AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
						%s
						%s
					ORDER BY %s
					LIMIT $%d`, selectCols, nullClause, filterSQL, orderClause, limitIdx)
				rows, err = db.Pool.Query(ctx, query, allArgs...)
			}
		}
	}

	if !hasCursor {
		// Base args: $1=userID, then filters, then limit
		filterSQL, filterArgs := buildFilterSQL(filters, 1)
		allArgs := []any{userID}
		allArgs = append(allArgs, filterArgs...)
		limitIdx := len(allArgs) + 1
		allArgs = append(allArgs, limit+1)

		query := fmt.Sprintf(`
			SELECT %s
			FROM activities
			LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
			WHERE user_id = $1
			AND parent_id IS NULL
			AND NOT is_group_secondary
			AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
			%s
			ORDER BY %s
			LIMIT $%d`, selectCols, filterSQL, orderClause, limitIdx)
		rows, err = db.Pool.Query(ctx, query, allArgs...)
	}

	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	defer rows.Close()

	var activities []model.Activity
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID, &a.SportType, &a.SubType, &a.Title, &a.TitleAuto, &a.TitleIsManual, &a.StartedAt, &a.DistanceM,
			&a.ElapsedTimeS, &a.ElevationGainM, &a.ElevationLossM, &a.IsIndoor, &a.IsElectric, &a.IsVirtual, &a.ExcludeFromHeatmap, &a.ExcludeFromStats, &a.Visibility,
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
		last := activities[limit-1]

		// Build cursor value based on sort column
		var sortVal string
		switch sortBy {
		case "started_at":
			sortVal = last.StartedAt.Format(time.RFC3339Nano)
		case "distance_m":
			if last.DistanceM != nil {
				sortVal = strconv.FormatFloat(*last.DistanceM, 'f', -1, 64)
			} else {
				sortVal = ""
			}
		case "elevation_gain_m":
			if last.ElevationGainM != nil {
				sortVal = strconv.FormatFloat(*last.ElevationGainM, 'f', -1, 64)
			} else {
				sortVal = ""
			}
		case "elapsed_time_s":
			if last.ElapsedTimeS != nil {
				sortVal = strconv.Itoa(*last.ElapsedTimeS)
			} else {
				sortVal = ""
			}
		}

		cursorStr := sortVal + "|" + last.ID
		result.NextCursor = base64.URLEncoding.EncodeToString([]byte(cursorStr))
	}

	if result.Activities == nil {
		result.Activities = []model.Activity{}
	}

	return result, nil
}
