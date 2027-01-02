package tools

import (
	"context"
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func describeSQLTool() *Tool {
	return &Tool{
		Name:        "describe_sql",
		Group:       GroupOther,
		Audience:    AudienceExternal,
		Rights:      rightsIn(agent.ScopeSQL),
		ForeignText: ForeignTextNone,
		Replay:      ReplayNever,
		Description: "List the tables and columns this access can read with run_sql. Each table lists its columns, with database types and selected units and usage notes.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:  PermissionRead,
		AuditMode:   AuditRead,
		IsUserOwned: true,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, _ json.RawMessage) (any, error) {
			tables, err := deps.SQLAgent.DescribeSQL(ctx, userID, agent.AccessRightsFrom(ctx))
			if err != nil {
				return nil, err
			}
			return tables, nil
		},
	}
}
