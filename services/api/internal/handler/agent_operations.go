package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// AgentOperations are the changes of connected programs, as the signed-in user
// sees and decides them.
type AgentOperations interface {
	ListOperations(ctx context.Context, user string, page tools.OperationPage) ([]tools.AccountOperation, error)
	ApproveOperation(ctx context.Context, user string, id int64, seen string) (tools.AccountOperation, error)
	DeclineOperation(ctx context.Context, user string, id int64) (tools.AccountOperation, error)
}

// The answers about the changes of connected programs. Only the signed-in user
// gets them: they name data the program itself may not read.

// agentOperationAccess is the access a change came through. The ID stays when
// the access has ended. A change carries the name the access had then, the list
// of accesses the present one, or the one of its last change if it has ended.
type agentOperationAccess struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Ended bool   `json:"ended"`
}

// agentOperationResponse is one change. Summary is an English fallback for
// chatPage.confirm.tools.<tool>.summary, which takes summary_params. Preview
// has the form of the confirmation in the chat. It, its hash and the deadline
// exist only while the change is pending.
type agentOperationResponse struct {
	ID     int64                `json:"id"`
	Access agentOperationAccess `json:"access"`
	Tool   string               `json:"tool"`
	// State is pending, executed, declined, expired, or ended for a pending
	// change whose access has ended.
	State string `json:"state"`
	// NeedsApproval tells a submitted change from one that ran directly.
	NeedsApproval bool            `json:"needs_approval"`
	RequestedAt   time.Time       `json:"requested_at"`
	CompletedAt   *time.Time      `json:"completed_at"`
	ExpiresAt     *time.Time      `json:"expires_at"`
	Summary       string          `json:"summary"`
	SummaryParams json.RawMessage `json:"summary_params"`
	Preview       json.RawMessage `json:"preview"`
	PreviewHash   *string         `json:"preview_hash"`
}

type agentOperationListResponse struct {
	Operations []agentOperationResponse `json:"operations"`
	// NextBefore is the value of before for the next page, null on the last.
	NextBefore *int64 `json:"next_before"`
	// Accesses are all that ever sent a change, for the filter.
	Accesses []agentOperationAccess `json:"accesses"`
}

// agentDecisionResponse answers an approval and a refusal. The operation is as
// it is now, also when another window was faster. Changed says that nothing ran
// because the content is no longer what the user saw: the operation then has
// the new preview and waits for another decision.
type agentDecisionResponse struct {
	Operation agentOperationResponse `json:"operation"`
	Changed   bool                   `json:"changed"`
}

type approveAgentOperationRequest struct {
	PreviewHash string `json:"preview_hash"`
}

// externalWriteArea is an area a user can let a program change, with what it
// can do there.
type externalWriteArea struct {
	ID    agent.ReadScope     `json:"id"`
	Tools []externalWriteTool `json:"tools"`
}

type externalWriteTool struct {
	Name string `json:"name"`
	// Approval is never, sometimes or always.
	Approval tools.ExternalApprovalNeed `json:"approval"`
	// RequiresAreas are all areas that must be readable.
	RequiresAreas []agent.ReadScope `json:"requires_areas"`
	Available     bool              `json:"available"`
}

func agentOperation(o tools.AccountOperation) agentOperationResponse {
	out := agentOperationResponse{
		ID: o.ID, Access: agentOperationAccess{ID: o.AccessID, Name: o.AccessName, Ended: o.AccessEnded},
		Tool: o.ToolName, State: o.State, NeedsApproval: o.NeedsApproval, RequestedAt: o.RequestedAt, CompletedAt: o.CompletedAt,
		Summary: o.Summary, SummaryParams: o.Params,
	}
	if o.State == tools.OperationPending {
		out.ExpiresAt, out.Preview, out.PreviewHash = &o.ExpiresAt, o.Preview, &o.PreviewHash
	}
	return out
}

const (
	agentOperationsPage    = 20
	agentOperationsMaxPage = 50
)

// ListAgentOperations handles GET /api/v1/agent/operations. status is pending
// or all, access_id restricts the list to one access, and before continues it.
func (h *Handler) ListAgentOperations(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	page := tools.OperationPage{AccessID: query.Get("access_id"), Pending: query.Get("status") == "pending", Limit: agentOperationsPage}
	valid := page.Pending || query.Get("status") == "" || query.Get("status") == "all"
	if page.AccessID != "" {
		id, err := uuid.Parse(page.AccessID)
		page.AccessID = id.String()
		valid = valid && err == nil && id != uuid.Nil
	}
	if text := query.Get("before"); text != "" {
		var err error
		page.Before, err = strconv.ParseInt(text, 10, 64)
		valid = valid && err == nil && page.Before > 0
	}
	if text := query.Get("limit"); text != "" {
		var err error
		page.Limit, err = strconv.Atoi(text)
		valid = valid && err == nil && page.Limit > 0 && page.Limit <= agentOperationsMaxPage
	}
	if !valid {
		badAccessRequest(w, r, "invalid_request", "status, access_id, before or limit is not valid")
		return
	}
	// One more than shown tells whether there is another page.
	shown := page.Limit
	page.Limit++
	if h.AgentOperations == nil {
		writeAgentOperationError(w, r, agent.ErrFunctionUnavailable)
		return
	}
	operations, err := h.AgentOperations.ListOperations(r.Context(), userID, page)
	if err != nil {
		writeAgentOperationError(w, r, err)
		return
	}
	accesses, err := h.DB.AgentOperationAccesses(r.Context(), userID)
	if err != nil {
		writeAgentOperationError(w, r, err)
		return
	}
	out := agentOperationListResponse{Operations: []agentOperationResponse{}, Accesses: []agentOperationAccess{}}
	if len(operations) > shown {
		operations = operations[:shown]
		out.NextBefore = &operations[shown-1].ID
	}
	for _, operation := range operations {
		out.Operations = append(out.Operations, agentOperation(operation))
	}
	for _, access := range accesses {
		out.Accesses = append(out.Accesses, agentOperationAccess{ID: access.ID, Name: access.Name, Ended: access.Ended})
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, out)
}

// ApproveAgentOperation handles POST /api/v1/agent/operations/{id}/approve.
func (h *Handler) ApproveAgentOperation(w http.ResponseWriter, r *http.Request) {
	h.decideAgentOperation(w, r, func(ctx context.Context, userID string, id int64) (tools.AccountOperation, error) {
		var req approveAgentOperationRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || req.PreviewHash == "" {
			return tools.AccountOperation{}, errNoPreviewHash
		}
		return h.AgentOperations.ApproveOperation(ctx, userID, id, req.PreviewHash)
	}, true)
}

// DeclineAgentOperation handles POST /api/v1/agent/operations/{id}/decline.
func (h *Handler) DeclineAgentOperation(w http.ResponseWriter, r *http.Request) {
	h.decideAgentOperation(w, r, func(ctx context.Context, userID string, id int64) (tools.AccountOperation, error) {
		return h.AgentOperations.DeclineOperation(ctx, userID, id)
	}, false)
}

var errNoPreviewHash = errors.New("preview_hash is required")

func (h *Handler) decideAgentOperation(w http.ResponseWriter, r *http.Request, decide func(context.Context, string, int64) (tools.AccountOperation, error), approval bool) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeAgentOperationError(w, r, tools.ErrOperationNotFound)
		return
	}
	if h.AgentOperations == nil {
		writeAgentOperationError(w, r, agent.ErrFunctionUnavailable)
		return
	}
	operation, err := decide(r.Context(), userID, id)
	if err != nil {
		writeAgentOperationError(w, r, err)
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, agentDecisionResponse{
		Operation: agentOperation(operation),
		// An approved change only stays pending if it is no longer the one the
		// user saw.
		Changed: approval && operation.State == tools.OperationPending,
	})
}

// agentOperationProblem names the areas an access lacks for a change.
type agentOperationProblem struct {
	model.ProblemDetail
	Areas []string `json:"areas,omitempty"`
}

// writeAgentOperationError says in fixed words why a change was not decided.
func writeAgentOperationError(w http.ResponseWriter, r *http.Request, err error) {
	problem := agentOperationProblem{Type: "about:blank", Title: "Conflict", Status: http.StatusConflict, Instance: r.URL.Path}
	denied, closed := errors.AsType[*agent.AccessDeniedError](err)
	_, invalid := errors.AsType[agent.ToolInputError](err)
	switch {
	case errors.Is(err, errNoPreviewHash):
		badAccessRequest(w, r, "invalid_request", "preview_hash is required")
		return
	case errors.Is(err, tools.ErrOperationNotFound):
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "change not found", "operation_not_found", r.URL.Path)
		return
	case closed && denied.Reason != agent.ToolUnavailableRights:
		problem.Code, problem.Detail = "operation_area_closed", "the access may not read or change what the change needs"
		for _, area := range append([]agent.ReadScope{denied.ChangeArea}, denied.Areas...) {
			if area != "" && !slices.Contains(problem.Areas, string(area)) {
				problem.Areas = append(problem.Areas, string(area))
			}
		}
	case closed, errors.Is(err, agent.ErrFunctionUnavailable), errors.Is(err, agent.ErrToolNotForAccess):
		problem.Code, problem.Detail = "operation_unavailable", "this installation cannot make the change right now"
	case errors.Is(err, tools.ErrWorkshopOvertaken):
		problem.Code, problem.Detail = "operation_workshop_overtaken", tools.ErrWorkshopOvertaken.Error()
	case errors.Is(err, database.ErrRuleVersionMismatch), errors.Is(err, agent.ErrToolForbidden), errors.Is(err, database.ErrNotFound), errors.Is(err, database.ErrAccessNotFound):
		problem.Code, problem.Detail = "operation_outdated", "what the change was meant for is gone or was changed"
	case errors.Is(err, database.ErrWorkshopBusy), errors.Is(err, database.ErrPurgeInProgress), errors.Is(err, tools.ErrRuleApplyRunning):
		problem.Code, problem.Detail = "operation_busy", "other work on this data is still running"
	case errors.Is(err, tools.ErrOperationUnknown), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		problem.Code, problem.Detail = "operation_unclear", "it is not known whether the change was made, load the list again"
	case invalid, errors.Is(err, agent.ErrToolArguments), tools.ImpossibleChange(err) != "":
		problem.Code, problem.Detail = "operation_invalid", "the change is no longer possible"
	default:
		slog.Error("change of a connected program could not be processed", "method", r.Method, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to process the change", r.URL.Path)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(problem.Status)
	// A failed write cannot be reported to the client.
	_ = json.NewEncoder(w).Encode(problem)
}

// externalWrites returns what a program outside of Skadia can change.
func (h *Handler) externalWrites() []agent.ExternalWriteInfo {
	if h.AgentExternalWrites == nil {
		return nil
	}
	return h.AgentExternalWrites()
}

func (h *Handler) externalWriteAreas(available func(...string) bool) []externalWriteArea {
	out := []externalWriteArea{}
	for _, write := range h.externalWrites() {
		if len(out) == 0 || out[len(out)-1].ID != write.Area {
			out = append(out, externalWriteArea{ID: write.Area})
		}
		area := &out[len(out)-1]
		area.Tools = append(area.Tools, externalWriteTool{
			Name: write.Name, Approval: tools.ExternalApprovalNeed(write.Approval), RequiresAreas: write.RequiresAreas,
			Available: available(write.RequiredCapabilities...),
		})
	}
	return out
}

func (h *Handler) changeableAreas() []agent.ReadScope {
	areas := []agent.ReadScope{}
	for _, write := range h.externalWrites() {
		if !slices.Contains(areas, write.Area) {
			areas = append(areas, write.Area)
		}
	}
	return areas
}

// changeableScopes returns stored areas in catalog order, without those in
// which this version can change nothing.
func (h *Handler) changeableScopes(stored []string) []agent.ReadScope {
	return slices.DeleteFunc(h.changeableAreas(), func(area agent.ReadScope) bool { return !slices.Contains(stored, string(area)) })
}
