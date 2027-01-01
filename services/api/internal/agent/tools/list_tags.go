package tools

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func ListTagsTool() *Tool {
	return &Tool{
		Name:        "list_tags",
		Group:       GroupAutomationTags,
		Rights:      rightsIn(agent.ScopeTags),
		ForeignText: ForeignTextNone,
		Input:       catalogInput,
		Description: "Page selectable tags by stored name (5 by default), most outings first with activity access. Import eligibility is for conditions only. Labels may translate or collide. Page past capped searches, ask by ID if unclear. Never select by position, translation or shortened name. Restart if rights or order change.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:  PermissionRead, IsUserOwned: true, Replay: ReplayNever,
		ExecuteRead: executeListTags,
	}
}

func executeListTags(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	return readCatalogSnapshot(ctx, deps, userID, raw, 5, tagPage)
}

func tagPage(ctx context.Context, tx pgx.Tx, userID string, in catalogArgs) (map[string]any, error) {
	counts := agent.AccessRightsFrom(ctx).CanRead(agent.ScopeActivities)
	var total int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tags WHERE user_id=$1`, userID).Scan(&total); err != nil {
		return nil, err
	}
	entries := make([]map[string]any, 0, in.Limit)
	order := "name,id"
	// Keep the metadata-only query independent of activity tables, even for sorting.
	columns, join, sort := "NULL::integer", "", ""
	if counts {
		columns = "COALESCE(c.activity_count,0)"
		join = " LEFT JOIN (" + database.TagActivityCountsSQL("$1", "") + ") c ON c.tag_id=t.id"
		sort = columns + " DESC, "
		order = "activity_count desc,name,id"
	}
	if in.Offset < total {
		rows, err := tx.Query(ctx, `SELECT t.id::text,t.name,COALESCE(t.category,''),t.is_system,COALESCE(t.system_code,''),`+columns+
			" FROM tags t"+join+" WHERE t.user_id=$1 ORDER BY "+sort+"t.name,t.id LIMIT $2 OFFSET $3", userID, in.Limit, in.Offset)
		if err != nil {
			return nil, err
		}
		entries, err = pgx.CollectRows(rows, scanTagEntry)
		if err != nil {
			return nil, err
		}
	}
	page := catalogPage(total, in.Offset, entries)
	page["counts_available"], page["order"] = counts, order
	return page, nil
}

func scanTagEntry(row pgx.CollectableRow) (map[string]any, error) {
	var id, name, category, code string
	var system bool
	var count *int
	if err := row.Scan(&id, &name, &category, &system, &code, &count); err != nil {
		return nil, err
	}
	entry := map[string]any{"id": id, "is_system": system, "import_condition_allowed": database.TagAllowedInImportCondition(system, category, code)}
	catalogText(entry, "name", name, 40)
	if category != "" {
		catalogText(entry, "category", category, 20)
	}
	if system && code != "" {
		_, _, known := automation.SystemTagDisplayKeysByCode(code)
		entry["system_code"] = knownCatalogCode(code, known)
	}
	if count != nil {
		entry["activity_count"] = *count
	}
	return entry, nil
}
