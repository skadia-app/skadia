package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type resolveEntityArgs struct {
	EntityType string `json:"entity_type"`
	Query      string `json:"query"`
	Limit      *int   `json:"limit,omitempty"`
}

type findGearArgs struct {
	Query          string `json:"query"`
	Type           string `json:"type,omitempty"`
	IncludeRetired bool   `json:"include_retired,omitempty"`
	Limit          *int   `json:"limit,omitempty"`
}

type backgroundJobStatusArgs struct {
	JobID string `json:"job_id"`
}

func EntityTools() []*Tool {
	return []*Tool{
		ResolveEntityTool(),
		ListAutomationRulesTool(),
		ListTagsTool(),
		FindGearTool(),
		GetBackgroundJobStatusTool(),
	}
}

func RegisterEntityTools(reg *Registry) {
	for _, tool := range EntityTools() {
		reg.Register(tool)
	}
}

func ResolveEntityTool() *Tool {
	return &Tool{
		Name:  "resolve_entity",
		Group: GroupOther,
		Rights: ToolRights{Property: "entity_type", ByValue: map[string]agent.ReadScope{
			"activity": agent.ScopeActivities,
			"segment":  agent.ScopeActivities,
			"gear":     agent.ScopeGear,
			"tag":      agent.ScopeTags,
			"route":    agent.ScopeRoutes,
		}},
		// Worst case is a segment name; ForeignTextFor narrows other entity types.
		ForeignText:    ForeignTextExternal,
		ForeignTextFor: resolveEntityForeignText,
		Description:    "Find IDs by literal substring. Both activity titles, alternate in matched_title. Activity distance excludes lifts.",
		InputSchema:    json.RawMessage(`{"type":"object","required":["entity_type","query"],"properties":{"entity_type":{"type":"string","enum":["activity","gear","tag","route","segment"]},"query":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:     PermissionRead,
		IsUserOwned:    true,
		ExecuteRead:    executeResolveEntity,
	}
}

func FindGearTool() *Tool {
	return &Tool{
		Name:                "find_gear",
		Group:               GroupGear,
		Rights:              rightsIn(agent.ScopeGear),
		ForeignText:         ForeignTextSuggestedGear,
		Description:         "Find user-owned gear by name and optional type, returning IDs suitable for gear write tools.",
		ExternalDescription: "Find user-owned gear by name and optional type. The IDs fit the other gear tools.",
		InputSchema:         json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string","minLength":1},"type":{"type":"string"},"include_retired":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:          PermissionRead,
		IsUserOwned:         true,
		ExecuteRead:         executeFindGear,
	}
}

func GetBackgroundJobStatusTool() *Tool {
	return &Tool{
		Name:                "get_background_job_status",
		Group:               GroupActivities,
		Rights:              rightsIn(agent.ScopeActivities),
		ForeignText:         ForeignTextNone,
		Description:         "Read the status of a user-owned background job by ID.",
		ExternalDescription: "Read the status, progress and times of a background job by its job_id.",
		InputSchema:         json.RawMessage(`{"type":"object","required":["job_id"],"properties":{"job_id":{"type":"string","format":"uuid"}},"additionalProperties":false}`),
		Permission:          PermissionRead,
		IsUserOwned:         true,
		ExecuteRead:         executeGetBackgroundJobStatus,
	}
}

func executeResolveEntity(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args resolveEntityArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode resolve_entity args: %w", err)
	}
	limit := boundedLimit(args.Limit, 10, 20)
	name := strings.TrimSpace(args.Query)
	query := "%" + database.EscapeLike(name) + "%"
	var sql string
	var params []any
	switch args.EntityType {
	case "activity":
		rows, err := resolveActivity(ctx, deps, userID, query, limit)
		return entityMatches(args.EntityType, name, rows), err
	case "gear":
		sql = `
			SELECT id::text, name, 'gear' AS entity_type, type, status, is_retired, ` + workshop.ProposalStatusSQL("") + ` AS review_status
			FROM gear
			WHERE user_id = $1 AND ` + workshop.NotConvertedSQL + ` AND name ILIKE $2
			ORDER BY is_retired ASC, name ASC
			LIMIT $3`
		params = []any{userID, query, limit}
	case "tag":
		sql = `
			WITH matches AS MATERIALIZED (
				SELECT id, name, category
				FROM tags
				WHERE user_id = $1 AND name ILIKE $2
				ORDER BY name ASC
				LIMIT $3
			), counts AS MATERIALIZED (` + database.TagActivityCountsSQL("$1", "SELECT id FROM matches") + `)
			SELECT m.id::text, m.name, 'tag' AS entity_type, m.category, COALESCE(counts.activity_count, 0) AS activity_count
			FROM matches m
			LEFT JOIN counts ON counts.tag_id = m.id
			ORDER BY m.name ASC`
		params = []any{userID, query, limit}
	case "route":
		sql = `
			SELECT id::text, name, 'route' AS entity_type, sport_type, sub_type, total_distance_m AS distance_m
			FROM planned_routes
			WHERE user_id = $1 AND name ILIKE $2
			ORDER BY updated_at DESC
			LIMIT $3`
		params = []any{userID, query, limit}
	case "segment":
		sql = resolveSegmentEntitySQL()
		params = []any{query, limit}
	default:
		return nil, fmt.Errorf("unsupported entity_type: %s", args.EntityType)
	}
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil {
		return nil, err
	}
	if args.EntityType == "gear" {
		dropMissingProposal(rows...)
	}
	return entityMatches(args.EntityType, name, rows), nil
}

func entityMatches(entityType, query string, rows []map[string]any) map[string]any {
	return map[string]any{"entity_type": entityType, "query": query, "matches": rows, "count": len(rows)}
}

func resolveActivity(ctx context.Context, deps *Deps, userID, pattern string, limit int) ([]map[string]any, error) {
	params := []any{userID, pattern, limit}
	var rows []map[string]any
	err := withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		localDay := cal.RecordingDayJoinSQL(&params)
		var err error
		rows, err = statisticsRows(ctx, tx, `
			SELECT a.id::text, `+titleColumns("$2", "")+`, 'activity' AS entity_type,
			       a.started_at, to_char(local_day, 'YYYY-MM-DD') AS local_date, a.sport_type, `+activityDistance+`
			FROM activities a `+activityNetJoin+localDay+`
			WHERE a.user_id = $1 AND `+ownTitleMatches("$2")+`
			  AND `+database.VisibleActivitySQL()+`
			ORDER BY a.started_at DESC
			LIMIT $3`, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		row["name"] = row["title"]
		if row["name"] == "" {
			row["name"] = row["sport_type"]
		}
		delete(row, "title")
	}
	return rows, nil
}

func resolveSegmentEntitySQL() string {
	return `
		SELECT s.id::text, s.name, 'segment' AS entity_type, s.sport_group, s.distance_m, s.effort_count
		FROM segments s
		WHERE s.name ILIKE $1
		  AND ` + database.VisibleSegmentAccessForCurrentUserSQL("s") + `
		ORDER BY effort_count DESC NULLS LAST, name ASC
		LIMIT $2`
}

func executeFindGear(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args findGearArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode find_gear args: %w", err)
	}
	limit := boundedLimit(args.Limit, 10, 20)
	sql := `
		SELECT id::text, name, type, scope, status, is_retired,
		       total_distance_m, total_time_s, total_activities, ` + workshop.ProposalStatusSQL("") + ` AS review_status
		FROM gear
		WHERE user_id = $1 AND ` + workshop.NotConvertedSQL + `
		  AND name ILIKE $2
		  AND ($3 = '' OR type = $3 OR starts_with(type, $3 || '.'))
		  AND ($4::boolean OR COALESCE(is_retired, false) = false)
		ORDER BY is_retired ASC, name ASC
		LIMIT $5`
	var gear []map[string]any
	if err := withReadonlyUserTx(ctx, deps, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, userID, "%"+database.EscapeLike(strings.TrimSpace(args.Query))+"%", strings.TrimSpace(args.Type), args.IncludeRetired, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		if gear, err = collectToolRows(rows); err != nil {
			return err
		}
		dropMissingProposal(gear...)
		_, err = nameEntryKinds(ctx, tx, userID, gear)
		return err
	}); err != nil {
		return nil, err
	}
	return map[string]any{"gear": gear, "count": len(gear)}, nil
}

func executeGetBackgroundJobStatus(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args backgroundJobStatusArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode get_background_job_status args: %w", err)
	}
	sql := `
		SELECT id::text, job_type, entity_id::text, entity_name, status, phase,
		       progress_current, progress_total, started_at, finished_at, error
		FROM background_jobs
		WHERE user_id = $1 AND id = $2`
	rows, err := queryRowsForUser(ctx, deps, userID, sql, userID, args.JobID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return map[string]any{"job_id": args.JobID, "found": false}, nil
	}
	if calledFromOutside(ctx) {
		// Name, target and error can come from areas the access may not read.
		for _, field := range []string{"job_type", "entity_id", "entity_name", "phase", "error"} {
			delete(rows[0], field)
		}
	}
	return map[string]any{"found": true, "job": rows[0]}, nil
}

func boundedLimit(value *int, fallback, max int) int {
	if value == nil {
		return fallback
	}
	if *value < 1 {
		return fallback
	}
	if *value > max {
		return max
	}
	return *value
}

// dropMissingProposal leaves the marks of suggested gear only in rows that
// have them.
func dropMissingProposal(rows ...map[string]any) {
	for _, row := range rows {
		for _, key := range suggestedGearKeys {
			if row[key] == nil {
				delete(row, key)
			}
		}
	}
}
