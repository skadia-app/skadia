package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

type functionMissing struct{}

func (functionMissing) Error() string     { return "secret function" }
func (functionMissing) Is(err error) bool { return err == ErrFunctionUnavailable }

type administratorsOnly struct{}

func (administratorsOnly) Error() string { return "secret administration" }
func (administratorsOnly) Is(err error) bool {
	return err == ErrToolForbidden || err == ErrToolNotForAccess
}

// The reason is the same for every access, except for what an access can never
// do. The chat keeps its codes. Only the texts that lead to a setting differ.
func TestFailedCallReasons(t *testing.T) {
	areas := &AccessDeniedError{Tool: "secret", Reason: ToolUnavailableDisabledByUser, Areas: []ReadScope{ScopeGear}}
	rights := &AccessDeniedError{Tool: "secret", Reason: ToolUnavailableRights, Areas: []ReadScope{ScopeGear}}
	for name, tc := range map[string]struct {
		err           error
		outcome, code string
		reason        ToolReason
		chat          string // part of the text for the assistant
		other         string // part of the text for another access, if it differs
	}{
		"input":          {ToolInputError("limit must be positive"), OutcomeFailed, "invalid_input", ReasonInvalidInput, "limit must be positive", ""},
		"arguments":      {ArgumentError(errors.New("secret")), OutcomeFailed, "execution_failed", ReasonInvalidInput, "invalid tool arguments", ""},
		"route preview":  {ErrRoutePreviewGone, OutcomeFailed, "route_preview_gone", ReasonInvalidInput, "no longer available", ""},
		"area":           {areas, OutcomeBlocked, "unavailable", ReasonAreaDisabled, "gear. It can be switched on in the chat settings", "gear. The user can allow it in Skadia in the settings of this access"},
		"rights":         {rights, OutcomeBlocked, "unavailable", ReasonRightsUnavailable, "the user's settings could not be loaded", "the rights of this access could not be loaded"},
		"administrators": {administratorsOnly{}, OutcomeBlocked, "unavailable", ReasonToolUnavailable, "insufficient permissions", ""},
		"other access":   {ErrToolNotForAccess, OutcomeBlocked, "unavailable", ReasonToolUnavailable, "not available for this access", ""},
		"not offered":    {ErrToolNotOffered, OutcomeBlocked, "unavailable", ReasonToolUnavailable, "not available for this turn", ""},
		"unknown tool":   {ErrUnknownTool, OutcomeFailed, "execution_failed", ReasonToolUnavailable, "unknown tool", ""},
		"function":       {functionMissing{}, OutcomeBlocked, "unavailable", ReasonNotInstalled, "this installation does not have", ""},
		"oversized row":  {&pgproto3.ExceededMaxBodyLenErr{}, OutcomeFailed, "invalid_input", ReasonInvalidInput, "16 MiB", ""},
		"reader":         {ReaderUnavailableError{}, OutcomeBlocked, "unavailable", ReasonNotInstalled, "the assistant's read access", "Skadia's read access"},
		"free queries":   {FreeQueriesUnavailableError{}, OutcomeBlocked, "unavailable", ReasonNotInstalled, "free database queries are not set up", ""},
		"foreign entry":  {ErrToolForbidden, OutcomeFailed, "execution_failed", ReasonForbidden, "insufficient permissions", ""},
		"conflict":       {ErrReadAuditConflict, OutcomeBlocked, "call_conflict", ReasonCallConflict, toolFailedMessage, ""},
		"time":           {context.DeadlineExceeded, OutcomeFailed, "timeout", ReasonTimedOut, "timed out", ""},
		"cancelled":      {context.Canceled, OutcomeFailed, "cancelled", ReasonCancelled, "cancelled", ""},
		"database":       {&pgconn.PgError{Code: "42501", Message: "secret: permission denied"}, OutcomeFailed, "execution_failed", ReasonInternal, toolFailedMessage, ""},
		"no error":       {nil, OutcomeFailed, "execution_failed", ReasonInternal, toolFailedMessage, ""},
	} {
		err := tc.err
		if err != nil {
			err = fmt.Errorf("secret_table: %w", err)
		}
		for _, access := range []AccessRef{Assistant(), ExternalAccess("id"), {}} {
			text := tc.chat
			if tc.other != "" && !access.IsAssistant() {
				text = tc.other
			}
			got := FailedCall(access, "tool", err)
			if got.Outcome != tc.outcome || got.ReasonCode != tc.code || got.Reason != tc.reason || got.Result != nil ||
				!strings.Contains(got.Summary, text) || strings.Contains(got.Summary, "secret") {
				t.Errorf("%s through %q: %+v, want the text %q", name, access, got, text)
			}
			if !access.IsAssistant() && strings.Contains(got.Summary, "chat settings") {
				t.Errorf("%s through %q leads to the settings of the chat: %s", name, access, got.Summary)
			}
		}
	}
	denied := &AccessDeniedError{Tool: "secret", Reason: ToolUnavailableDisabledByUser, WriteDisabled: true}
	if got := FailedCall(Assistant(), "tool", denied); got.Reason != ReasonAreaDisabled || !strings.Contains(got.Summary, "chat settings") {
		t.Errorf("change in the chat: %+v", got)
	}
	// Opening the area would not open the change.
	withArea := &AccessDeniedError{Tool: "secret", Reason: ToolUnavailableDisabledByUser, WriteDisabled: true, Areas: []ReadScope{ScopeGear}}
	for _, err := range []error{denied, withArea} {
		if got := FailedCall(ExternalAccess("id"), "tool", err); got.Reason != ReasonToolUnavailable || !strings.Contains(got.Summary, "cannot make this change") {
			t.Errorf("change through another access: %+v", got)
		}
	}
}

// Every caller gets the hints to a failed query, not only the chat.
func TestFailedQueryHints(t *testing.T) {
	if code, _, counts := SQLDiagnostic(&pgproto3.ExceededMaxBodyLenErr{}); code != "sql_row_size" || !counts {
		t.Error("a repeated oversized query must count toward the retry limit")
	}

	for _, err := range []error{sqlSource, sqlCatalog, sqlField} {
		if !strings.Contains(FailedCall(ExternalAccess("id"), runSQLTool, err).Summary, "describe_sql") || FailedCall(Assistant(), runSQLTool, err).Summary != err.Error() {
			t.Errorf("unexpected schema guidance for %v", err)
		}
	}
	for err, want := range map[error]ToolRuntimeResult{
		ErrSQLArguments:          {Outcome: OutcomeFailed, ReasonCode: "sql_arguments", Reason: ReasonInvalidInput, Summary: ErrSQLArguments.Error()},
		sqlColumnNames:           {Outcome: OutcomeFailed, ReasonCode: "sql_field", Reason: ReasonInvalidInput, Summary: sqlColumnNames.Error()},
		sqlTimeout:               {Outcome: OutcomeFailed, ReasonCode: "timeout", Reason: ReasonTimedOut, Summary: sqlTimeout.Error()},
		context.DeadlineExceeded: {Outcome: OutcomeFailed, ReasonCode: "timeout", Reason: ReasonTimedOut, Summary: sqlTimeout.Error()},
		context.Canceled:         {Outcome: OutcomeFailed, ReasonCode: "cancelled", Reason: ReasonCancelled, Summary: "The query failed."},
		errors.New("secret"):     {Outcome: OutcomeFailed, ReasonCode: "execution_failed", Reason: ReasonInternal, Summary: "The query failed."},
	} {
		for _, access := range []AccessRef{Assistant(), ExternalAccess("id")} {
			got := FailedCall(access, runSQLTool, fmt.Errorf("query: %w", err))
			if got.ResultStatus != want.ResultStatus || got.Reason != want.Reason || got.Summary != want.Summary {
				t.Errorf("%v through %q: %+v, want %+v", err, access, got, want)
			}
		}
	}
}
