package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

const workshopFields = `{"type":"object","additionalProperties":false,"properties":{
	"gear_id":{"type":"string","format":"uuid","minLength":36,"maxLength":36},
	"part_id":{"type":"string","format":"uuid","minLength":36,"maxLength":36},
	"offset":{"type":"integer","minimum":0,"maximum":2147483647},
	"limit":{"type":"integer","minimum":1,"maximum":200},`

const workshopInventory = workshopFields + `
	"holder_id":{"type":"string","format":"uuid","minLength":36,"maxLength":36},
	"holder_kind":{"type":"string","enum":["gear","part"]},
	"query":{"type":"string","minLength":1,"maxLength":256,"description":"Name, brand, model, type or part number"},
	"type_key":{"type":"string","minLength":1,"description":"Exact part type key"},
	"status":{"type":"string","enum":["available","new","stored","mounted","retired","consumed","unknown"]}
}}`

const workshopPeriod = workshopFields + `
	"from":{"type":"string","format":"date","minLength":10,"maxLength":10},
	"through":{"type":"string","format":"date","minLength":10,"maxLength":10}
}}`

func workshopTools() []*Tool {
	return []*Tool{
		workshopTool("parts", workshopInventory, "Find workshop parts, stock, current mounts and usage. gear_id includes parts inside assemblies. Use holder_kind and holder_id together for direct attachments only. Status available means free for mounting. Retired includes consumed.", rightsIn(agent.ScopeGear)),
		workshopTool("mounts", workshopPeriod, "Read past and current mounting positions and usage, newest first. Supply exactly one part_id or gear_id. Usage covers only the overlap with the requested days and excludes opening balances.", rightsIn(agent.ScopeGear)),
		workshopTool("costs", workshopPeriod, "Read workshop costs by currency and bookings with receipt IDs. Supply part_id for its costs, gear_id for what it paid or neither for the account. Undated bookings count only without a period.", rightsIn(agent.ScopeGear, agent.ScopeDocuments)),
	}
}

func workshopTool(collection, schema, description string, rights ToolRights) *Tool {
	if schema == workshopPeriod {
		description += " Optional from and through are inclusive YYYY-MM-DD days in the workshop time zone. Supply both or neither."
	}
	return &Tool{
		Name: "workshop_" + collection, Group: GroupGear, Rights: rights, ForeignText: ForeignTextNone,
		Description: description + " Copy IDs unchanged. Continue with next_offset as offset and the same filters. Restart at offset 0 if revision changes.",
		InputSchema: json.RawMessage(schema), Input: explained, StrictArgs: true,
		Permission: PermissionRead, AuditMode: AuditNone, IsUserOwned: true,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
			return executeWorkshop(ctx, deps, userID, collection, raw)
		},
	}
}

type workshopArgs struct {
	Gear       string `json:"gear_id"`
	Part       string `json:"part_id"`
	Holder     string `json:"holder_id"`
	HolderKind string `json:"holder_kind"`
	TypeKey    string `json:"type_key"`
	Query      string `json:"query"`
	Status     string `json:"status"`
	From       string `json:"from"`
	Through    string `json:"through"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
}

func parseWorkshopRead(collection string, raw json.RawMessage) (database.WorkshopRead, error) {
	var q database.WorkshopRead
	in := workshopArgs{Limit: 20}
	if len(raw) > 0 && json.Unmarshal(raw, &in) != nil || in.Offset < 0 || in.Limit < 1 || in.Limit > 200 {
		return q, agent.ToolInputError("use a nonnegative integer offset and an integer limit between 1 and 200")
	}
	for _, id := range []string{in.Gear, in.Part, in.Holder} {
		if id != "" && !model.IsCanonicalUUID(id) {
			return q, agent.ToolInputError("use a full UUID for each identifier")
		}
	}
	if (in.Holder == "") != (in.HolderKind == "") {
		return q, agent.ToolInputError("supply both holder_id and holder_kind")
	}
	if collection != "parts" && in.Gear != "" && in.Part != "" || collection == "mounts" && in.Gear == "" && in.Part == "" {
		return q, agent.ToolInputError("choose a single gear_id or part_id")
	}
	if in.From != "" || in.Through != "" {
		from, err := time.Parse(time.DateOnly, in.From)
		through, lastErr := time.Parse(time.DateOnly, in.Through)
		if err != nil || lastErr != nil || through.Before(from) || from.Year() < 1 {
			return q, agent.ToolInputError("supply from and through as ordered YYYY-MM-DD days")
		}
	}
	return database.WorkshopRead{Collection: collection,
		Gear:   workshop.Target{Kind: workshop.GearTarget, ID: strings.ToLower(in.Gear)},
		Part:   workshop.Target{Kind: workshop.PartTarget, ID: strings.ToLower(in.Part)},
		Holder: workshop.Target{Kind: in.HolderKind, ID: strings.ToLower(in.Holder)},
		Search: in.Query, TypeKey: in.TypeKey, Status: in.Status, From: in.From, Through: in.Through,
		Limit: in.Limit, Offset: in.Offset}, nil
}

func executeWorkshop(ctx context.Context, deps *Deps, owner, collection string, raw json.RawMessage) (any, error) {
	q, err := parseWorkshopRead(collection, raw)
	if err != nil {
		return nil, err
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	if !calledFromOutside(ctx) {
		q.Limit = min(q.Limit, 50)
	}
	page, err := database.ReadWorkshop(ctx, pool, owner, q)
	if errors.Is(err, database.ErrWorkshopTarget) {
		return map[string]any{"status": "not_found"}, nil
	}
	if invalid, ok := errors.AsType[*database.WorkshopInvalidError](err); ok && invalid.Condition == database.WorkshopInvalidQuery {
		return nil, agent.ToolInputError("choose a valid period in the workshop time zone")
	}
	if err != nil {
		return nil, fmt.Errorf("read workshop: %w", err)
	}
	if page == nil {
		return map[string]any{"status": "workshop_inactive", "message": "The workshop has not yet taken over this account’s gear. Use gear_list, gear_component_detail, gear_service_events or query_gear_maintenance."}, nil
	}
	return workshopResult(page, q), nil
}
