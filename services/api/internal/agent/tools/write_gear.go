package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

var createGearInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "minLength": 1},
    "gear_type": {"type": "string", "minLength": 1},
    "brand": {"type": "string"},
    "model_name": {"type": "string"},
    "scope": {"type": "string"},
    "applicable_sport_predicates": {"type": "array"},
    "attributes": {"type": "object"},
    "modifiers": {"type": "object"},
    "components": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string", "minLength": 1},
          "type": {"type": "string", "minLength": 1},
          "brand": {"type": "string"},
          "model": {"type": "string"},
          "purchase_price": {"type": "number"},
          "purchase_date": {"type": "string"},
          "weight_g": {"type": "integer"},
          "serial_number": {"type": "string"},
          "notes": {"type": "string"},
          "preset_gear_type_key": {"type": "string"}
        },
        "required": ["name", "type"],
        "additionalProperties": false
      }
    }
  },
  "required": ["name", "gear_type"],
  "additionalProperties": false
}`)

var updateGearMetadataInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {"type": "string", "minLength": 1},
    "fields": {
      "type": "object",
      "properties": {
        "name": {"type": "string", "minLength": 1},
        "brand": {"type": "string"},
        "model_name": {"type": "string"},
        "notes": {"type": "string"},
        "attribute_changes": {
          "type": "object",
          "minProperties": 1,
          "description": "Named attribute keys to set; unmentioned attributes stay unchanged. Values cannot be null; remove attributes on the gear page."
        }
      },
      "additionalProperties": false,
      "minProperties": 1
    }
  },
  "required": ["gear_id", "fields"],
  "additionalProperties": false
}`)

var retireGearInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {"type": "string", "minLength": 1},
    "retirement_date_iso": {"type": "string", "minLength": 1}
  },
  "required": ["gear_id"],
  "additionalProperties": false
}`)

var setActivityGearInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "activity_id": {"type": "string", "minLength": 1},
    "gear_id": {"type": "string", "minLength": 1},
    "role_key": {"type": "string", "enum": ["primary"]}
  },
  "required": ["activity_id", "gear_id", "role_key"],
  "additionalProperties": false
}`)

func WriteGearTools() []*Tool {
	return []*Tool{
		CreateGearTool(),
		UpdateGearMetadataTool(),
		RetireGearTool(),
		SetActivityGearTool(),
		AddGearComponentTool(),
		UpdateGearComponentStatusTool(),
		MountWorkshopPartsTool(),
		RecordGearServiceEventTool(),
		CreateChainRotationTool(),
		UpdateGearDefaultPredicatesTool(),
		BatchSetActivityGearTool(),
	}
}

func CreateGearTool() *Tool {
	return &Tool{
		Name:        "create_gear",
		Group:       GroupGear,
		Rights:      rightsIn(agent.ScopeGear),
		ForeignText: ForeignTextNone,
		// Broad for a call that sets applicable_sport_predicates: the gear then
		// becomes the default for future activities of those sports.
		Impact:               Impact{Objects: ObjectsDynamic, CountObjects: countCreateGear, BroadWhen: createGearSetsDefaults},
		Description:          "Create a new top-level gear item such as a bike, shoes, watch, or sensor after user confirmation. Do not use for components such as chains, tires, cassettes, brake pads, forks, or shocks; attach those as components. Gear without applicable_sport_predicates is not picked by default for new activities.",
		InputSchema:          createGearInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Create equipment and optional new parts in the workshop. For prices use record_receipt if available, or record the cost in Skadia." + workshopPlacementApproval,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeCreateGear,
		SummaryParams:        []string{"components", "gear", "type"},
		ExecuteWrite:         workshopWrite(executeCreateGear),
	}
}

func UpdateGearMetadataTool() *Tool {
	return &Tool{
		Name:                 "update_gear_metadata",
		Group:                GroupGear,
		Rights:               rightsIn(agent.ScopeGear),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Input:                explained,
		Description:          "Update safe metadata fields on an existing gear item after user confirmation.",
		InputSchema:          updateGearMetadataInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Update the name, brand, model, notes or attributes of confirmed equipment in the workshop." + workshopApproval,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		PrepareWrite:         prepareUpdateGearMetadata,
		SummaryForUser:       summarizeUpdateGearMetadata,
		SummaryParams:        []string{"fields", "gear"},
		ExecuteWrite:         workshopWrite(executeUpdateGearMetadata),
	}
}

func RetireGearTool() *Tool {
	return &Tool{
		Name:                 "retire_gear",
		Group:                GroupGear,
		Rights:               rightsIn(agent.ScopeGear),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Retire a whole gear item such as a bike or shoe, not a component, after user confirmation.",
		InputSchema:          retireGearInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalDescription:  "Retire equipment in the workshop. The user has to approve a retirement before today in Skadia.",
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeRetireGear,
		SummaryParams:        []string{"gear"},
		ExecuteWrite:         workshopWrite(executeRetireGear),
	}
}

func SetActivityGearTool() *Tool {
	return &Tool{
		Name:                 "set_activity_gear",
		Group:                GroupGear,
		Rights:               rightsIn(agent.ScopeGear),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Assign an owned gear item as the primary gear of an owned activity after user confirmation, replacing any previous primary gear.",
		ExternalDescription:  "Set the main gear of one of the user's activities. The change takes effect at once and replaces the gear that was set before.",
		InputSchema:          setActivityGearInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, ReadAreas: []agent.ReadScope{agent.ScopeActivities}},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeSetActivityGear,
		SummaryParams:        []string{"activity", "gear"},
		ExecuteWrite:         executeSetActivityGear,
	}
}

type createGearArgs struct {
	Name                      string                          `json:"name"`
	GearType                  string                          `json:"gear_type"`
	Brand                     *string                         `json:"brand"`
	ModelName                 *string                         `json:"model_name"`
	Scope                     string                          `json:"scope"`
	ApplicableSportPredicates *[]gearpkg.GearDefaultPredicate `json:"applicable_sport_predicates"`
	Attributes                map[string]any                  `json:"attributes"`
	Modifiers                 map[string]any                  `json:"modifiers"`
	Components                []model.GearComponentInput      `json:"components"`
}

type updateGearMetadataArgs struct {
	GearID string `json:"gear_id"`
	Fields struct {
		Name             *string        `json:"name,omitempty"`
		Brand            *string        `json:"brand,omitempty"`
		ModelName        *string        `json:"model_name,omitempty"`
		Notes            *string        `json:"notes,omitempty"`
		AttributeChanges map[string]any `json:"attribute_changes,omitempty"`
	} `json:"fields"`
}

type retireGearArgs struct {
	GearID            string  `json:"gear_id"`
	RetirementDateISO *string `json:"retirement_date_iso"`
}

type setActivityGearArgs struct {
	ActivityID string `json:"activity_id"`
	GearID     string `json:"gear_id"`
	RoleKey    string `json:"role_key"`
}

func executeCreateGear(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("create_gear", InputHelp{}, createGearInputSchema, args); err != nil {
		return nil, err
	}
	var in createGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Name) == "" || strings.TrimSpace(in.GearType) == "" {
		return nil, agent.ErrToolArguments
	}
	if err := validateAgentGearType(in.GearType); err != nil {
		return nil, err
	}
	components, err := cleanInitialGearComponents(in.Components)
	if err != nil {
		return nil, err
	}
	// Omitted sports mean none. Left unset, an account kept in the workshop
	// would get those of the type, and the gear would become the default for
	// future activities without createGearSetsDefaults reporting it.
	sports := []gearpkg.GearDefaultPredicate{}
	if in.ApplicableSportPredicates != nil {
		sports = *in.ApplicableSportPredicates
	}
	create := &model.GearCreate{
		Name:                      strings.TrimSpace(in.Name),
		Type:                      strings.TrimSpace(in.GearType),
		Scope:                     strings.TrimSpace(in.Scope),
		Brand:                     in.Brand,
		Model:                     in.ModelName,
		ApplicableSportPredicates: &sports,
		Attributes:                in.Attributes,
		Modifiers:                 in.Modifiers,
		Components:                components,
	}
	var g *model.Gear
	if err := assistantWrite(ctx, deps, userID, func(w *database.WorkshopWriter) (err error) {
		g, err = w.CreateGear(ctx, create)
		return err
	}, func() (err error) {
		g, err = deps.DB.CreateGearTx(ctx, deps.Tx, userID, create)
		return err
	}); err != nil {
		return nil, err
	}
	componentResults := make([]map[string]any, 0, len(g.Components))
	for _, component := range g.Components {
		if deps.externalWorkshop {
			componentResults = append(componentResults, map[string]any{"component_id": component.ID})
			continue
		}
		componentResults = append(componentResults, map[string]any{
			"component_id": component.ID,
			"name":         component.Name,
			"type":         component.Type,
		})
	}
	return map[string]any{"affected_id": g.ID, "gear_id": g.ID, "components": componentResults, "status": "ok"}, nil
}

func parseUpdateGearMetadataArgs(args json.RawMessage) (updateGearMetadataArgs, database.GearMetadataPatch, error) {
	if err := validateArgs("update_gear_metadata", explained, updateGearMetadataInputSchema, args); err != nil {
		return updateGearMetadataArgs{}, database.GearMetadataPatch{}, err
	}
	var in updateGearMetadataArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return in, database.GearMetadataPatch{}, err
	}
	in.GearID = strings.TrimSpace(in.GearID)
	if in.GearID == "" {
		return in, database.GearMetadataPatch{}, agent.ToolInputError("gear_id is required")
	}
	_, canonicalGearID, ok := parseStrictUUID(in.GearID)
	if !ok {
		return in, database.GearMetadataPatch{}, agent.ToolInputError("gear_id must be a UUID")
	}
	in.GearID = canonicalGearID
	if in.Fields.Name != nil {
		trimmed := strings.TrimSpace(*in.Fields.Name)
		if trimmed == "" {
			return in, database.GearMetadataPatch{}, agent.ToolInputError("fields.name must not be empty")
		}
		in.Fields.Name = &trimmed
	}
	var attrChanges map[string]any
	if in.Fields.AttributeChanges != nil {
		var err error
		attrChanges, err = parseUpdateGearAttributeChanges(in.Fields.AttributeChanges)
		if err != nil {
			return in, database.GearMetadataPatch{}, err
		}
		in.Fields.AttributeChanges = attrChanges
	}
	patch := database.GearMetadataPatch{
		Name:             trimPtr(in.Fields.Name),
		Brand:            trimPtr(in.Fields.Brand),
		Model:            trimPtr(in.Fields.ModelName),
		Notes:            in.Fields.Notes,
		AttributeChanges: attrChanges,
	}
	return in, patch, nil
}

func parseUpdateGearAttributeChanges(raw map[string]any) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, agent.ToolInputError("fields.attribute_changes must not be empty")
	}
	attrChanges := make(map[string]any, len(raw))
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		if strings.TrimSpace(key) == "" {
			return nil, agent.ToolInputError("attribute_changes keys must not be empty")
		}
		val := raw[key]
		if key == "serial_number" {
			if val == nil {
				return nil, agent.ToolInputError("serial_number cannot be removed here; edit it on the gear page")
			}
			s, ok := val.(string)
			if !ok {
				return nil, agent.ToolInputError("serial_number must be a non-empty string")
			}
			trimmed := strings.TrimSpace(s)
			if trimmed == "" {
				return nil, agent.ToolInputError("serial_number cannot be empty; remove it on the gear page")
			}
			attrChanges[key] = trimmed
			continue
		}
		if val == nil {
			if _, known := gearpkg.LookupAttribute(key); known {
				return nil, agent.ToolInputError(key + " cannot be null; remove attributes on the gear page")
			}
			return nil, agent.ToolInputError("attribute_changes values must not be null; remove attributes on the gear page")
		}
		attrChanges[key] = val
	}
	return attrChanges, nil
}

func mapGearMetadataPatchError(err error) error {
	if err == nil {
		return nil
	}
	if patchErr, ok := errors.AsType[*database.GearMetadataPatchError](err); ok {
		return agent.ToolInputError(patchErr.Message)
	}
	if invalid, ok := errors.AsType[*database.WorkshopInvalidError](err); ok {
		return mapWorkshopInvalidGearPatchError(invalid)
	}
	if errors.Is(err, database.ErrGearNotFound) {
		return agent.ErrToolForbidden
	}
	if errors.Is(err, database.ErrGearNotEditable) {
		return agent.ToolInputError("gear cannot be modified in its current review status")
	}
	if errors.Is(err, database.ErrGearWritePathChanged) {
		return fmt.Errorf("WORKSHOP_BUSY: equipment state changed while applying the update; try again")
	}
	return workshopToolError(err)
}

func mapWorkshopInvalidGearPatchError(err *database.WorkshopInvalidError) error {
	switch err.Condition {
	case database.WorkshopInvalidIdentity:
		return agent.ToolInputError("gear details are invalid")
	case database.WorkshopInvalidHistory:
		return fmt.Errorf("WORKSHOP_REVIEW_REQUIRED: %s", workshopToolExplanations[database.WorkshopConflictHistory])
	case database.WorkshopInvalidUnsettled:
		return fmt.Errorf("WORKSHOP_REVIEW_REQUIRED: %s", workshopToolExplanations[database.WorkshopConflictReview])
	case database.WorkshopInvalidInactive:
		return fmt.Errorf("WORKSHOP_BUSY: equipment state changed while applying the update; try again")
	case database.WorkshopInvalidDecided:
		return agent.ToolInputError("gear cannot be modified in its current review status")
	default:
		return agent.ToolInputError("gear update could not be applied")
	}
}

func prepareUpdateGearMetadata(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
	in, patch, err := parseUpdateGearMetadataArgs(args)
	if err != nil {
		return nil, err
	}
	if deps == nil || deps.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	gearName, err := deps.DB.PrepareGearMetadataPatch(ctx, userID, in.GearID, patch)
	if err != nil {
		if calledFromOutside(ctx) {
			return nil, externalWorkshopError(err)
		}
		return nil, mapGearMetadataPatchError(err)
	}
	preparedArgs, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	fieldNames := updateGearFieldNames(in)
	fields := strings.Join(fieldNames, ", ")
	preview := map[string]any{
		"kind":      "update_gear_metadata",
		"gear_id":   in.GearID,
		"gear_name": gearName,
		"fields":    fieldNames,
	}
	if len(in.Fields.AttributeChanges) > 0 {
		preview["attribute_keys"] = slices.Sorted(maps.Keys(in.Fields.AttributeChanges))
	}
	summary := workshopSummary("update_gear_metadata", map[string]any{"gear": gearName, "fields": fields})
	return &PreparedWrite{
		Summary: summary.Text, SummaryParams: summary.Params,
		Preview: preview,
		Args:    preparedArgs,
	}, nil
}

func executeUpdateGearMetadata(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, patch, err := parseUpdateGearMetadataArgs(args)
	if err != nil {
		return nil, err
	}
	if deps == nil || deps.DB == nil || deps.Tx == nil {
		return nil, fmt.Errorf("database transaction is not configured")
	}
	var unchanged bool
	if deps.workshop != nil {
		unchanged, err = deps.workshop.ApplyGearMetadataPatch(ctx, in.GearID, patch)
	} else {
		unchanged, err = deps.DB.ApplyGearMetadataPatchAssistant(ctx, deps.Tx, userID, in.GearID, patch)
	}
	if err != nil {
		if deps.externalWorkshop {
			return nil, err
		}
		return nil, mapGearMetadataPatchError(err)
	}
	res := map[string]any{"affected_id": in.GearID, "gear_id": in.GearID, "status": "ok"}
	if unchanged {
		res["unchanged"] = true
	}
	return res, nil
}

func updateGear(ctx context.Context, deps *WriteExecutionDeps, userID, gearID string, update *model.GearUpdate) (g *model.Gear, err error) {
	err = assistantWrite(ctx, deps, userID, func(w *database.WorkshopWriter) (err error) {
		g, err = w.UpdateGear(ctx, gearID, update)
		return err
	}, func() (err error) {
		g, err = deps.DB.UpdateGearTx(ctx, deps.Tx, gearID, update)
		return err
	})
	if err == nil && g == nil {
		err = database.ErrGearNotFound
	}
	return g, err
}

func executeRetireGear(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("retire_gear", InputHelp{}, retireGearInputSchema, args); err != nil {
		return nil, err
	}
	var in retireGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	if err := requireOwnedGear(ctx, deps, in.GearID, userID); err != nil {
		return nil, err
	}
	if err := assistantWrite(ctx, deps, userID, func(w *database.WorkshopWriter) error {
		// The workshop records the retirement at the stated date.
		var date string
		if in.RetirementDateISO != nil {
			date = strings.TrimSpace(*in.RetirementDateISO)
		}
		return w.RecordGearStatus(ctx, in.GearID, "retired", date)
	}, func() error {
		if in.RetirementDateISO != nil {
			if _, err := deps.DB.UpdateGearTx(ctx, deps.Tx, in.GearID, &model.GearUpdate{RetiredAt: trimPtr(in.RetirementDateISO)}); err != nil {
				return err
			}
		}
		return deps.DB.UpdateGearStatusTx(ctx, deps.Tx, in.GearID, userID, "retired")
	}); err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": in.GearID, "gear_id": in.GearID, "status": "ok"}, nil
}

func executeSetActivityGear(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("set_activity_gear", InputHelp{}, setActivityGearInputSchema, args); err != nil {
		return nil, err
	}
	var in setActivityGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	if err := assignPrimaryGear(ctx, deps, userID, in.GearID, []string{in.ActivityID}); err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": in.ActivityID, "activity_id": in.ActivityID, "gear_id": in.GearID, "status": "ok"}, nil
}

func assignPrimaryGear(ctx context.Context, deps *WriteExecutionDeps, userID, gearID string, activityIDs []string) error {
	impacted, err := database.SetUserPrimaryGearTx(ctx, deps.Tx, userID, gearID, activityIDs)
	if errors.Is(err, database.ErrNotFound) {
		return agent.ErrToolForbidden
	}
	if err != nil || len(impacted) == 0 {
		return err
	}
	db := deps.DB
	return appendAfterCommit(deps, func(jobCtx context.Context) {
		if err := db.RefreshDirectGearUsage(jobCtx, userID, impacted); err != nil {
			slog.Warn("agent gear assignment: refresh usage failed", "error", err)
		}
	})
}

func summarizeCreateGear(_ context.Context, _ *Deps, _ string, args json.RawMessage) (WriteSummary, error) {
	var in createGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	if err := validateAgentGearType(in.GearType); err != nil {
		return WriteSummary{}, err
	}
	return WriteSummary{
		Text:   fmt.Sprintf("Create new gear: %s (%s), components: %d", in.Name, in.GearType, len(in.Components)),
		Params: map[string]any{"gear": in.Name, "type": in.GearType, "components": len(in.Components)},
	}, nil
}

func validateAgentGearType(typeKey string) error {
	typeKey = strings.TrimSpace(typeKey)
	if _, ok := gearpkg.LookupGearType(typeKey); ok {
		return nil
	}
	if _, ok := gearpkg.LookupComponentType(typeKey); ok {
		return agent.ToolInputError("gear_type names a component; add it to its gear with add_gear_component")
	}
	return agent.ToolInputError("gear_type is unknown")
}

func cleanInitialGearComponents(in []model.GearComponentInput) ([]model.GearComponentInput, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]model.GearComponentInput, 0, len(in))
	for _, component := range in {
		component.ID = ""
		component.Name = strings.TrimSpace(component.Name)
		componentType, err := normalizeAgentComponentType(component.Type)
		if err != nil {
			return nil, err
		}
		component.Type = componentType
		if component.Name == "" || component.Type == "" {
			return nil, agent.ErrToolArguments
		}
		out = append(out, component)
	}
	return out, nil
}

func normalizeAgentComponentType(typeKey string) (string, error) {
	typeKey = strings.TrimSpace(typeKey)
	if typeKey == "" {
		return "", agent.ErrToolArguments
	}
	if key, ok := gearpkg.Schema.ComponentTypeResolver().Resolve(typeKey); ok {
		return key, nil
	}
	return "", agent.ToolInputError("the component type is unknown")
}

func summarizeUpdateGearMetadata(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	in, _, err := parseUpdateGearMetadataArgs(args)
	if err != nil {
		return WriteSummary{}, err
	}
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	fields := strings.Join(updateGearFieldNames(in), ", ")
	return workshopSummary("update_gear_metadata", map[string]any{"gear": gearName, "fields": fields}), nil
}

func summarizeRetireGear(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in retireGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	return workshopSummary("retire_gear", map[string]any{"gear": gearName}), nil
}

func summarizeSetActivityGear(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in setActivityGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	gearName, err := ownedGearName(ctx, deps, in.GearID, userID)
	if err != nil {
		return WriteSummary{}, err
	}
	params := map[string]any{"gear": gearName}
	activityName, err := ownedActivityName(ctx, deps, in.ActivityID, userID, params)
	if err != nil {
		return WriteSummary{}, err
	}
	return WriteSummary{
		Text:   fmt.Sprintf("Assign gear %s to activity %s as primary. Any previous primary gear is replaced.", gearName, activityName),
		Params: params,
	}, nil
}

func requireOwnedGear(ctx context.Context, deps *WriteExecutionDeps, gearID, userID string) error {
	owned, err := database.GearOwnedByOn(ctx, deps.Tx, gearID, userID)
	if err != nil {
		return err
	}
	if !owned {
		return agent.ErrToolForbidden
	}
	return nil
}

func requireOwnedActivity(ctx context.Context, deps *WriteExecutionDeps, activityID, userID string) error {
	owned, err := deps.DB.ActivityOwnedBy(ctx, activityID, userID)
	if err != nil {
		return err
	}
	if !owned {
		return agent.ErrToolForbidden
	}
	return nil
}

func ownedGearName(ctx context.Context, deps *Deps, gearID, userID string) (string, error) {
	owned, err := deps.DB.GearOwnedBy(ctx, gearID, userID)
	if err != nil {
		return "", err
	}
	if !owned {
		return "", agent.ErrToolForbidden
	}
	g, err := deps.DB.GetGear(ctx, gearID)
	if err != nil {
		return "", err
	}
	if g == nil {
		return "", database.ErrGearNotFound
	}
	return g.Name, nil
}

func ownedActivityName(ctx context.Context, deps *Deps, activityID, userID string, params map[string]any) (string, error) {
	owned, err := deps.DB.ActivityOwnedBy(ctx, activityID, userID)
	if err != nil {
		return "", err
	}
	if !owned {
		return "", agent.ErrToolForbidden
	}
	a, err := deps.DB.GetActivity(ctx, activityID)
	if err != nil {
		return "", err
	}
	return activitySummaryName(a, userID, params)
}

func activitySummaryName(a *model.Activity, userID string, params map[string]any) (string, error) {
	// The activity can disappear between checking ownership and loading it.
	if a == nil || a.UserID != database.CanonicalUUID(userID) {
		return "", agent.ErrToolForbidden
	}
	name := ""
	if a.DisplayTitle != nil {
		name = singleLineName(*a.DisplayTitle)
	}
	if name == "" {
		date := rules.LocalActivityTime(a.StartedAt, a.Timezone).Format(time.DateOnly)
		params["activity_sport"] = a.SportType
		params["activity_date"] = date
		name = a.SportType + " " + date
	}
	params["activity"] = name
	return name, nil
}

func updateGearFieldNames(in updateGearMetadataArgs) []string {
	var fields []string
	if in.Fields.Name != nil {
		fields = append(fields, "name")
	}
	if in.Fields.Brand != nil {
		fields = append(fields, "brand")
	}
	if in.Fields.ModelName != nil {
		fields = append(fields, "model_name")
	}
	if in.Fields.Notes != nil {
		fields = append(fields, "notes")
	}
	fields = append(fields, slices.Sorted(maps.Keys(in.Fields.AttributeChanges))...)
	if len(fields) == 0 {
		fields = append(fields, "metadata")
	}
	return fields
}

func trimPtr(s *string) *string {
	if s == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*s)
	return &trimmed
}

// Use the same sentences for the initial summary and for a name that
// changed before the transaction acquired the workshop lock.
func workshopSummary(tool string, p map[string]any) WriteSummary {
	var text string
	switch tool {
	case "update_gear_metadata":
		text = fmt.Sprintf("Update gear %s: %s", p["gear"], p["fields"])
	case "retire_gear":
		text = fmt.Sprintf("Retire gear %s", p["gear"])
	case "create_chain_rotation":
		text = fmt.Sprintf("Create chain rotation %s for gear %s with %v components", p["name"], p["gear"], p["count"])
	case "add_gear_component":
		text = fmt.Sprintf("Add component %s (%s) to gear %s", p["component"], p["type"], p["gear"])
	case "update_gear_component_status":
		text = fmt.Sprintf("Set status of component %s to %s", p["component"], p["status"])
	case "record_gear_service_event":
		description := p["description"]
		if description == "" {
			description = "Service event"
		}
		text = fmt.Sprintf("Record %s for component %s on %s", description, p["component"], p["date"])
	case "mount_workshop_parts":
		text = "Install 1 workshop part"
		if p["count"] != 1 {
			text = fmt.Sprintf("Install %v workshop parts", p["count"])
		}
	case "update_gear_default_predicates":
		text = fmt.Sprintf("Replace default predicates of gear %s (%v predicates)", p["gear"], p["count"])
	}
	return WriteSummary{Text: text, Params: p}
}
