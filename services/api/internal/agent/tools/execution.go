package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

type ToolExecutionRequest struct {
	UserID     string
	SessionID  string
	ToolCallID string
	ToolName   string
	Args       json.RawMessage
	Confirmed  bool
	AuditMode  AuditMode
	IsAdmin    bool
}

type PreparedConfirmation struct {
	// ImmediateResult is set only for a newly completed, unchanged assignment.
	ImmediateResult map[string]any
	Summary         string
	SummaryParams   map[string]any
	ExpiresAt       time.Time
	Cached          *json.RawMessage
	Response        <-chan agent.ConfirmResponse
}

type ExecutionEnvelope struct {
	launchSaved func(func()) // nil starts a goroutine per callback.
	Registry    *Registry
	Deps        *Deps
}

func NewExecutionEnvelope(reg *Registry, deps *Deps) *ExecutionEnvelope {
	return &ExecutionEnvelope{Registry: reg, Deps: deps}
}

func (e *ExecutionEnvelope) PrepareConfirmation(ctx context.Context, req ToolExecutionRequest) (*PreparedConfirmation, error) {
	prepared, err := e.PrepareAction(ctx, ConfirmableActionRequest{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   req.ToolName,
		Args:       req.Args,
		Caller:     CallerContext{Transport: "internal_chat", IsAdmin: req.IsAdmin},
	})
	if err != nil {
		return nil, err
	}
	if prepared.ImmediateResult != nil {
		return &PreparedConfirmation{ImmediateResult: prepared.ImmediateResult}, nil
	}
	if prepared.Status != ActionStatusPending {
		status, err := e.GetActionStatus(ctx, prepared.ActionID, req.UserID)
		if err != nil {
			return nil, err
		}
		cached := append(json.RawMessage(nil), status.Detail...)
		return &PreparedConfirmation{Cached: &cached}, nil
	}
	return &PreparedConfirmation{Summary: prepared.Summary, SummaryParams: prepared.SummaryParams, ExpiresAt: prepared.ExpiresAt, Response: prepared.Response}, nil
}

// executePreview runs an authorized call of a preview tool.
func (e *ExecutionEnvelope) executePreview(ctx context.Context, tool *Tool, req ToolExecutionRequest) (any, error) {
	if tool.Name == "dry_run_rule" {
		return e.previewRule(ctx, tool, req)
	}
	detail, executed, err := e.audit().WithAuditSlot(ctx, previewAuditRow(tool, req, req.Args), func(ctx context.Context, _ pgx.Tx) (json.RawMessage, error) {
		return e.preview(ctx, tool, req, &PreviewExecutionDeps{Readonly: e.Deps.Readonly, SQLAgent: e.Deps.SQLAgent})
	})
	// A preview must describe this request, even when a provider reuses
	// an ID belonging to a different tool or a finished operation.
	if errors.Is(err, agent.ErrAuditInFlight) || (err == nil && !executed) {
		return nil, agent.ErrReadAuditConflict
	}
	if err != nil {
		return nil, err
	}
	return decodePreview(detail)
}

// previewRule needs both pools for the calculation, so unlike other previews
// it must not keep the connection of the audit entry until it is done.
func (e *ExecutionEnvelope) previewRule(ctx context.Context, tool *Tool, req ToolExecutionRequest) (any, error) {
	return e.runReserved(ctx, previewAuditRow(tool, req, agent.PublicRulePreviewArgs(req.Args)), func() (any, json.RawMessage, error) {
		detail, err := e.preview(ctx, tool, req, &PreviewExecutionDeps{
			Readonly: e.Deps.Readonly,
			rules:    bindRulePreviewReads(e.Deps, req.UserID),
		})
		if err != nil {
			return nil, detail, err
		}
		out, err := decodePreview(detail)
		return out, detail, err
	})
}

func previewAuditRow(tool *Tool, req ToolExecutionRequest, args json.RawMessage) database.AgentAuditRow {
	return database.AgentAuditRow{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   tool.Name,
		Args:       auditArgsJSON(args),
	}
}

// preview returns the detail for the audit entry, also for an error.
func (e *ExecutionEnvelope) preview(ctx context.Context, tool *Tool, req ToolExecutionRequest, deps *PreviewExecutionDeps) (json.RawMessage, error) {
	result, err := tool.ExecutePreview(dbaccount.AsReadOnly(ctx), deps, req.UserID, req.Args)
	if err != nil {
		detail, _ := json.Marshal(map[string]string{"error": sanitizeAuditError(err.Error())})
		return detail, err
	}
	return json.Marshal(sanitizeAuditValue(result))
}

func decodePreview(detail json.RawMessage) (any, error) {
	var out any
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// runReserved commits the audit entry before the call runs and its outcome
// afterwards. No connection stays checked out in between. The result is only
// returned once its outcome is recorded.
func (e *ExecutionEnvelope) runReserved(ctx context.Context, entry database.AgentAuditRow, run func() (any, json.RawMessage, error)) (any, error) {
	if e.Deps.DB == nil || e.Deps.Audit == nil {
		return nil, fmt.Errorf("audited read tool requires audit storage")
	}
	claimed, row, err := e.Deps.Audit.ClaimPending(ctx, entry)
	if err != nil {
		return nil, err
	}
	// Reads and previews never reuse an earlier call, even with identical arguments.
	if !claimed || row == nil || row.ResultStatus != "pending" {
		return nil, agent.ErrReadAuditConflict
	}
	result, detail, execErr := run()
	status := "executed"
	if execErr != nil {
		status = "error"
	}
	// The reservation is already committed, even if the read was cancelled.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := e.Deps.Audit.CompleteRead(auditCtx, entry.UserID, row.ID, status, detail); err != nil {
		return nil, err
	}
	return result, execErr
}

func (e *ExecutionEnvelope) ExecuteConfirmed(ctx context.Context, req ToolExecutionRequest) (any, error) {
	ctx, err := e.account(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	if e == nil || e.Deps == nil || e.Deps.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	row, err := e.readAudit(ctx, req.UserID, func(q database.Querier) (*database.AgentAuditRow, error) {
		return e.loadAuditSlot(ctx, q, req.UserID, req.SessionID, req.ToolCallID)
	})
	if err != nil {
		return nil, err
	}
	if row.ToolName != req.ToolName {
		return nil, fmt.Errorf("audit row tool mismatch: got %s, want %s", row.ToolName, req.ToolName)
	}
	return e.executeLoadedAction(ctx, formatActionID(row.ID), row, nil, decodeAuditResult)
}

func (e *ExecutionEnvelope) RecordDeclined(ctx context.Context, req ToolExecutionRequest, reason string) error {
	ctx, err := e.account(ctx, req.UserID)
	if err != nil {
		return err
	}
	if e.boundWrite(req.ToolName) != nil {
		row, err := e.readAudit(ctx, req.UserID, func(q database.Querier) (*database.AgentAuditRow, error) {
			return e.loadAuditSlot(ctx, q, req.UserID, req.SessionID, req.ToolCallID)
		})
		if err != nil {
			return err
		}
		return e.RecordDeclinedAction(ctx, formatActionID(row.ID), req.UserID, reason)
	}
	status := "declined"
	if reason == "timeout" {
		status = "timeout"
	}
	tx, auditRow, err := e.beginPendingAuditTx(ctx, req)
	if err != nil {
		return err
	}
	if tx == nil {
		return nil
	}
	defer tx.Rollback(ctx)
	if err := checkNonInteractive(auditRow); err != nil {
		return err
	}
	detail, _ := json.Marshal(map[string]string{"reason": reason})
	if err := e.Deps.DB.CompletePendingAuditWithSource(ctx, tx, auditRow.ID, status, declinedAuditSource(reason), detail); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if e.Deps != nil && e.Deps.Confirm != nil {
		e.Deps.Confirm.CancelAction(ctx, formatActionID(auditRow.ID))
	}
	return tx.Commit(ctx)
}

func (e *ExecutionEnvelope) writeTool(name string) (*Tool, error) {
	if e == nil || e.Registry == nil {
		return nil, fmt.Errorf("registry is not configured")
	}
	tool, ok := e.Registry.Get(name)
	if !ok {
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
	if tool.Permission == PermissionRead {
		return nil, fmt.Errorf("tool is not a write tool: %s", name)
	}
	if tool.ExecuteWrite == nil {
		return nil, fmt.Errorf("write tool has no executor: %s", name)
	}
	return tool, nil
}

func (e *ExecutionEnvelope) audit() *agent.AuditWriter {
	if e == nil || e.Deps == nil {
		return nil
	}
	return e.Deps.Audit
}

func (e *ExecutionEnvelope) beginPendingAuditTx(ctx context.Context, req ToolExecutionRequest) (pgx.Tx, *database.AgentAuditRow, error) {
	if e == nil || e.Deps == nil || e.Deps.DB == nil || e.Deps.DB.Pool == nil {
		return nil, nil, fmt.Errorf("database is not configured")
	}
	tx, err := e.Deps.DB.BeginAuditSlot(ctx, req.UserID, req.SessionID, req.ToolCallID, true)
	if err != nil {
		return nil, nil, err
	}
	row, err := e.loadAuditSlot(ctx, tx, req.UserID, req.SessionID, req.ToolCallID)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, nil, err
	}
	if row.ResultStatus != "pending" {
		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			return nil, nil, err
		}
		return nil, row, nil
	}
	return tx, row, nil
}

func decodeAuditResult(row *database.AgentAuditRow) (any, error) {
	if row == nil {
		return nil, fmt.Errorf("audit row is missing")
	}
	if row.ResultStatus == "error" {
		return nil, fmt.Errorf("cached write tool error: %s", string(row.ResultDetail))
	}
	var out any
	if len(row.ResultDetail) > 0 {
		if err := json.Unmarshal(row.ResultDetail, &out); err != nil {
			return nil, err
		}
		var detail actionDetail
		if err := json.Unmarshal(row.ResultDetail, &detail); err == nil && detail.Result != nil {
			return detail.Result, nil
		}
	}
	return out, nil
}

var errNoAuditSlot = errors.New("pending audit row not found")

func (e *ExecutionEnvelope) loadAuditSlot(ctx context.Context, q database.Querier, userID, sessionID, toolCallID string) (*database.AgentAuditRow, error) {
	row, err := e.scanActionAuditRow(q.QueryRow(ctx, actionAuditSelect+" WHERE user_id=$1 AND session_id=$2 AND tool_call_id=$3", userID, sessionID, toolCallID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoAuditSlot
	}
	return row, err
}

// ValidateToolArgs validates call arguments against the tool's input schema.
func ValidateToolArgs(tool *Tool, args json.RawMessage) error {
	return validateArgs(tool.Name, tool.InputSchema, args)
}

// The schema validator compares JSON numbers as big.Rat. Its decimal
// conversion can fail for extreme exponents, including fractional digits
// that push the effective exponent below the lower limit.
func hasExtremeExponent(value any) bool {
	switch v := value.(type) {
	case json.Number:
		const limit = 1000
		mantissa := v.String()
		var exponent int64
		if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
			n, err := strconv.ParseInt(mantissa[i+1:], 10, 32)
			if err != nil || n < -limit || n > limit {
				return true
			}
			mantissa, exponent = mantissa[:i], n
		}
		if _, fraction, ok := strings.Cut(mantissa, "."); ok {
			return exponent-int64(len(fraction)) < -limit
		}
	case []any:
		return slices.ContainsFunc(v, hasExtremeExponent)
	case map[string]any:
		for _, child := range v {
			if hasExtremeExponent(child) {
				return true
			}
		}
	}
	return false
}

// Only identify known distance bounds in aggregate calls. Other arguments
// may contain arbitrary keys, including inside nested selections.
func exponentInputError(toolName string, instance any) agent.ToolInputError {
	switch toolName {
	case "aggregate_stats", "aggregate_time_series", "compare_periods":
		fields, _ := instance.(map[string]any)
		for _, field := range aggregateDistanceBounds {
			if n, ok := fields[field].(json.Number); ok && hasExtremeExponent(n) {
				return distanceRangeError(field)
			}
		}
	}
	return agent.ToolInputError("number exponent is out of range")
}

func validateArgs(toolName string, schema json.RawMessage, args json.RawMessage) error {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if err := validateSchema(toolName, schema); err != nil {
		return err
	}
	var schemaDoc any
	if err := json.Unmarshal(schema, &schemaDoc); err != nil {
		return err
	}
	compiler := jsonschema.NewCompiler()
	url := fmt.Sprintf("agent/tools/%s.args.schema.json", toolName)
	if err := compiler.AddResource(url, schemaDoc); err != nil {
		return err
	}
	compiled, err := compiler.Compile(url)
	if err != nil {
		return err
	}
	return validateInstance(toolName, compiled, args)
}

func validateInstance(toolName string, compiled *jsonschema.Schema, args json.RawMessage) error {
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if toolName == "dry_run_rule" {
		if err != nil || hasExtremeExponent(instance) || compiled.Validate(instance) != nil {
			return agent.ToolInputError("invalid rule preview arguments: check source, dates and limits")
		}
		return nil
	}
	if err == nil {
		if hasExtremeExponent(instance) {
			return exponentInputError(toolName, instance)
		}
		err = compiled.Validate(instance)
	}
	return validateToolInput(toolName, compiled, args, err)
}

func validateToolInput(toolName string, compiled *jsonschema.Schema, args json.RawMessage, err error) error {
	if invalid, ok := errors.AsType[*jsonschema.ValidationError](err); ok {
		if err := retiredRouteInputError(toolName, args); err != "" {
			return err
		}
		switch toolName {
		case "get_activity_detail", "get_activity_tags", "query_activities", "aggregate_stats", "aggregate_time_series", "query_records", "compare_periods", "search_routes",
			"tag_activity", "bulk_tag_activities", "batch_set_activity_gear", "update_gear_metadata", "record_health_metric",
			"list_automation_rules", "list_tags", "get_isochrone", weatherToolName,
			"resolve_route_place", "resolve_route_feature", "resolve_user_location", "geocode_place", "get_routing_coverage", "analyze_route_points",
			"get_agent_service_status", "plan_route", "plan_route_between", "query_coverage", "list_routing_profiles", "suggest_route_goal", "create_routing_profile_variant":
			return schemaInputError(compiled, invalid)
		}
	}
	switch toolName {
	case "list_automation_rules", "list_tags":
		if err != nil {
			return agent.ToolInputError("use a JSON object with valid list arguments")
		}
		_, err = parseCatalogArgs(args, 0)
		return err
	case "record_health_metric":
		if err != nil {
			return agent.ToolInputError("arguments must be a valid JSON object with finite numbers")
		}
		_, err = parseHealthMetric(args)
		return err
	case weatherToolName:
		if err != nil {
			return agent.ToolInputError("arguments must be a valid JSON object with finite numbers")
		}
		_, err = parseWeatherRequest(args)
		return err
	}
	if toolName == "run_sql" && (err != nil || agent.SQLArgument(args) == "") {
		return agent.ErrSQLArguments
	}
	return err
}

// Report one correction at a time. Only schema-defined names and constraints
// may reach the model, never a supplied property name or rejected value.
func schemaInputError(schema *jsonschema.Schema, invalid *jsonschema.ValidationError) agent.ToolInputError {
	for len(invalid.Causes) > 0 {
		invalid = invalid.Causes[0]
	}
	if len(invalid.InstanceLocation) == 0 {
		return translateRootSchemaInputError(invalid.ErrorKind)
	}
	path, inArray, ok := resolveSchemaInputPath(schema, invalid.InstanceLocation)
	if !ok {
		return "arguments contain an unknown field"
	}
	return translateFieldSchemaInputError(path, inArray, invalid.ErrorKind)
}

func resolveSchemaInputPath(schema *jsonschema.Schema, location []string) ([]string, bool, bool) {
	cur := schema
	var path []string
	var inArray bool
	for _, seg := range location {
		if cur == nil {
			break
		}
		if prop := cur.Properties[seg]; prop != nil {
			path = append(path, seg)
			cur = prop
			continue
		}
		if cur.Items2020 != nil {
			inArray = true
			cur = cur.Items2020
			continue
		}
		if item, ok := cur.Items.(*jsonschema.Schema); ok && item != nil {
			inArray = true
			cur = item
			continue
		}
		// The caller made up the name of an entry, so it is not repeated.
		if entry, ok := cur.AdditionalProperties.(*jsonschema.Schema); ok && entry != nil {
			inArray = true
			cur = entry
			continue
		}
		return nil, false, false
	}
	return path, inArray, len(path) > 0
}

func translateRootSchemaInputError(errorKind jsonschema.ErrorKind) agent.ToolInputError {
	if required, ok := errorKind.(*kind.Required); ok && len(required.Missing) > 0 {
		return agent.ToolInputError(required.Missing[0] + " is required")
	}
	if _, ok := errorKind.(*kind.AdditionalProperties); ok {
		return "arguments contain an unknown field"
	}
	return "arguments must be an object"
}

func translateFieldSchemaInputError(path []string, inArray bool, errorKind jsonschema.ErrorKind) agent.ToolInputError {
	field := strings.Join(path, ".")
	if _, ok := errorKind.(*kind.AdditionalProperties); ok {
		return agent.ToolInputError(field + " contains an unknown field")
	}
	if required, ok := errorKind.(*kind.Required); ok && len(required.Missing) > 0 {
		return agent.ToolInputError(field + "." + required.Missing[0] + " is required")
	}
	if path[len(path)-1] == "country_codes" {
		if !inArray {
			return "country_codes must be an array of two-letter codes"
		}
		return "country_codes must contain two-letter codes"
	}
	switch rule := errorKind.(type) {
	case *kind.Type:
		want := strings.Join(slices.Sorted(slices.Values(rule.Want)), " or ")
		if inArray {
			return agent.ToolInputError(field + " entries must be " + want)
		}
		return agent.ToolInputError(field + " must be " + want)
	case *kind.Enum:
		return agent.ToolInputError(field + " must be a listed value")
	case *kind.Minimum:
		switch rule.Want.Sign() {
		case 0:
			return agent.ToolInputError(field + " must be non-negative")
		case -1:
			return agent.ToolInputError(field + " must be at least " + rule.Want.RatString())
		}
		return agent.ToolInputError(field + " must be positive")
	case *kind.Maximum:
		return agent.ToolInputError(field + " must be at most " + rule.Want.RatString())
	case *kind.MinLength:
		return agent.ToolInputError(field + " must not be empty")
	case *kind.MinProperties:
		return agent.ToolInputError(field + " must not be empty")
	case *kind.MinItems:
		return agent.ToolInputError(fmt.Sprintf("%s must contain at least %d entries", field, rule.Want))
	case *kind.MaxItems:
		return agent.ToolInputError(fmt.Sprintf("%s must contain at most %d entries", field, rule.Want))
	}
	return agent.ToolInputError(field + " has an invalid value")
}
