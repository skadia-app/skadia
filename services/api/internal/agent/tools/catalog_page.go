package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type catalogArgs struct {
	Offset int     `json:"offset"`
	Limit  int     `json:"limit"`
	Query  *string `json:"query"`
	RuleID *string `json:"rule_id"`
}

// catalogInput is the help of the two lists that take these arguments.
var catalogInput = InputHelp{Explain: true, Verify: func(args json.RawMessage, err error) error {
	if err != nil {
		return agent.ToolInputError("use a JSON object with valid list arguments")
	}
	_, err = parseCatalogArgs(args, 0)
	return err
}}

func parseCatalogArgs(raw json.RawMessage, defaultLimit int) (catalogArgs, error) {
	in := catalogArgs{Limit: defaultLimit}
	if len(raw) != 0 && json.Unmarshal(raw, &in) != nil {
		return in, agent.ToolInputError("use whole numbers for offset and limit")
	}
	if in.Query != nil && in.RuleID != nil {
		return in, agent.ToolInputError("choose query or rule_id, or omit both")
	}
	if in.Query != nil {
		*in.Query = strings.TrimSpace(*in.Query)
		if *in.Query == "" || strings.ContainsRune(*in.Query, 0) {
			return in, agent.ToolInputError("provide a nonblank name fragment or omit query")
		}
	}
	if in.RuleID != nil {
		*in.RuleID = strings.TrimSpace(*in.RuleID)
		if !model.IsCanonicalUUID(*in.RuleID) {
			return in, agent.ToolInputError("provide a UUID or omit rule_id")
		}
	}
	return in, nil
}

type catalogReader func(context.Context, pgx.Tx, string, catalogArgs) (map[string]any, error)

func readCatalogSnapshot(ctx context.Context, deps *Deps, userID string, raw json.RawMessage, defaultLimit int, read catalogReader) (any, error) {
	in, err := parseCatalogArgs(raw, defaultLimit)
	if err != nil {
		return nil, err
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	var page map[string]any
	err = withReadonlyPoolUserRepeatableReadTx(ctx, pool, userID, func(tx pgx.Tx) error {
		var err error
		page, err = read(ctx, tx, userID, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func knownCatalogCode(value string, known bool) string {
	if known && len(value) <= 40 {
		return value
	}
	return "unknown"
}

func catalogText(row map[string]any, key, value string, limit int) {
	text := cleanName(value, limit)
	row[key] = text
	if text != value {
		row[key+"_limited"] = true
	}
}

func catalogPage(total, offset int, rows []map[string]any) map[string]any {
	page := map[string]any{"total": total, "offset": offset, "count": len(rows), "entries": rows}
	limited := offset > 0 && total > 0
	if next := offset + len(rows); len(rows) > 0 && next < total {
		page["next_offset"] = next
		limited = true
	}
	for _, row := range rows {
		limited = limited || row["name_limited"] == true || row["category_limited"] == true || row["check"] == "not_checked" || row["definition_reason"] != nil
	}
	if limited {
		page["details_limited"] = true
	}
	return page
}
