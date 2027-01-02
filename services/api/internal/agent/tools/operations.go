package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// ExternalWritePolicy is opt-in. Enabled tools must prepare deterministically
// and write exclusively in the supplied transaction.
type ExternalWritePolicy struct {
	// CreateBatch is the envelope schema for an external creation-only batch.
	// The tool validates each item independently against its advertised schema.
	CreateBatch json.RawMessage
	Mode        ExternalWriteMode
	Unavailable string
	// MayNeedApproval says that the preparation of a direct tool can decide
	// that the user has to release this one change.
	MayNeedApproval bool
	// ReadAreas must be readable too, because the change touches them.
	ReadAreas []agent.ReadScope
	// ServerFields are arguments a program can neither see nor send.
	ServerFields []string
}

// The states of a change from outside. Expired and ended are read off and never
// stored, see database.AgentOperationStateSQL.
const (
	OperationPending  = "pending"
	OperationExecuted = "executed"
	OperationDeclined = "declined"
	OperationExpired  = "expired"
	OperationEnded    = "ended"
)

// ExternalApprovalNeed says whether the user releases a change from outside.
type ExternalApprovalNeed string

const (
	ApprovalNever     ExternalApprovalNeed = "never"
	ApprovalSometimes ExternalApprovalNeed = "sometimes"
	ApprovalAlways    ExternalApprovalNeed = "always"
)

type ExternalWriteMode string

const (
	ExternalDirect   ExternalWriteMode = "direct"
	ExternalApproval ExternalWriteMode = "approval"
)

func (p ExternalWritePolicy) Enabled() bool {
	return p.Unavailable == "" && (p.Mode == ExternalDirect || p.Mode == ExternalApproval)
}

// externalApproval says whether the user releases the changes of the tool.
func (t *Tool) externalApproval() ExternalApprovalNeed {
	switch {
	case t.ExternalWrite.Mode == ExternalApproval:
		return ApprovalAlways
	case t.ExternalWrite.MayNeedApproval:
		return ApprovalSometimes
	}
	return ApprovalNever
}

// externalArea is the area a program must be allowed to change.
func (t *Tool) externalArea() agent.ReadScope {
	if !t.allowsExternalWrite() || len(t.Rights.Areas) == 0 {
		return ""
	}
	return t.Rights.Areas[0]
}

// mayChange reports whether an access was granted the change of a write tool:
// the assistant the tool itself, a program outside of Skadia its area.
func (t *Tool) mayChange(access agent.AccessRef, rights agent.AccessRights) bool {
	if access.IsExternal() {
		area := t.externalArea()
		return area != "" && rights.CanChange(area)
	}
	return rights.CanWrite(t.Name)
}

// inputHelpFor returns how the tool answers arguments of an access it cannot
// use. Nobody corrects a program, so it always learns the field of a change.
func (t *Tool) inputHelpFor(access agent.AccessRef) InputHelp {
	help := t.Input
	if access.IsExternal() && t.Permission != PermissionRead {
		help.Explain = true
	}
	return help
}

// inputFor returns the arguments an access can send.
func (t *Tool) inputFor(access agent.AccessRef) json.RawMessage {
	if !access.IsExternal() || len(t.ExternalWrite.ServerFields) == 0 {
		return t.InputSchema
	}
	var schema map[string]json.RawMessage
	var properties map[string]json.RawMessage
	err := json.Unmarshal(t.InputSchema, &schema)
	if err == nil {
		err = json.Unmarshal(schema["properties"], &properties)
	}
	for _, name := range t.ExternalWrite.ServerFields {
		if _, known := properties[name]; !known && err == nil {
			err = fmt.Errorf("no argument %s", name)
		}
		delete(properties, name)
	}
	if err == nil {
		schema["properties"], err = json.Marshal(properties)
	}
	var out json.RawMessage
	if err == nil {
		out, err = json.Marshal(schema)
	}
	if err != nil {
		panic(fmt.Sprintf("arguments of %s for programs outside of Skadia: %v", t.Name, err))
	}
	return out
}

// Direct writes affect one object or create new ones without modifying existing ones.
// Workshop tools also accept compound requests. The journal plan must
// independently prove that their effects qualify for direct execution.
func (t *Tool) allowsExternalWrite() bool {
	if !t.ExternalWrite.Enabled() || t.RequiresAdmin || t.Bound != nil || t.ExecuteWrite == nil {
		return false
	}
	return t.ExternalWrite.Mode == ExternalApproval ||
		(t.Permission == PermissionWriteSafe && (t.Impact.Objects == ObjectsOne || t.Workshop && t.ExternalWrite.MayNeedApproval ||
			t.Audience == AudienceExternal && t.Impact.Objects == ObjectsMany && len(t.ExternalWrite.CreateBatch) > 0))
}

// RequestIDPattern is the form of the ID a program gives each of its changes.
const RequestIDPattern = `^[A-Za-z0-9._:-]{8,64}$`

var (
	ErrOperationResultUnavailable = errors.New("change saved, retry with the same request ID to retrieve its result")
	ErrOperationConflict          = errors.New("request ID already used for a different change")
	ErrOperationUnknown           = errors.New("change outcome unknown, retry with the same request ID")
	ErrOperationNotFound          = errors.New("change not found")
	requestIDPattern              = regexp.MustCompile(RequestIDPattern)
)

type OperationRequest struct {
	UserID              string
	Access              agent.AccessRef
	RequestID, ToolName string
	Args                json.RawMessage
}

// OperationStatus is the entire view available to the originating program.
type OperationStatus struct {
	ToolName, RequestID, State string
	RequestedAt                time.Time
	Result                     json.RawMessage
}

// AccountOperation is for the account holder only. The original request,
// including any private values, is never part of either view.
type AccountOperation struct {
	ID                                               int64
	AccessID, AccessName, ToolName, RequestID, State string
	RequestedAt, ExpiresAt                           time.Time
	CompletedAt                                      *time.Time
	AccessEnded, NeedsApproval                       bool
	Summary                                          string
	Params, Preview                                  json.RawMessage
	PreviewHash                                      string
}

func accountView(o database.AgentOperation) AccountOperation {
	return AccountOperation{ID: o.ID, AccessID: o.AccessID, AccessName: o.AccessName, ToolName: o.ToolName,
		RequestID: o.RequestID, State: o.State, RequestedAt: o.RequestedAt, ExpiresAt: o.ExpiresAt,
		CompletedAt: o.CompletedAt, AccessEnded: o.AccessEnded, NeedsApproval: o.NeedsApproval, Summary: o.Summary, Params: o.Params, Preview: o.Preview, PreviewHash: o.PreviewHash}
}

func operationCallID(id string) string {
	h := sha256.Sum256([]byte(id))
	return database.OperationCallPrefix + hex.EncodeToString(h[:])
}

func operationUUID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && id == parsed.String()
}

func (e *ExecutionEnvelope) operationAccount(ctx context.Context, user string, access agent.AccessRef) (context.Context, error) {
	if !operationUUID(user) || e == nil || e.Deps == nil || e.Deps.DB == nil || e.Registry == nil {
		return ctx, agent.ErrToolForbidden
	}
	from := agent.AccessFrom(ctx)
	if from != (agent.AccessRef{}) && from != access {
		return ctx, agent.ErrToolForbidden
	}
	if access == (agent.AccessRef{}) {
		if viewer, ok := dbaccount.Viewer(ctx); !ok || viewer != user {
			return ctx, agent.ErrToolForbidden
		}
	} else if !access.IsExternal() || !operationUUID(access.ExternalID()) {
		return ctx, agent.ErrToolForbidden
	}
	return e.account(ctx, user)
}

func (e *ExecutionEnvelope) operations(ctx context.Context, user string, f database.OperationFilter) (rows []database.AgentOperation, err error) {
	err = e.Deps.DB.WithUserTx(ctx, user, func(tx pgx.Tx) error {
		var readErr error
		rows, readErr = database.AgentOperationsTx(ctx, tx, user, f)
		return readErr
	})
	return rows, err
}

type OperationPage struct {
	AccessID string
	Pending  bool
	Before   int64
	Limit    int
}

// ListOperations returns newest first. Pass the last ID as Before to continue.
func (e *ExecutionEnvelope) ListOperations(ctx context.Context, user string, page OperationPage) ([]AccountOperation, error) {
	ctx, err := e.operationAccount(ctx, user, agent.AccessRef{})
	if err != nil {
		return nil, err
	}
	if page.Before < 0 || page.AccessID != "" && !operationUUID(page.AccessID) {
		return nil, ErrOperationNotFound
	}
	if page.Limit == 0 {
		page.Limit = 20
	}
	rows, err := e.operations(ctx, user, database.OperationFilter{AccessID: page.AccessID, Pending: page.Pending, Before: page.Before, Limit: min(100, max(1, page.Limit))})
	if err != nil {
		return nil, err
	}
	out := make([]AccountOperation, len(rows))
	for i, o := range rows {
		out[i] = accountView(o)
	}
	return out, nil
}

// OperationStatuses returns one change, or the last twenty of this access.
func (e *ExecutionEnvelope) OperationStatuses(ctx context.Context, user string, access agent.AccessRef, id string) ([]OperationStatus, error) {
	ctx, err := e.operationAccount(ctx, user, access)
	if err != nil || !access.IsExternal() {
		return nil, agent.ErrToolForbidden
	}
	f := database.OperationFilter{AccessID: access.ExternalID(), Limit: 20}
	if id != "" {
		if !requestIDPattern.MatchString(id) {
			return nil, ErrOperationNotFound
		}
		f.CallID = operationCallID(id)
	}
	rights, err := e.rights(ctx, user, access)
	if err != nil {
		return nil, err
	}
	rows, err := e.operations(ctx, user, f)
	if err != nil {
		return nil, err
	}
	if id != "" && len(rows) == 0 {
		return nil, ErrOperationNotFound
	}
	out := make([]OperationStatus, len(rows))
	for i, o := range rows {
		if o.State == OperationEnded {
			return nil, ErrOperationNotFound
		}
		out[i] = e.programView(ctx, access, o, rights)
	}
	return out, nil
}

func statusOnly(o database.AgentOperation) OperationStatus {
	return OperationStatus{ToolName: o.ToolName, RequestID: o.RequestID, RequestedAt: o.RequestedAt, State: o.State}
}

func (e *ExecutionEnvelope) programView(ctx context.Context, access agent.AccessRef, o database.AgentOperation, rights agent.AccessRights) OperationStatus {
	out := statusOnly(o)
	t, ok := e.Registry.Get(o.ToolName)
	if !ok || !t.allowsExternalWrite() || o.State != OperationExecuted {
		return out
	}
	if e.Registry.decide(t.Name, decision{listing: true, access: access, rights: rights, capability: func(t *Tool) error { return requireToolCapabilities(ctx, e.Deps, t) }}) == nil && missingScopes(t.Name, o.Scopes, rights) == nil {
		out.Result = o.Result
	}
	return out
}

func missingScopes(name string, scopes []string, rights agent.AccessRights) error {
	var missing []agent.ReadScope
	for _, s := range scopes {
		if !rights.CanRead(agent.ReadScope(s)) {
			missing = append(missing, agent.ReadScope(s))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &agent.AccessDeniedError{Tool: name, Reason: agent.ToolUnavailableDisabledByUser, Areas: missing}
}
