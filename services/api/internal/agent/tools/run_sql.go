package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

var errSQLResultEncoding = errors.New("run_sql result cannot be encoded as JSON")

var runSQLInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "sql": {
      "type": "string",
      "description": "One read-only SELECT query without a trailing semicolon. Omit user_id filters because RLS handles user isolation."
    }
  },
  "required": ["sql"],
  "additionalProperties": false
}`)

func RunSQLTool() *Tool {
	return &Tool{
		Name:        "run_sql",
		Description: "Execute a validated read-only SQL query against Skadia data. activity_laps and activity_splits hold the values recorded by the device, which can differ from the activity totals in activities when a value decision applies (activity_value_decisions.source other than file); prefer activities for totals. When you add up or count activities, leave out those with exclude_from_totals, and also those whose parent_id refers to such an activity. For times, records and counts on segments use query_segments: segment_efforts also holds times that do not count. tags.activity_count is not maintained; use resolve_entity for the number of activities with a tag.",
		InputSchema: runSQLInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditRead,
		IsUserOwned: true,
		ExecuteRead: executeRunSQL,
	}
}

func executeRunSQL(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	if deps == nil || deps.SQLAgent == nil {
		return nil, fmt.Errorf("run_sql requires SQLAgent")
	}
	sql := agent.SQLArgument(args)
	if sql == "" {
		return nil, agent.ErrSQLArguments
	}
	rights := agent.AccessRightsFrom(ctx)
	if closed := agent.NewSQLQuery(sql).ClosedAreas(rights); len(closed) > 0 {
		return nil, &agent.AccessDeniedError{Tool: "run_sql", Reason: agent.ToolUnavailableDisabledByUser, Areas: closed}
	}
	rows, more, err := deps.SQLAgent.ExecuteSQL(ctx, sql, userID, rights.ReadableAreas(), 100)
	if err != nil {
		return nil, err
	}
	// Database values such as non-finite floats may have no JSON encoding.
	// Fail before the read is audited as successful or formatted as text.
	if err := json.NewEncoder(io.Discard).Encode(rows); err != nil {
		return nil, errSQLResultEncoding
	}
	return map[string]any{
		"rows":          rows,
		"count":         len(rows),
		"visible_count": len(rows),
		"has_more":      more,
	}, nil
}

func runSQLAuditArgs(args json.RawMessage) (json.RawMessage, []string) {
	hash, tables := agent.SQLInputMetadata(args)
	raw, _ := json.Marshal(map[string]any{
		"sql_hash": hash,
		"tables":   tables,
	})
	return raw, tables
}

func runSQLAuditDetail(tables []string, rowCount int, err error) json.RawMessage {
	detail := map[string]any{
		"tables":    tables,
		"row_count": rowCount,
		"status":    "executed",
	}
	if err != nil {
		detail["status"] = "error"
		detail["error"] = "execution_failed"
		if denied, ok := errors.AsType[*agent.AccessDeniedError](err); ok {
			detail["error"] = "area_disabled"
			detail["blocked_areas"] = denied.Areas
		}
	}
	raw, _ := json.Marshal(detail)
	return raw
}

func runSQLResultRowCount(result any) int {
	out, ok := result.(map[string]any)
	if !ok {
		return 0
	}
	switch count := out["count"].(type) {
	case int:
		return count
	case int64:
		return int(count)
	case float64:
		return int(count)
	default:
		return 0
	}
}
