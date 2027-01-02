package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var addGearComponentInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {"type": "string", "minLength": 1},
    "name": {"type": "string", "minLength": 1},
    "type": {"type": "string", "minLength": 1},
    "parent_component_id": {"type": "string", "minLength": 1},
    "brand": {"type": "string"},
    "model": {"type": "string"},
    "purchase_price": {"type": "number"},
    "purchase_date": {"type": "string"},
    "weight_g": {"type": "integer"},
    "serial_number": {"type": "string"},
    "notes": {"type": "string"},
    "preset_gear_type_key": {"type": "string"}
  },
  "required": ["gear_id", "name", "type"],
  "additionalProperties": false
}`)

var updateGearComponentStatusInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "component_id": {"type": "string", "minLength": 1},
    "status": {"type": "string", "enum": ["active", "stored", "retired"]}
  },
  "required": ["component_id", "status"],
  "additionalProperties": false
}`)

var recordGearServiceEventInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "component_id": {"type": "string", "minLength": 1},
    "interval_id": {"type": "string", "minLength": 1},
    "performed_at": {"type": "string", "minLength": 1},
    "distance_at_m": {"type": "number"},
    "description": {"type": "string"},
    "cost": {"type": "number"},
    "notes": {"type": "string"}
  },
  "required": ["component_id", "performed_at"],
  "additionalProperties": false
}`)

// gearPredicatesSchema is a list of sports that a gear is the default for.
const gearPredicatesSchema = `{
  "type": "array",
  "items": {
    "type": "object",
    "properties": {
      "sport_type": {"type": "string", "minLength": 1},
      "sub_type": {"type": "string"},
      "modifiers": {
        "type": "object",
        "properties": {
          "is_electric": {"type": "boolean"},
          "is_indoor": {"type": "boolean"},
          "is_virtual": {"type": "boolean"},
          "is_commute": {"type": "boolean"}
        },
        "additionalProperties": false
      }
    },
    "required": ["sport_type"],
    "additionalProperties": false
  }
}`

var updateGearDefaultPredicatesInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {"type": "string", "minLength": 1},
    "predicates": ` + gearPredicatesSchema + `
  },
  "required": ["gear_id", "predicates"],
  "additionalProperties": false
}`)

// rotationMetrics stands in the input schema for the metrics a rotation accepts.
const rotationMetrics = `["rotation metrics"]`

func withRotationMetrics(schema string) json.RawMessage {
	keys, err := json.Marshal(gearmetrics.For(gearmetrics.Rotation))
	if err != nil {
		panic(err)
	}
	return bytes.Replace([]byte(schema), []byte(rotationMetrics), keys, 1)
}

var createChainRotationInputSchema = withRotationMetrics(`{
  "type": "object",
  "properties": {
    "gear_id": {"type": "string", "format": "uuid"},
    "name": {"type": "string", "minLength": 1, "maxLength": 100, "description": "Must not be blank."},
    "component_ids": {
      "type": "array",
      "items": {"type": "string", "format": "uuid"},
      "minItems": 2,
      "uniqueItems": true
    },
    "swap_interval_km": {"type": "number", "minimum": 0},
    "swap_interval_hm": {"type": "number", "minimum": 0},
    "swap_interval_metric_key": {"type": "string", "enum": ["rotation metrics"]},
    "swap_interval_value": {"type": "number", "minimum": 0}
  },
  "required": ["gear_id", "name", "component_ids"],
  "additionalProperties": false
}`)

var batchSetActivityGearInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "selection_ref": {"type": "string"},
    "gear_id": {"type": "string", "format": "uuid"},
    "role_key": {"type": "string", "enum": ["primary"]}
  },
  "required": ["selection_ref", "gear_id", "role_key"],
  "additionalProperties": false
}`)

var preparedBatchGearSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {"type": "string", "format": "uuid"},
    "role_key": {"type": "string", "enum": ["primary"]},
    "activity_ids": ` + boundActivityIDsSchema + `
  },
  "required": ["gear_id", "role_key", "activity_ids"],
  "additionalProperties": false
}`)

func AddGearComponentTool() *Tool {
	return &Tool{
		Name:                 "add_gear_component",
		Group:                GroupGear,
		Rights:               rightsIn(agent.ScopeGear),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Add a component such as a chain, tire, cassette, brake pad, fork, or shock to an owned gear item after user confirmation. Use create_gear only for the parent gear item.",
		InputSchema:          addGearComponentInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Create a part and attach it at a free position. For prices use record_receipt and for replacements use mount_workshop_parts when available. Otherwise use the workshop in Skadia." + workshopPlacementApproval,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeAddGearComponent,
		SummaryParams:        []string{"component", "gear", "type"},
		ExecuteWrite:         workshopWrite(executeAddGearComponent),
	}
}

func UpdateGearComponentStatusTool() *Tool {
	return &Tool{
		Name:        "update_gear_component_status",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextNone,
		Impact:      impactSingle,
		// The component list gives the component ids.
		Requires:             []string{"gear_component_detail"},
		Description:          "Retire, store or reactivate a component such as a chain or tire after user confirmation.",
		InputSchema:          updateGearComponentStatusInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Store or retire a part. The user has to approve removing a mounted part in Skadia. To install a part use mount_workshop_parts if available, or the workshop in Skadia.",
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeUpdateGearComponentStatus,
		SummaryParams:        []string{"component", "status"},
		ExecuteWrite:         workshopWrite(executeUpdateGearComponentStatus),
	}
}

func RecordGearServiceEventTool() *Tool {
	return &Tool{
		Name:        "record_gear_service_event",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextNone,
		Impact:      impactSingle,
		// The component list gives the component ids.
		Requires:             []string{"gear_component_detail"},
		Description:          "Record a maintenance/service event for an owned gear component after user confirmation.",
		InputSchema:          recordGearServiceEventInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Record service on a part, optionally completing a maintenance task. For prices use record_receipt if available, or record the cost in Skadia." + workshopApproval,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeRecordGearServiceEvent,
		SummaryParams:        []string{"component", "date", "description"},
		ExecuteWrite:         workshopWrite(executeRecordGearServiceEvent),
	}
}

func CreateChainRotationTool() *Tool {
	return &Tool{
		Name:        "create_chain_rotation",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextNone,
		Impact:      Impact{Objects: ObjectsMany, CountObjects: countCreateChainRotation},
		// The component list gives the component ids.
		Requires:             []string{"gear_component_detail"},
		Description:          "Create a chain rotation group from existing chain component IDs on an owned gear item after user confirmation. The chain components must already exist.",
		InputSchema:          createChainRotationInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Create a rotation group of existing chains for one item of equipment in the workshop." + workshopApproval,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		PrepareWrite:         prepareCreateChainRotation,
		SummaryForUser:       summarizeCreateChainRotation,
		SummaryParams:        []string{"count", "gear", "name"},
		ExecuteWrite:         workshopWrite(executeCreateChainRotation),
	}
}

func UpdateGearDefaultPredicatesTool() *Tool {
	return &Tool{
		Name:                 "update_gear_default_predicates",
		Group:                GroupGear,
		Rights:               rightsIn(agent.ScopeGear),
		ForeignText:          ForeignTextNone,
		Impact:               impactBroadSingle,
		Description:          "Replace an owned gear item's default activity predicates after user confirmation.",
		InputSchema:          updateGearDefaultPredicatesInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Replace the default activity predicates of one item of equipment in the workshop." + workshopApproval,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeUpdateGearDefaultPredicates,
		SummaryParams:        []string{"count", "gear"},
		ExecuteWrite:         workshopWrite(executeUpdateGearDefaultPredicates),
	}
}

func BatchSetActivityGearTool() *Tool {
	return &Tool{
		Name:        "batch_set_activity_gear",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextNone,
		Impact:      Impact{Objects: ObjectsDynamic, CountObjects: countBoundActivities},
		// Acts on a previewed selection.
		Requires:             []string{"preview_activity_selection"},
		Input:                explained,
		Description:          "Replace primary gear of previewed selection.",
		InputSchema:          batchSetActivityGearInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Unavailable: "requires a short-lived chat reference"},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeBatchSetActivityGear,
		SummaryParams:        []string{"count", "gear"},
		ExecuteWrite:         executeBatchSetActivityGear,
		Bound: &BoundWrite{
			Request: batchGearRequest, Prepare: prepareBatchSetActivityGear, PreparedSchema: preparedBatchGearSchema,
			// Earlier entries hold only the recordings, not how they were chosen.
			Earlier: &earlierInput{Schema: earlierBatchGearSchema},
		},
	}
}

func batchGearRequest(raw json.RawMessage) (json.RawMessage, error) {
	in, err := decodeBatchSetActivityGearArgs(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(in)
}

func decodeBatchSetActivityGearArgs(raw json.RawMessage) (batchSetActivityGearArgs, error) {
	var in batchSetActivityGearArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, err
	}
	_, gearID, ok := parseStrictUUID(in.GearID)
	if !ok {
		return in, agent.ToolInputError("gear_id must be a UUID")
	}
	in.GearID = gearID
	return in, nil
}

type addGearComponentArgs struct {
	GearID            string   `json:"gear_id"`
	Name              string   `json:"name"`
	Type              string   `json:"type"`
	ParentComponentID *string  `json:"parent_component_id"`
	Brand             *string  `json:"brand"`
	Model             *string  `json:"model"`
	PurchasePrice     *float64 `json:"purchase_price"`
	PurchaseDate      *string  `json:"purchase_date"`
	WeightG           *int     `json:"weight_g"`
	SerialNumber      *string  `json:"serial_number"`
	Notes             *string  `json:"notes"`
	PresetGearTypeKey *string  `json:"preset_gear_type_key"`
}

type updateGearComponentStatusArgs struct {
	ComponentID string `json:"component_id"`
	Status      string `json:"status"`
}

type recordGearServiceEventArgs struct {
	ComponentID string   `json:"component_id"`
	IntervalID  *string  `json:"interval_id"`
	PerformedAt string   `json:"performed_at"`
	DistanceAtM *float64 `json:"distance_at_m"`
	Description *string  `json:"description"`
	Cost        *float64 `json:"cost"`
	Notes       *string  `json:"notes"`
}

type createChainRotationArgs struct {
	GearID                string   `json:"gear_id"`
	Name                  string   `json:"name"`
	ComponentIDs          []string `json:"component_ids"`
	SwapIntervalKM        *float64 `json:"swap_interval_km"`
	SwapIntervalHM        *float64 `json:"swap_interval_hm"`
	SwapIntervalMetricKey *string  `json:"swap_interval_metric_key"`
	SwapIntervalValue     *float64 `json:"swap_interval_value"`
}

type updateGearDefaultPredicatesArgs struct {
	GearID     string                         `json:"gear_id"`
	Predicates []gearpkg.GearDefaultPredicate `json:"predicates"`
}

type batchSetActivityGearArgs struct {
	SelectionRef string `json:"selection_ref"`
	GearID       string `json:"gear_id"`
	RoleKey      string `json:"role_key"`
}

type preparedBatchGear struct {
	GearID      string   `json:"gear_id"`
	RoleKey     string   `json:"role_key"`
	ActivityIDs []string `json:"activity_ids"`
}

func executeAddGearComponent(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("add_gear_component", InputHelp{}, addGearComponentInputSchema, args); err != nil {
		return nil, err
	}
	var in addGearComponentArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	in.Name = strings.TrimSpace(in.Name)
	componentType, err := normalizeAgentComponentType(in.Type)
	if err != nil {
		return nil, err
	}
	in.Type = componentType
	if strings.TrimSpace(in.GearID) == "" || in.Name == "" || in.Type == "" {
		return nil, agent.ErrToolArguments
	}
	if err := database.ValidatePurchaseDate(trimPtr(in.PurchaseDate)); err != nil {
		return nil, agent.ErrToolArguments
	}
	if err := requireOwnedGear(ctx, deps, in.GearID, userID); err != nil {
		return nil, err
	}
	create := &model.GearComponentCreate{
		Name:              in.Name,
		Type:              in.Type,
		ParentComponentID: trimPtr(in.ParentComponentID),
		Brand:             trimPtr(in.Brand),
		Model:             trimPtr(in.Model),
		PurchasePrice:     in.PurchasePrice,
		PurchaseDate:      trimPtr(in.PurchaseDate),
		WeightG:           in.WeightG,
		SerialNumber:      trimPtr(in.SerialNumber),
		Notes:             in.Notes,
		PresetGearTypeKey: trimPtr(in.PresetGearTypeKey),
	}
	var component *model.GearComponent
	if err := assistantWrite(ctx, deps, userID, func(w *database.WorkshopWriter) (err error) {
		component, err = w.CreateComponent(ctx, in.GearID, create)
		return err
	}, func() (err error) {
		component, err = database.CreateComponentTx(ctx, deps.Tx, in.GearID, create)
		return err
	}); errors.Is(err, database.ErrParentComponentNotFound) {
		return nil, agent.ErrToolForbidden
	} else if err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": component.ID, "gear_id": in.GearID, "component_id": component.ID, "status": "ok"}, nil
}

func executeUpdateGearComponentStatus(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("update_gear_component_status", InputHelp{}, updateGearComponentStatusInputSchema, args); err != nil {
		return nil, err
	}
	var in updateGearComponentStatusArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	gearID, _, err := requireOwnedComponent(ctx, deps, in.ComponentID, userID)
	if err != nil {
		return nil, err
	}
	if err := assistantWrite(ctx, deps, userID, func(w *database.WorkshopWriter) error {
		return w.UpdateComponentStatus(ctx, in.ComponentID, in.Status)
	}, func() error {
		return ownedComponentError(database.UpdateComponentStatusTx(ctx, deps.Tx, in.ComponentID, userID, in.Status))
	}); err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": in.ComponentID, "gear_id": gearID, "component_id": in.ComponentID, "component_status": in.Status, "status": "ok"}, nil
}

func executeRecordGearServiceEvent(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("record_gear_service_event", InputHelp{}, recordGearServiceEventInputSchema, args); err != nil {
		return nil, err
	}
	var in recordGearServiceEventArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	gearID, _, err := requireOwnedComponent(ctx, deps, in.ComponentID, userID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.PerformedAt) == "" {
		return nil, agent.ErrToolArguments
	}
	create := &database.ServiceEventCreate{
		IntervalID:  trimPtr(in.IntervalID),
		PerformedAt: strings.TrimSpace(in.PerformedAt),
		DistanceAtM: in.DistanceAtM,
		Description: in.Description,
		Cost:        in.Cost,
		Notes:       in.Notes,
	}
	var event *model.GearServiceEvent
	if err := assistantWrite(ctx, deps, userID, func(w *database.WorkshopWriter) (err error) {
		event, err = w.CreateServiceEvent(ctx, in.ComponentID, create)
		return err
	}, func() (err error) {
		event, err = database.InsertServiceEventOwnerVerified(ctx, deps.Tx, in.ComponentID, create)
		return err
	}); err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": event.ID, "gear_id": gearID, "component_id": in.ComponentID, "service_event_id": event.ID, "status": "ok"}, nil
}

func chainRotationSummary(name, gearName string, count int) WriteSummary {
	return workshopSummary("create_chain_rotation", map[string]any{"name": name, "gear": gearName, "count": count})
}

func batchSetGearSummary(gearName string, count int) WriteSummary {
	return WriteSummary{
		Text:   fmt.Sprintf("Set gear %s as primary for %d activities. Any previous primary gear is replaced.", gearName, count),
		Params: map[string]any{"gear": gearName, "count": count},
	}
}

func prepareCreateChainRotation(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
	in, err := parseCreateChainRotationArgs(args)
	if err != nil {
		return nil, err
	}
	gearName, componentNames, err := validateChainRotationOwnership(ctx, deps, userID, in)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{
		Summary:       chainRotationSummary(in.Name, gearName, len(componentNames)).Text,
		SummaryParams: chainRotationSummary(in.Name, gearName, len(componentNames)).Params,
		Preview: map[string]any{
			"tool":          "create_chain_rotation",
			"gear_id":       in.GearID,
			"gear_name":     gearName,
			"name":          in.Name,
			"component_ids": in.ComponentIDs,
			"components":    componentNames,
		},
		Args: args,
	}, nil
}

func executeCreateChainRotation(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, err := parseCreateChainRotationArgs(args)
	if err != nil {
		return nil, err
	}
	if err := requireOwnedGear(ctx, deps, in.GearID, userID); err != nil {
		return nil, err
	}
	create := &database.ChainRotationGroupCreate{
		Name: in.Name, ComponentIDs: in.ComponentIDs, SwapIntervalKM: in.SwapIntervalKM, SwapIntervalHM: in.SwapIntervalHM,
		SwapIntervalMetricKey: in.SwapIntervalMetricKey, SwapIntervalValue: in.SwapIntervalValue,
	}
	var groupID string
	if err := assistantWrite(ctx, deps, userID, func(w *database.WorkshopWriter) error {
		group, err := w.CreateChainRotation(ctx, in.GearID, create)
		if err != nil {
			return err
		}
		groupID = group.ID
		return nil
	}, func() (err error) {
		groupID, err = database.CreateChainRotationTx(ctx, deps.Tx, userID, in.GearID, create)
		return err
	}); err != nil {
		return nil, ownedComponentError(err)
	}
	return map[string]any{"affected_id": groupID, "chain_rotation_id": groupID, "gear_id": in.GearID, "member_count": len(in.ComponentIDs), "status": "ok"}, nil
}

func executeUpdateGearDefaultPredicates(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("update_gear_default_predicates", InputHelp{}, updateGearDefaultPredicatesInputSchema, args); err != nil {
		return nil, err
	}
	var in updateGearDefaultPredicatesArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	if err := requireOwnedGear(ctx, deps, in.GearID, userID); err != nil {
		return nil, err
	}
	predicates, err := gearpkg.NormalizeGearDefaultPredicates(in.Predicates)
	if err != nil {
		return nil, err
	}
	g, err := updateGear(ctx, deps, userID, in.GearID, &model.GearUpdate{ApplicableSportPredicates: &predicates})
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": g.ID, "gear_id": g.ID, "predicate_count": len(predicates), "status": "ok"}, nil
}

func executeBatchSetActivityGear(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	var in preparedBatchGear
	if err := decodePrepared("batch_set_activity_gear", preparedBatchGearSchema, args, &in); err != nil {
		return nil, err
	}
	_, gearID, ok := parseStrictUUID(in.GearID)
	if !ok {
		return nil, agent.ErrToolArguments
	}
	ids, err := normalizeStrictActivityIDs(in.ActivityIDs, maxBulkTagActivityIDs)
	if err != nil || len(ids) != len(in.ActivityIDs) {
		return nil, agent.ErrToolArguments
	}
	if err := assignPrimaryGear(ctx, deps, userID, gearID, ids); err != nil {
		return nil, err
	}
	return map[string]any{"affected_count": len(ids), "gear_id": gearID, "role_key": in.RoleKey, "status": "ok"}, nil
}

func prepareBatchSetActivityGear(ctx context.Context, deps *Deps, userID string, raw json.RawMessage, selection *selectionReference) (*PreparedWrite, error) {
	in, err := decodeBatchSetActivityGearArgs(raw)
	if err != nil {
		return nil, err
	}
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return nil, err
	}
	ids, err := selection.readBound(ctx, deps, userID)
	if err != nil {
		return nil, err
	}
	args, err := json.Marshal(preparedBatchGear{GearID: in.GearID, RoleKey: in.RoleKey, ActivityIDs: ids})
	if err != nil {
		return nil, err
	}
	summary := batchSetGearSummary(gearName, len(ids))
	return &PreparedWrite{
		Args: args, Summary: summary.Text, SummaryParams: summary.Params,
		Preview: selection.describe(map[string]any{"gear_id": in.GearID, "gear_name": gearName, "role_key": in.RoleKey, "activity_count": len(ids)}, ids),
	}, nil
}

func summarizeAddGearComponent(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in addGearComponentArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	return workshopSummary("add_gear_component", map[string]any{"component": in.Name, "type": in.Type, "gear": gearName}), nil
}

func summarizeUpdateGearComponentStatus(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in updateGearComponentStatusArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	name, err := ownedComponentName(ctx, deps, in.ComponentID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	return workshopSummary("update_gear_component_status", map[string]any{"component": name, "status": in.Status}), nil
}

func summarizeRecordGearServiceEvent(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in recordGearServiceEventArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	name, err := ownedComponentName(ctx, deps, in.ComponentID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	description := ""
	if in.Description != nil {
		description = strings.TrimSpace(*in.Description)
	}
	return workshopSummary("record_gear_service_event", map[string]any{"description": description, "component": name, "date": in.PerformedAt}), nil
}

func summarizeCreateChainRotation(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	in, err := parseCreateChainRotationArgs(args)
	if err != nil {
		return WriteSummary{}, err
	}
	gearName, componentNames, err := validateChainRotationOwnership(ctx, deps, userID, in)
	if err != nil {
		return WriteSummary{}, err
	}
	return chainRotationSummary(in.Name, gearName, len(componentNames)), nil
}

func summarizeUpdateGearDefaultPredicates(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in updateGearDefaultPredicatesArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	predicates, err := gearpkg.NormalizeGearDefaultPredicates(in.Predicates)
	if err != nil {
		return WriteSummary{}, err
	}
	return workshopSummary("update_gear_default_predicates", map[string]any{"gear": gearName, "count": len(predicates)}), nil
}

func summarizeBatchSetActivityGear(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in preparedBatchGear
	if err := decodePrepared("batch_set_activity_gear", preparedBatchGearSchema, args, &in); err != nil {
		return WriteSummary{}, err
	}
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	return batchSetGearSummary(gearName, len(in.ActivityIDs)), nil
}

func requireOwnedComponent(ctx context.Context, deps *WriteExecutionDeps, componentID, userID string) (string, string, error) {
	gearID, name, err := database.OwnedComponent(ctx, deps.Tx, componentID, userID)
	return gearID, name, ownedComponentError(err)
}

func ownedComponentName(ctx context.Context, deps *Deps, componentID, userID string) (string, error) {
	_, name, err := database.OwnedComponent(ctx, deps.DB.Pool, componentID, userID)
	return name, ownedComponentError(err)
}

func parseCreateChainRotationArgs(args json.RawMessage) (createChainRotationArgs, error) {
	if err := validateArgs("create_chain_rotation", InputHelp{}, createChainRotationInputSchema, args); err != nil {
		return createChainRotationArgs{}, err
	}
	var in createChainRotationArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return createChainRotationArgs{}, err
	}
	in.GearID = strings.TrimSpace(in.GearID)
	name, err := database.RotationName(in.Name)
	if err != nil {
		return createChainRotationArgs{}, agent.ArgumentError(err)
	}
	in.Name = name
	for i := range in.ComponentIDs {
		in.ComponentIDs[i] = strings.TrimSpace(in.ComponentIDs[i])
	}
	if in.GearID == "" || len(in.ComponentIDs) < 2 {
		return createChainRotationArgs{}, agent.ErrToolArguments
	}
	return in, nil
}

func validateChainRotationOwnership(ctx context.Context, deps *Deps, userID string, in createChainRotationArgs) (string, []string, error) {
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return "", nil, err
	}
	// The workshop keeps the spare members in stock, on no gear.
	stock, err := deps.DB.WorkshopTakenOver(ctx, userID)
	if err != nil {
		return "", nil, err
	}
	rows, err := deps.DB.Pool.Query(ctx, `
		SELECT gc.id::text, gc.name
		FROM gear_components gc
		WHERE (gc.gear_id = $1 OR $4 AND gc.gear_id IS NULL) AND gc.user_id = $2 AND gc.id = ANY($3::uuid[])`,
		in.GearID, userID, in.ComponentIDs, stock,
	)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	namesByID := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return "", nil, err
		}
		namesByID[id] = name
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if len(namesByID) != len(in.ComponentIDs) {
		return "", nil, agent.ErrToolForbidden
	}
	names := make([]string, 0, len(in.ComponentIDs))
	for _, componentID := range in.ComponentIDs {
		name, ok := namesByID[componentID]
		if !ok {
			return "", nil, agent.ErrToolForbidden
		}
		names = append(names, name)
	}
	return gearName, names, nil
}

// ownedComponentError answers a part that is missing or not the user's the way
// the other ownership checks do.
func ownedComponentError(err error) error {
	if errors.Is(err, database.ErrComponentNotFound) {
		return agent.ErrToolForbidden
	}
	return err
}
