package tools

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// runSelectionPreview previews a selection as the assistant does, so that the
// result has the reference of a finished audit entry.
func runSelectionPreview(t testing.TB, deps *Deps, userID, sessionID, selection string) (map[string]any, error) {
	t.Helper()
	reg := NewRegistry()
	reg.Register(PreviewActivitySelectionTool())
	reading := *deps
	reading.Access = grantedAccess()
	if reading.Audit == nil {
		reading.Audit = agent.NewAuditWriter(deps.DB)
	}
	out, err := NewGateway(reg, &reading).Read(t.Context(), ReadRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "preview-" + uuid.NewString(), ToolName: previewSelectionTool, Args: json.RawMessage(selection)})
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(out.Result.Result)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil || out.Result.Outcome != agent.OutcomeSucceeded {
		t.Fatalf("preview of %s: %+v %v", selection, out.Result, err)
	}
	return result, nil
}

func previewSelection(t testing.TB, deps *Deps, userID, sessionID, selection string) map[string]any {
	t.Helper()
	result, err := runSelectionPreview(t, deps, userID, sessionID, selection)
	if err != nil {
		t.Fatalf("preview of %s: %v", selection, err)
	}
	return result
}

// previewRef is the reference a change of the same session needs.
func previewRef(t testing.TB, deps *Deps, userID, sessionID, selection string) string {
	t.Helper()
	result := previewSelection(t, deps, userID, sessionID, selection)
	ref, ok := result["selection_ref"].(string)
	if !ok {
		t.Fatalf("no reference: %v", result)
	}
	return ref
}

// referenceTo is the reference as a preparation receives it.
func referenceTo(t testing.TB, deps *Deps, userID, selection string) *selectionReference {
	t.Helper()
	session := uuid.NewString()
	env := NewExecutionEnvelope(NewRegistry(), deps)
	reference, err := env.selectionOf(t.Context(), ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: userID, SessionID: session,
		Args: fmt.Appendf(nil, `{"selection_ref":%q}`, previewRef(t, deps, userID, session, selection))})
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func idList(ids ...string) string {
	raw, _ := json.Marshal(ids)
	return string(raw)
}

func selectionToday() (time.Time, error) { return calendar.Day(time.Now()), nil }

// selectRecordings reads a selection as a preview does.
func selectRecordings(t testing.TB, deps *Deps, userID, selection string) selectedRecordings {
	t.Helper()
	args, err := decodePreviewSelection(json.RawMessage(selection))
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := prepareActivitySelection(args.activitySelectionCriteria, selectionToday)
	if err != nil {
		t.Fatal(err)
	}
	var found selectedRecordings
	err = withStatistics(t.Context(), deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		found, err = prepared.read(t.Context(), tx, userID, cal)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}
