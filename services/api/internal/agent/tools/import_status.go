package tools

import (
	"context"
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

type statusQuery struct {
	Source string
	Kind   database.ImportKind
	IDs    []string `json:"external_ids"`
	After  string
}

type entryStatus struct {
	Target  string               `json:"target_id,omitempty"`
	Similar string               `json:"similar_id,omitempty"`
	ID      string               `json:"external_id,omitempty"`
	State   database.ImportState `json:"state"`
	Reason  string               `json:"reason,omitempty"`
	Notes   []string             `json:"notes,omitempty"`
}

func statusOf(id string, s database.ImportStatus) entryStatus {
	return entryStatus{ID: id, State: s.State, Reason: s.Detail, Notes: s.Notes, Target: s.TargetID, Similar: s.SimilarID}
}

func importStatusTool() *Tool {
	return &Tool{
		Name: "get_import_status", Audience: AudienceExternal, Group: GroupCapabilities,
		Rights:      ToolRights{Property: "kind", ByValue: map[string]agent.ReadScope{"recording": agent.ScopeActivities, "route": agent.ScopeRoutes}},
		ForeignText: ForeignTextExternal, Permission: PermissionRead, AuditMode: AuditNone, Replay: ReplayNever,
		Description: "Check recording or route imports from one source. Give up to 200 external_ids for results in order (unknown if absent). target_id names the activity or route, similar_id a possible match. Without IDs, get counts, created_with_notes and up to 100 entries other than created. Pass next_after as after for the next page.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"source":{"type":"string","minLength":1,"maxLength":64},"kind":{"type":"string","enum":["recording","route"]},"external_ids":{"type":"array","minItems":1,"maxItems":200,"items":{"type":"string","minLength":1,"maxLength":200}},"after":{"type":"string","minLength":1,"maxLength":200}},"required":["source","kind"],"additionalProperties":false}`),
		ExecuteRead: func(_ context.Context, deps *Deps, _ string, raw json.RawMessage) (any, error) {
			var q statusQuery
			if err := json.Unmarshal(raw, &q); err != nil {
				return nil, err
			}
			if deps.services == nil || deps.services.importStatus == nil {
				return nil, agent.ErrFunctionUnavailable
			}
			return deps.services.importStatus(q)
		},
	}
}

func (q statusQuery) read(ctx context.Context, db *database.DB, user string) (any, error) {
	source, err := database.NewImportSource(q.Source)
	if err != nil {
		return nil, agent.ToolInputError("invalid source")
	}
	if len(q.IDs) > 0 && q.After != "" {
		return nil, agent.ToolInputError("use after only without external_ids")
	}
	if !database.StorableText(q.After) || !database.StorableText(q.IDs...) {
		return nil, agent.ToolInputError("invalid external ID")
	}
	entries := []entryStatus{}
	if len(q.IDs) > 0 {
		known, err := database.ImportStatuses(ctx, db.Pool, user, q.Kind, source, q.IDs)
		if err != nil {
			return nil, err
		}
		for _, id := range q.IDs {
			s, ok := known[id]
			if !ok {
				s.State = "unknown"
			}
			entries = append(entries, statusOf(id, s))
		}
		return map[string]any{"entries": entries}, nil
	}
	const pageSize = 100
	counts, noted, page, err := database.ImportPage(ctx, db.Pool, user, q.Kind, source, q.After, pageSize+1)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"counts": counts, "created_with_notes": noted}
	if len(page) > pageSize {
		page = page[:pageSize]
		result["next_after"] = page[pageSize-1].ExternalID
	}
	for _, s := range page {
		entries = append(entries, statusOf(s.ExternalID, s))
	}
	result["entries"] = entries
	return result, nil
}
