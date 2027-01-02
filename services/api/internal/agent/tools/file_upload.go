package tools

import (
	"context"
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func prepareFileUploadTool() *Tool {
	return &Tool{
		Name: "prepare_file_upload", Group: GroupCapabilities, Audience: AudienceExternal,
		Rights: ToolRights{Areas: []agent.ReadScope{agent.ScopePublic}, Upload: true}, ForeignText: ForeignTextNone,
		Description: "Get a one-hour token and the address for uploading recordings, routes and receipts. Send one file per POST, never follow redirects, and use the returned file_id in the tool that takes the file. Do not send the access key or ask the user for it.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:  PermissionRead, AuditMode: AuditNone, Replay: ReplayNever,
		ExecuteRead: func(ctx context.Context, deps *Deps, user string, _ json.RawMessage) (any, error) {
			if deps.PrepareUpload == nil {
				return nil, agent.ErrFunctionUnavailable
			}
			return deps.PrepareUpload(ctx, user)
		},
	}
}
