package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var getGearStatsInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {
      "type": "string",
      "description": "UUID of specific gear item (optional; omit for all active gear)"
    },
    "gear_type": {
      "type": "string",
      "description": "Filter by gear type key (optional)"
    }
  },
  "additionalProperties": false
}`)

var getGearForActivityInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "activity_id": {
      "type": "string",
      "description": "UUID of the activity"
    }
  },
  "required": ["activity_id"],
  "additionalProperties": false
}`)

var getGearDocumentsInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {
      "type": "string",
      "description": "UUID of the gear item"
    }
  },
  "required": ["gear_id"],
  "additionalProperties": false
}`)

var gearListInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "status": {
      "type": "string",
      "enum": ["active", "stored", "retired"],
      "description": "Filter by gear status. When set, overrides include_retired."
    },
    "type": {
      "type": "string",
      "description": "Filter by literal gear type prefix, e.g. bike or shoes.running"
    },
    "scope": {
      "type": "string",
      "description": "Filter by scope category, e.g. bike, shoes, other"
    },
    "include_retired": {
      "type": "boolean",
      "description": "Set to true to include retired gear in the results"
    }
  },
  "additionalProperties": false
}`)

var gearComponentDetailInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {
      "type": "string",
      "description": "UUID of the gear item whose components to list"
    },
    "component_type": {
      "type": "string",
      "description": "Optional component type filter"
    },
    "include_retired": {
      "type": "boolean",
      "description": "Include retired/replaced components"
    }
  },
  "required": ["gear_id"],
  "additionalProperties": false
}`)

var gearServiceEventsInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {
      "type": "string",
      "description": "UUID of the gear item; returns events for all its components"
    },
    "component_id": {
      "type": "string",
      "description": "UUID of a specific component"
    },
    "order": {
      "type": "string",
      "enum": ["asc", "desc"],
      "description": "Sort order by performed_at"
    },
    "limit": {
      "type": "integer",
      "description": "Max events to return"
    }
  },
  "additionalProperties": false
}`)

var gearSummaryInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "scope": {
      "type": "string",
      "description": "Filter by gear scope"
    },
    "type_key": {
      "type": "string",
      "description": "Filter by gear type key"
    },
    "since": {
      "type": "string",
      "description": "Start date ISO 8601 (YYYY-MM-DD, inclusive)"
    },
    "until": {
      "type": "string",
      "description": "End date ISO 8601 (YYYY-MM-DD, exclusive)"
    },
    "include_retired": {
      "type": "boolean",
      "description": "Include activities on retired gear"
    }
  },
  "additionalProperties": false
}`)

var gearMaintenanceInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {
      "type": "string",
      "format": "uuid"
    },
    "gear_query": {
      "type": "string",
      "description": "Partial gear name"
    },
    "component_id": {
      "type": "string",
      "format": "uuid"
    },
    "component_type": {
      "type": "string"
    },
    "status": {
      "type": "string",
      "enum": ["active", "stored", "retired"]
    },
    "include_retired": {
      "type": "boolean"
    },
    "offset": {"type": "integer", "minimum": 0},
    "interval_offset": {"type": "integer", "minimum": 0},
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 50
    }
  },
  "additionalProperties": false
}`)

func GearTools() []*Tool {
	tools := []*Tool{
		GetGearStatsTool(),
		GetGearForActivityTool(),
		GetGearDocumentsTool(),
		GearListTool(),
		GearComponentDetailTool(),
		GearServiceEventsTool(),
		GearSummaryTool(),
		QueryGearMaintenanceTool(),
	}
	tools = append(tools, workshopTools()...)
	return append(tools, WriteGearTools()...)
}

func RegisterGearTools(reg *Registry) {
	for _, tool := range GearTools() {
		reg.Register(tool)
	}
}

func GetGearStatsTool() *Tool {
	return &Tool{
		Name:        "get_gear_stats",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextSuggestedGear,
		Description: "Retrieve gear/equipment statistics: name, type, brand, model, total distance, total activities, and status.",
		InputSchema: getGearStatsInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeGetGearStats,
	}
}

func GetGearForActivityTool() *Tool {
	return &Tool{
		Name:        "get_gear_for_activity",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextSuggestedGear,
		Description: "Retrieve the primary gear/equipment used in a specific activity.",
		InputSchema: getGearForActivityInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeGetGearForActivity,
	}
}

func GetGearDocumentsTool() *Tool {
	return &Tool{
		Name:        "get_gear_documents",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeDocuments),
		ForeignText: ForeignTextExternal,
		Description: "Retrieve one gear item's documents and the sum of their stored amounts. Not all costs.",
		InputSchema: getGearDocumentsInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeGetGearDocuments,
		// extracted_data depends on the document sharing setting.
		Replay: ReplayNever,
	}
}

func GearListTool() *Tool {
	return &Tool{
		Name:        "gear_list",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextSuggestedGear,
		Description: "List the user's gear items with usage totals, optionally filtered by status, type prefix, or scope.",
		InputSchema: gearListInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeGearList,
	}
}

func GearComponentDetailTool() *Tool {
	return &Tool{
		Name:        "gear_component_detail",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextSuggestedGear,
		Description: "List components attached to a gear item with their usage totals.",
		InputSchema: gearComponentDetailInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeGearComponentDetail,
	}
}

func GearServiceEventsTool() *Tool {
	return &Tool{
		Name:        "gear_service_events",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextSuggestedGear,
		Description: "List service and maintenance events for a gear item's components.",
		InputSchema: gearServiceEventsInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeGearServiceEvents,
	}
}

func GearSummaryTool() *Tool {
	return &Tool{
		Name:        "gear_summary",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextNone,
		Description: "Aggregate total kilometers, elevation, and activity count across gear items.",
		InputSchema: gearSummaryInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeGearSummary,
	}
}

func QueryGearMaintenanceTool() *Tool {
	return &Tool{
		Name:        "query_gear_maintenance",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextSuggestedGear,
		Description: "Count maintenance intervals, urgent first. Two per component. With component_id: 20, interval_offset allowed, offset zero. Retired excluded by default.",
		InputSchema: gearMaintenanceInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeQueryGearMaintenance,
	}
}

type getGearStatsArgs struct {
	GearID   string `json:"gear_id"`
	GearType string `json:"gear_type"`
}

func executeGetGearStats(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req getGearStatsArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse get_gear_stats args: %w", err)
	}
	pool, err := requireReadPool(deps, "get_gear_stats")
	if err != nil {
		return nil, err
	}

	conditions := []string{"user_id = $1", workshop.NotConvertedSQL}
	params := []any{userID}
	if req.GearID != "" {
		params = append(params, req.GearID)
		conditions = append(conditions, fmt.Sprintf("id = $%d", len(params)))
	} else {
		conditions = append(conditions, "is_retired = false")
	}
	if req.GearType != "" {
		params = append(params, req.GearType)
		conditions = append(conditions, fmt.Sprintf("type = $%d", len(params)))
	}

	var gear []map[string]any
	var counts entryCounts
	if err := withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, name, type, brand, model,
			       ROUND((total_distance_m / 1000.0)::numeric, 0)::double precision AS total_distance_km,
			       total_activities, status, `+workshop.ProposalStatusSQL("")+`
			  FROM gear
			 WHERE `+strings.Join(conditions, " AND ")+`
			 ORDER BY total_distance_m DESC`, params...)
		if err != nil {
			return fmt.Errorf("get gear stats: %w", err)
		}
		defer rows.Close()
		if gear, err = scanGearStatRows(rows); err != nil {
			return err
		}
		counts, err = nameEntryKinds(ctx, tx, userID, gear)
		return err
	}); err != nil {
		return nil, err
	}
	return counts.addTo(map[string]any{"gear": gear}), nil
}

// entryCounts counts entries of the equipment list by their kind.
type entryCounts map[gearpkg.EntryKind]int

// nameEntryKinds says for each entry by its type whether it is whole gear or
// a part, and counts both.
func nameEntryKinds(ctx context.Context, tx pgx.Tx, userID string, entries []map[string]any) (entryCounts, error) {
	counts := entryCounts{}
	if len(entries) == 0 {
		return counts, nil
	}
	kindOf, err := database.GearEntryKindsTx(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		kind := kindOf(stringValue(entry["type"]))
		entry["kind"] = kind
		counts[kind]++
	}
	return counts, nil
}

func (c entryCounts) addTo(result map[string]any) map[string]any {
	result["gear_count"], result["part_count"] = c[gearpkg.EntryGear], c[gearpkg.EntryPart]
	if unknown := c[gearpkg.EntryUnknown]; unknown > 0 {
		result["unknown_kind_count"] = unknown
	}
	return result
}

type getGearForActivityArgs struct {
	ActivityID string `json:"activity_id"`
}

func executeGetGearForActivity(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req getGearForActivityArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse get_gear_for_activity args: %w", err)
	}
	if strings.TrimSpace(req.ActivityID) == "" {
		return nil, fmt.Errorf("get_gear_for_activity requires activity_id")
	}
	pool, err := requireReadPool(deps, "get_gear_for_activity")
	if err != nil {
		return nil, err
	}

	var row gearStatRow
	err = withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT g.id::text, g.name, g.type, g.brand, g.model,
			       ROUND((g.total_distance_m / 1000.0)::numeric, 0)::double precision AS total_distance_km,
			       g.total_activities, g.status, `+workshop.ProposalStatusSQL("g")+`
			  FROM gear g
			  JOIN activity_gear_assignments aga
			    ON aga.gear_id = g.id
			   AND aga.role_key = 'primary'
			   AND aga.user_id = $2
			  JOIN activities a
			    ON a.id = aga.activity_id
			   AND a.user_id = aga.user_id
			 WHERE a.id = $1
			   AND a.user_id = $2`,
			req.ActivityID, userID,
		).Scan(&row.ID, &row.Name, &row.Type, &row.Brand, &row.Model, &row.TotalDistanceKM, &row.TotalActivities, &row.Status, &row.ReviewStatus)
	})
	if err == nil {
		return map[string]any{"gear": row.mapValue()}, nil
	}
	if err == pgx.ErrNoRows {
		return map[string]any{"gear": nil, "note": "No gear assigned to this activity"}, nil
	}
	return nil, fmt.Errorf("get gear for activity: %w", err)
}

type gearListArgs struct {
	Status         string `json:"status"`
	Type           string `json:"type"`
	Scope          string `json:"scope"`
	IncludeRetired bool   `json:"include_retired"`
}

func executeGearList(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req gearListArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse gear_list args: %w", err)
	}
	pool, err := requireReadPool(deps, "gear_list")
	if err != nil {
		return nil, err
	}

	conditions := []string{"user_id = $1", workshop.NotConvertedSQL}
	params := []any{userID}
	if req.Status != "" {
		params = append(params, req.Status)
		conditions = append(conditions, fmt.Sprintf("status = $%d", len(params)))
	} else if !req.IncludeRetired {
		conditions = append(conditions, "is_retired = false")
	}
	if req.Scope != "" {
		params = append(params, req.Scope)
		conditions = append(conditions, fmt.Sprintf("scope = $%d", len(params)))
	}
	if req.Type != "" {
		params = append(params, escapeLikePrefix(req.Type))
		conditions = append(conditions, fmt.Sprintf("type LIKE $%d ESCAPE '\\'", len(params)))
	}

	var gear []map[string]any
	var counts entryCounts
	if err := withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, name, type, scope, brand, model, status, is_retired,
			       ROUND((total_distance_m / 1000.0)::numeric, 1)::double precision AS total_distance_km,
			       total_activities, total_time_s, `+workshop.ProposalStatusSQL("")+`
			  FROM gear
			 WHERE `+strings.Join(conditions, " AND ")+`
			 ORDER BY total_distance_m DESC`, params...)
		if err != nil {
			return fmt.Errorf("gear list: %w", err)
		}
		defer rows.Close()
		if gear, err = scanGearListRows(rows); err != nil {
			return err
		}
		counts, err = nameEntryKinds(ctx, tx, userID, gear)
		return err
	}); err != nil {
		return nil, err
	}
	return counts.addTo(map[string]any{"gear": gear, "count": len(gear)}), nil
}

type gearComponentDetailArgs struct {
	GearID         string `json:"gear_id"`
	ComponentType  string `json:"component_type"`
	IncludeRetired bool   `json:"include_retired"`
}

func executeGearComponentDetail(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req gearComponentDetailArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse gear_component_detail args: %w", err)
	}
	if strings.TrimSpace(req.GearID) == "" {
		return nil, fmt.Errorf("gear_component_detail requires gear_id")
	}
	pool, err := requireReadPool(deps, "gear_component_detail")
	if err != nil {
		return nil, err
	}

	conditions := []string{"gc.gear_id = $1", "gc.user_id = $2"}
	params := []any{req.GearID, userID}
	if !req.IncludeRetired {
		conditions = append(conditions, "gc.is_retired = false")
	}
	if req.ComponentType != "" {
		params = append(params, req.ComponentType)
		conditions = append(conditions, fmt.Sprintf("gc.type = $%d", len(params)))
	}

	var components []map[string]any
	if err := withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT gc.id::text, gc.name, gc.type, gc.brand, gc.model, gc.is_retired, gc.status,
			       ROUND((gc.total_distance_m / 1000.0)::numeric, 1)::double precision AS total_distance_km,
			       gc.total_elevation_gain_m, gc.total_time_s,
			       gc.installed_at::text, gc.removed_at::text, `+workshop.ProposalStatusSQL("gc")+`
			  FROM gear_components gc
			 WHERE `+strings.Join(conditions, " AND ")+`
			 ORDER BY gc.name`, params...)
		if err != nil {
			return fmt.Errorf("gear component detail: %w", err)
		}
		defer rows.Close()
		components, err = scanGearComponentRows(rows)
		return err
	}); err != nil {
		return nil, err
	}
	return map[string]any{"components": components, "count": len(components)}, nil
}

type gearServiceEventsArgs struct {
	GearID      string `json:"gear_id"`
	ComponentID string `json:"component_id"`
	Order       string `json:"order"`
	Limit       int    `json:"limit"`
}

func executeGearServiceEvents(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req gearServiceEventsArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse gear_service_events args: %w", err)
	}
	if strings.TrimSpace(req.GearID) == "" && strings.TrimSpace(req.ComponentID) == "" {
		return nil, agent.ToolInputError("gear_id or component_id is required")
	}
	pool, err := requireReadPool(deps, "gear_service_events")
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}

	entries, err := database.GetServiceHistory(ctx, pool, userID, strings.TrimSpace(req.GearID), strings.TrimSpace(req.ComponentID))
	if err != nil {
		return nil, fmt.Errorf("gear service events: %w", err)
	}
	if strings.EqualFold(req.Order, "asc") {
		slices.Reverse(entries)
	}
	events := []map[string]any{}
	for _, e := range entries[:min(limit, len(entries))] {
		event := map[string]any{
			"id":             e.ID,
			"performed_at":   e.PerformedAt,
			"description":    nullableString(e.Description),
			"notes":          nullableString(e.Notes),
			"component_name": e.ItemName,
			"component_type": e.ItemType,
		}
		// The name above is that of the gear for work on the gear itself.
		if e.GearID != "" {
			event["gear_id"] = e.GearID
		} else {
			event["component_id"] = e.ComponentID
		}
		events = append(events, withProposal(event, e.ReviewStatus))
	}
	return map[string]any{"events": events, "count": len(events)}, nil
}

type gearSummaryArgs struct {
	Scope          *string `json:"scope"`
	TypeKey        *string `json:"type_key"`
	Since          *string `json:"since"`
	Until          *string `json:"until"`
	IncludeRetired bool    `json:"include_retired"`
}

type gearMaintenanceArgs struct {
	GearID         *string `json:"gear_id"`
	GearQuery      string  `json:"gear_query"`
	ComponentID    *string `json:"component_id"`
	ComponentType  string  `json:"component_type"`
	Status         string  `json:"status"`
	IncludeRetired bool    `json:"include_retired"`
	Offset         int     `json:"offset"`
	IntervalOffset *int    `json:"interval_offset"`
	Limit          *int    `json:"limit,omitempty"`
}

func executeGearSummary(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req gearSummaryArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse gear_summary args: %w", err)
	}
	if deps == nil || deps.DB == nil {
		return nil, fmt.Errorf("gear_summary requires DB")
	}
	summary, err := deps.DB.GetGearSummary(ctx, userID, database.GearSummaryFilter{
		Scope:          req.Scope,
		TypeKey:        req.TypeKey,
		Since:          req.Since,
		Until:          req.Until,
		IncludeRetired: req.IncludeRetired,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"total_distance_km":      math.Round((summary.TotalDistanceM/1000.0)*10) / 10,
		"total_elevation_gain_m": math.Round(summary.TotalElevationGainM),
		"total_elevation_loss_m": math.Round(summary.TotalElevationLossM),
		"total_time_s":           summary.TotalTimeS,
		"total_moving_time_s":    summary.TotalMovingTimeS,
		"activity_count":         summary.ActivityCount,
		"gear_count":             summary.GearCount,
	}, nil
}

func executeQueryGearMaintenance(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req gearMaintenanceArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse query_gear_maintenance args: %w", err)
	}
	var gearID, componentID string
	if req.GearID != nil {
		gearID = strings.TrimSpace(*req.GearID)
		if uuid.Validate(gearID) != nil {
			return nil, fmt.Errorf("gear_id requires a UUID")
		}
	}
	if req.ComponentID != nil {
		componentID = strings.TrimSpace(*req.ComponentID)
		if uuid.Validate(componentID) != nil || req.Offset != 0 {
			return nil, fmt.Errorf("component_id requires a UUID and zero offset")
		}
	}
	req.GearQuery = strings.TrimSpace(req.GearQuery)
	req.ComponentType = strings.TrimSpace(req.ComponentType)
	req.Status = strings.TrimSpace(req.Status)
	// An interval offset with the gear alone pages the tasks of the gear itself.
	ownTasks := req.IntervalOffset != nil && componentID == "" && gearID != "" && req.Offset == 0
	errOffsets := errors.New("offsets must be nonnegative and interval_offset requires component_id")
	if req.Offset < 0 || (req.IntervalOffset != nil && (*req.IntervalOffset < 0 || componentID == "" && !ownTasks)) {
		return nil, errOffsets
	}
	pool, err := requireReadPool(deps, "query_gear_maintenance")
	if err != nil {
		return nil, err
	}
	filter := database.GearMaintenanceFilter{
		GearID: gearID, ComponentID: componentID, ComponentType: req.ComponentType,
		Status: req.Status, IncludeRetired: req.IncludeRetired, OwnTasks: ownTasks,
	}
	if req.GearQuery != "" {
		filter.GearPattern = "%" + database.EscapeLike(req.GearQuery) + "%"
	}
	intervalOffset := 0
	if req.IntervalOffset != nil {
		intervalOffset = *req.IntervalOffset
	}
	page, err := database.GetGearMaintenance(ctx, pool, strings.TrimSpace(userID), filter, boundedLimit(req.Limit, 20, 50), req.Offset, intervalOffset)
	if err != nil {
		return nil, fmt.Errorf("query gear maintenance: %w", err)
	}
	if ownTasks && len(page.Components) == 0 {
		return nil, errOffsets
	}
	filters := map[string]any{}
	for key, value := range map[string]string{
		"gear_id": gearID, "gear_query": req.GearQuery, "component_id": componentID,
		"component_type": req.ComponentType, "status": req.Status,
	} {
		if value != "" {
			filters[key] = value
		}
	}
	if req.IncludeRetired {
		filters["include_retired"] = true
	}
	if ownTasks {
		filters[agent.OwnTasksFilter] = true
	}
	components := make([]map[string]any, 0, len(page.Components))
	alerts := []map[string]any{}
	for _, c := range page.Components {
		row := c.Fields
		dropMissingProposal(row)
		row["total_time_s"] = nil
		if c.TotalTimeS != nil {
			row["total_time_s"] = *c.TotalTimeS
		}
		row["total_moving_time_s"], row["service_count"] = c.TotalMovingTimeS, c.ServiceCount
		row["interval_count"], row["intervals"] = c.IntervalCount, c.Intervals
		if next := intervalOffset + len(c.Intervals); len(c.Intervals) > 0 && next < c.IntervalCount {
			row["next_interval_offset"] = next
		}
		if c.IntervalCount == 1 && len(c.Intervals) == 1 {
			// Preserve the original single-interval keys only when unambiguous.
			for _, key := range []string{"interval_id", "interval_name", "metric_key", "last_service_at",
				"last_service_metric_value", "current_value", "due_ratio", "due_status"} {
				row[key] = c.Intervals[0][key]
			}
			row["next_due_at"] = nil
			agent.CopyMaintenanceDue(row, c.Intervals[0])
			row["interval_value"] = c.Intervals[0]["threshold_value"]
		}
		components = append(components, row)
		for _, interval := range c.Intervals {
			reported := interval["reported_status"]
			if interval["due_status"] != "overdue" && interval["due_status"] != "due_soon" && reported == nil {
				continue
			}
			alert := map[string]any{
				"gear_id": row["gear_id"], "gear_name": row["gear_name"],
				"component_id": row["component_id"], "component_name": row["component_name"],
				"interval_id": interval["interval_id"], "interval_name": interval["interval_name"],
				"metric_key": interval["metric_key"], "is_overdue": interval["due_status"] == "overdue",
				"current_value": interval["current_value"], "threshold_value": interval["threshold_value"],
			}
			if reported != nil {
				alert["reported_status"] = reported
			}
			alert["review_status"], alert["gear_review_status"] = row["review_status"], row["gear_review_status"]
			dropMissingProposal(alert)
			alerts = append(alerts, alert)
		}
	}
	result := map[string]any{
		"version": agent.MaintenanceVersion,
		"as_of":   page.AsOf.UTC().Format(time.RFC3339Nano), "filters": filters,
		"summary": map[string]any{
			"gear_matches": page.GearMatches, "components_total": page.ComponentsTotal, "intervals_total": page.IntervalsTotal,
			"overdue": page.Overdue, "due_soon": page.DueSoon, "ok": page.OK, "unknown": page.Unknown,
		},
		"components": components, "alerts": alerts, "count": len(components),
	}
	if req.Offset > 0 {
		result["offset"] = req.Offset
	}
	if intervalOffset > 0 {
		result["interval_offset"] = intervalOffset
	}
	if next := req.Offset + len(components); len(components) > 0 && next < page.ComponentsTotal {
		result["next_offset"] = next
	}
	return result, nil
}

func requireReadPool(deps *Deps, toolName string) (*pgxpool.Pool, error) {
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", toolName, err)
	}
	return pool, nil
}

func escapeLikePrefix(value string) string {
	return database.EscapeLike(value) + "%"
}

type gearStatRow struct {
	ID              string
	Name            string
	Type            string
	Brand           *string
	Model           *string
	TotalDistanceKM float64
	TotalActivities int
	Status          string
	ReviewStatus    *string
}

func (r gearStatRow) mapValue() map[string]any {
	return withProposal(map[string]any{
		"id":                r.ID,
		"name":              r.Name,
		"type":              r.Type,
		"brand":             nullableString(r.Brand),
		"model":             nullableString(r.Model),
		"total_distance_km": r.TotalDistanceKM,
		"total_activities":  r.TotalActivities,
		"status":            r.Status,
	}, r.ReviewStatus)
}

func withProposal(row map[string]any, reviewStatus *string) map[string]any {
	if reviewStatus != nil {
		row["review_status"] = *reviewStatus
	}
	return row
}

func scanGearStatRows(rows pgx.Rows) ([]map[string]any, error) {
	out := []map[string]any{}
	for rows.Next() {
		var row gearStatRow
		if err := rows.Scan(&row.ID, &row.Name, &row.Type, &row.Brand, &row.Model, &row.TotalDistanceKM, &row.TotalActivities, &row.Status, &row.ReviewStatus); err != nil {
			return nil, fmt.Errorf("scan gear stats: %w", err)
		}
		out = append(out, row.mapValue())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan gear stats: %w", err)
	}
	return out, nil
}

func scanGearListRows(rows pgx.Rows) ([]map[string]any, error) {
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, name, typeKey, scope, status string
			brand, model, reviewStatus       *string
			isRetired                        bool
			totalDistanceKM                  float64
			totalActivities                  int
			totalTimeS                       int64
		)
		if err := rows.Scan(&id, &name, &typeKey, &scope, &brand, &model, &status, &isRetired, &totalDistanceKM, &totalActivities, &totalTimeS, &reviewStatus); err != nil {
			return nil, fmt.Errorf("scan gear list: %w", err)
		}
		out = append(out, withProposal(map[string]any{
			"id":                id,
			"name":              name,
			"type":              typeKey,
			"scope":             scope,
			"brand":             nullableString(brand),
			"model":             nullableString(model),
			"status":            status,
			"is_retired":        isRetired,
			"total_distance_km": totalDistanceKM,
			"total_activities":  totalActivities,
			"total_time_s":      totalTimeS,
		}, reviewStatus))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan gear list: %w", err)
	}
	return out, nil
}

func scanGearComponentRows(rows pgx.Rows) ([]map[string]any, error) {
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, name, typeKey, status            string
			brand, model, installedAt, removedAt *string
			reviewStatus                         *string
			isRetired                            bool
			totalDistanceKM, totalElevationGainM float64
			totalTimeS                           int64
		)
		if err := rows.Scan(&id, &name, &typeKey, &brand, &model, &isRetired, &status, &totalDistanceKM, &totalElevationGainM, &totalTimeS, &installedAt, &removedAt, &reviewStatus); err != nil {
			return nil, fmt.Errorf("scan gear components: %w", err)
		}
		out = append(out, withProposal(map[string]any{
			"id":                     id,
			"name":                   name,
			"type":                   typeKey,
			"brand":                  nullableString(brand),
			"model":                  nullableString(model),
			"is_retired":             isRetired,
			"status":                 status,
			"total_distance_km":      totalDistanceKM,
			"total_elevation_gain_m": totalElevationGainM,
			"total_time_s":           totalTimeS,
			"installed_at":           nullableString(installedAt),
			"removed_at":             nullableString(removedAt),
		}, reviewStatus))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan gear components: %w", err)
	}
	return out, nil
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}
