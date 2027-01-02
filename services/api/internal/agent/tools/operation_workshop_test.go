package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func newWorkshopOperations(t *testing.T, active bool, tracers ...pgx.QueryTracer) *operationFixture {
	t.Helper()
	f := newOperations(t, ExternalDirect, tracers...)
	for _, g := range []*Gateway{f.a, f.b} {
		for _, tool := range []*Tool{GearComponentDetailTool(), CreateGearTool(), UpdateGearMetadataTool(), RetireGearTool(), AddGearComponentTool(), UpdateGearComponentStatusTool(), RecordGearServiceEventTool(), CreateChainRotationTool(), UpdateGearDefaultPredicatesTool()} {
			g.Registry.Register(tool)
		}
	}
	f.exec(t, `UPDATE agent_accesses SET write_scopes='["gear"]' WHERE id=$1`, f.req.Access.ExternalID())
	if active {
		if res, err := f.b.Deps.DB.RunWorkshopTakeover(f.ctx, f.req.UserID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
			t.Fatalf("activate: %+v %v", res, err)
		}
	}
	f.req.ToolName = "create_gear"
	f.req.Args = json.RawMessage(`{"name":"Private bike","gear_type":"bike"}`)
	return f
}

func (f *operationFixture) workshopCall(t *testing.T, tool, args, state string) string {
	t.Helper()
	f.req.ToolName, f.req.RequestID, f.req.Args = tool, uuid.NewString(), json.RawMessage(args)
	got, err := f.a.SubmitOperation(f.ctx, f.req)
	if err != nil || got.State != state || bytes.Contains(got.Result, []byte("Private")) {
		t.Fatalf("%s: %+v %v", tool, got, err)
	}
	again, err := f.b.SubmitOperation(f.ctx, f.req)
	if err != nil || again.State != state || !bytes.Equal(again.Result, got.Result) {
		t.Fatalf("replay %s: %+v %v", tool, again, err)
	}
	if state == OperationPending {
		if len(got.Result) > 0 {
			t.Fatal("pending result visible")
		}
		return ""
	}
	var result struct {
		ID string `json:"affected_id"`
	}
	if json.Unmarshal(got.Result, &result) != nil || result.ID == "" {
		t.Fatalf("%s result: %s", tool, got.Result)
	}
	return result.ID
}

func TestWorkshopOperationDecisions(t *testing.T) {
	f := newWorkshopOperations(t, true)
	bike := f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	f.workshopCall(t, "update_gear_metadata", `{"gear_id":"`+bike+`","fields":{"name":"Private road bike"}}`, OperationExecuted)
	f.workshopCall(t, "update_gear_default_predicates", `{"gear_id":"`+bike+`","predicates":[{"sport_type":"cycling"}]}`, OperationExecuted)
	part := f.workshopCall(t, "add_gear_component", `{"gear_id":"`+bike+`","name":"Private chain","type":"chain"}`, OperationExecuted)
	f.workshopCall(t, "record_gear_service_event", `{"component_id":"`+part+`","performed_at":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","description":"Private service"}`, OperationExecuted)
	f.workshopCall(t, "update_gear_component_status", `{"component_id":"`+part+`","status":"stored"}`, OperationPending)
	o := f.latest(t)
	if !o.NeedsApproval || !bytes.Contains(o.Preview, []byte("Private road bike")) || !bytes.Contains(o.Preview, []byte("Private chain")) {
		t.Fatalf("missing removal: %s", o.Preview)
	}
	f.assert(t, "SELECT gear_id=$2 FROM gear_components WHERE id=$1", part, bike)
	approved, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if err != nil || approved.State != OperationExecuted {
		t.Fatalf("approval: %+v %s %v", approved, approved.Preview, err)
	}
	f.assert(t, "SELECT count(*)=1 FROM workshop_operations WHERE user_id=$1 AND kind='status' AND target_id=$2 AND effective_at=$3", f.req.UserID, part, o.RequestedAt)
	f.workshopCall(t, "update_gear_component_status", `{"component_id":"`+part+`","status":"stored"}`, OperationExecuted)
	spare := f.workshopCall(t, "add_gear_component", `{"gear_id":"`+bike+`","name":"Spare","type":"chain"}`, OperationExecuted)
	f.workshopCall(t, "create_chain_rotation", `{"gear_id":"`+bike+`","name":"Rotation","component_ids":["`+part+`","`+spare+`"]}`, OperationExecuted)
	f.workshopCall(t, "retire_gear", `{"gear_id":"`+bike+`"}`, OperationExecuted)
}

func TestWorkshopOperationRollback(t *testing.T) {
	fail := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, "INSERT INTO agent_operations") }}
	f := newWorkshopOperations(t, true, fail)
	if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil {
		t.Fatal("missing failure")
	}
	fail.Require(t)
	f.assert(t, `SELECT NOT EXISTS(SELECT FROM gear WHERE user_id=$1) AND NOT EXISTS(SELECT FROM workshop_operations WHERE user_id=$1 AND source='assistant') AND NOT EXISTS(SELECT FROM agent_audit_log WHERE user_id=$1)`, f.req.UserID)
	if got, err := f.b.SubmitOperation(f.ctx, f.req); err != nil || got.State != OperationExecuted {
		t.Fatal(got.State, err)
	}
}

func TestWorkshopOperationLostCommit(t *testing.T) {
	for _, undo := range []bool{false, true} {
		t.Run(fmt.Sprint(undo), func(t *testing.T) {
			lost := &testdb.LostCommit{After: "INSERT INTO agent_operations", Undo: undo}
			f := newWorkshopOperations(t, true, lost)
			f.workshopCall(t, "create_gear", `{"name":"Private bike","gear_type":"bike","components":[{"name":"Private chain","type":"chain"}]}`, OperationExecuted)
			lost.Require(t)
			f.assert(t, "SELECT count(*)=1 FROM gear_components WHERE user_id=$1", f.req.UserID)
		})
	}
}

func TestWorkshopOperationNoLegacy(t *testing.T) {
	f := newWorkshopOperations(t, false)
	if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil {
		t.Fatal("wrote to legacy gear")
	}
	f.assert(t, "SELECT NOT EXISTS(SELECT FROM gear WHERE user_id=$1)", f.req.UserID)
}

// Another editor finishes exactly between the first plan and lock acquisition.
type beforeWorkshopLock struct {
	edit    func()
	release func()
}

func (b *beforeWorkshopLock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if b.edit != nil && strings.Contains(q.SQL, "pg_advisory_xact_lock(") && strings.Contains(q.SQL, "'workshop:'") {
		fn := b.edit
		b.edit = nil
		fn()
	}
	return ctx
}
func (b *beforeWorkshopLock) TraceQueryEnd(_ context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	if b.release != nil && database.RetryWorkshop(q.Err) {
		b.release()
		b.release = nil
	}
}

func TestWorkshopOperationRetriesAfterAccountLock(t *testing.T) {
	trace := &beforeWorkshopLock{}
	f := newWorkshopOperations(t, true, trace)
	blocker := f.blockWorkshopAccount(t)
	trace.release = func() {
		if err := blocker.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	if trace.release != nil {
		t.Fatal("did not encounter the account lock")
	}
	f.assert(t, "SELECT count(*)=1 FROM workshop_operations WHERE user_id=$1 AND source='assistant'", f.req.UserID)
	f.assert(t, "SELECT count(*)=1 FROM agent_operations WHERE user_id=$1", f.req.UserID)
}

func TestWorkshopOperationRechecksNoOp(t *testing.T) {
	trace := &beforeWorkshopLock{}
	f := newWorkshopOperations(t, true, trace)
	bike := f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	rename := func(name string) {
		if _, err := f.b.Deps.DB.UpdateGear(f.ctx, bike, &model.GearUpdate{Name: &name}); err != nil {
			t.Fatal(err)
		}
	}
	trace.edit = func() { rename("Other name") }
	f.workshopCall(t, "update_gear_metadata", `{"gear_id":"`+bike+`","fields":{"name":"Private bike"}}`, OperationPending)
	o := f.latest(t)
	if !bytes.Contains(o.Preview, []byte("Other name")) || !strings.Contains(o.Summary, "Update gear Other name:") {
		t.Fatalf("missing new evidence: %s", o.Preview)
	}
	f.assert(t, "SELECT name='Other name' FROM gear WHERE id=$1", bike)
	trace.edit = func() { rename("Third name") }
	next, err := f.a.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if err != nil || next.State != OperationPending || next.PreviewHash == o.PreviewHash || !bytes.Contains(next.Preview, []byte("Third name")) {
		t.Fatalf("expected refresh: %s %v", next.Preview, err)
	}
	f.assert(t, "SELECT name='Third name' FROM gear WHERE id=$1", bike)
	done, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, next.PreviewHash)
	if err != nil || done.State != OperationExecuted {
		t.Fatalf("latest approval: %s %s %v", done.State, done.Preview, err)
	}
	f.assert(t, "SELECT name='Private bike' FROM gear WHERE id=$1", bike)
}

func TestWorkshopOperationBackdatedRetirement(t *testing.T) {
	fail := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, "UPDATE agent_operations") }}
	f := newWorkshopOperations(t, true, fail)
	bike := f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	f.exec(t, `UPDATE workshop_operations SET effective_at=effective_at-interval '40 days' WHERE user_id=$1 AND target_id=$2`, f.req.UserID, bike)
	day := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	f.workshopCall(t, "retire_gear", `{"gear_id":"`+bike+`","retirement_date_iso":"`+day+`"}`, OperationPending)
	o := f.latest(t)
	if !bytes.Contains(o.Preview, []byte("retired")) {
		t.Fatalf("missing status: %s", o.Preview)
	}
	if _, err := f.a.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash); err == nil {
		t.Fatal("expected failure")
	}
	fail.Require(t)
	f.assert(t, `SELECT NOT EXISTS(SELECT FROM workshop_operations WHERE user_id=$1 AND target_id=$2 AND kind='status')`, f.req.UserID, bike)
	if got, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash); err != nil || got.State != OperationExecuted {
		t.Fatalf("approval: %s %v", got.State, err)
	}
	f.assert(t, `SELECT count(*)=1 FROM workshop_operations WHERE user_id=$1 AND target_id=$2 AND kind='status'`, f.req.UserID, bike)
}

func TestWorkshopOperationRefusesProposalAndCost(t *testing.T) {
	f := newWorkshopOperations(t, true)
	id := uuid.NewString()
	f.exec(t, `INSERT INTO gear(id,user_id,name,type,scope,status,review_status) VALUES ($1,$2,'Proposed','bike','bike','active','pending_review')`, id, f.req.UserID)
	f.req.ToolName = "update_gear_metadata"
	f.req.Args = json.RawMessage(`{"gear_id":"` + id + `","fields":{"name":"External"}}`)
	if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil || !strings.Contains(failedChange(f.req, err).Summary, "confirmed equipment") {
		t.Fatalf("proposal: %v", err)
	}
	f.assert(t, "SELECT name='Proposed' FROM gear WHERE id=$1", id)
	f.req.ToolName = "create_gear"
	f.req.Args = json.RawMessage(`{"name":"Private bike","gear_type":"bike","components":[{"name":"Private chain","type":"chain","purchase_price":20}]}`)
	_, err := f.a.SubmitOperation(f.ctx, f.req)
	if err == nil || !strings.Contains(failedChange(f.req, err).Summary, "record_receipt") {
		t.Fatalf("cost error: %v", err)
	}
	f.assert(t, "SELECT NOT EXISTS(SELECT FROM agent_operations WHERE user_id=$1)", f.req.UserID)
}

func TestWorkshopOperationLaterRemoval(t *testing.T) {
	trace := &beforeWorkshopLock{}
	f := newWorkshopOperations(t, true, trace)
	bike := f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	part := f.workshopCall(t, "add_gear_component", `{"gear_id":"`+bike+`","name":"Private chain","type":"chain"}`, OperationExecuted)
	f.workshopCall(t, "update_gear_component_status", `{"component_id":"`+part+`","status":"stored"}`, OperationPending)
	o := f.latest(t)
	trace.edit = func() {
		if err := f.b.Deps.DB.UpdateComponentStatus(f.ctx, part, f.req.UserID, "stored"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.a.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if trace.edit != nil || !errors.Is(err, ErrWorkshopOvertaken) {
		t.Fatalf("outdated approval: %s %v", got.State, err)
	}
	if _, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash); !errors.Is(err, ErrWorkshopOvertaken) {
		t.Fatalf("already stored: %v", err)
	}
	if declined, err := f.b.DeclineOperation(f.ctx, f.req.UserID, o.ID); err != nil || declined.State != OperationDeclined {
		t.Fatalf("decline: %s %v", declined.State, err)
	}
	f.assert(t, "SELECT count(*)=1 AND min(effective_at)>$3 FROM workshop_operations WHERE user_id=$1 AND target_id=$2 AND kind='status'", f.req.UserID, part, o.RequestedAt)
}

func TestWorkshopOperationUnknownPosition(t *testing.T) {
	f := newWorkshopOperations(t, true)
	bike := f.workshopCall(t, "create_gear", `{"name":"Private bike","gear_type":"bike","components":[{"name":"Private chain","type":"chain"}]}`, OperationExecuted)
	f.workshopCall(t, "add_gear_component", `{"gear_id":"`+bike+`","name":"Other chain","type":"chain"}`, OperationPending)
	o := f.latest(t)
	if !bytes.Contains(o.Preview, []byte("Private chain")) || !bytes.Contains(o.Preview, []byte("Other chain")) {
		t.Fatalf("missing occupant: %s", o.Preview)
	}
	f.assert(t, "SELECT count(*)=1 FROM gear_components WHERE user_id=$1", f.req.UserID)
	if done, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash); err != nil || done.State != OperationExecuted {
		t.Fatalf("approval: %s %s %v", done.State, done.Preview, err)
	}
	f.workshopCall(t, "create_gear", `{"name":"Private bike","gear_type":"bike","components":[{"name":"New","type":"chain"},{"name":"Other","type":"chain"}]}`, OperationPending)
}

func TestWorkshopOperationReasons(t *testing.T) {
	f := newWorkshopOperations(t, true)
	bike := f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	part := f.workshopCall(t, "add_gear_component", `{"gear_id":"`+bike+`","name":"Private chain","type":"chain"}`, OperationExecuted)
	f.req.ToolName = "record_gear_service_event"
	for _, tc := range []struct{ date, reason string }{{"2099-12-31", "future"}, {time.Now().UTC().Format(time.RFC3339Nano), "identifier"}} {
		f.req.RequestID = uuid.NewString()
		f.req.Args = json.RawMessage(`{"component_id":"` + part + `","performed_at":"` + tc.date + `","interval_id":"` + uuid.NewString() + `","description":"Private service"}`)
		_, err := f.a.SubmitOperation(f.ctx, f.req)
		if err == nil || !strings.Contains(failedChange(f.req, err).Summary, tc.reason) {
			t.Fatalf("expected %s, got %v", tc.reason, err)
		}
	}
}

func (f *operationFixture) blockWorkshopAccount(t *testing.T) pgx.Tx {
	t.Helper()
	blocker, err := f.db.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blocker.Rollback(f.ctx) })
	if _, err := blocker.Exec(f.ctx, "SELECT FROM workshop_accounts WHERE user_id=$1 FOR NO KEY UPDATE", f.req.UserID); err != nil {
		t.Fatal(err)
	}

	return blocker
}

func TestWorkshopOperationBusyApproval(t *testing.T) {
	f := newWorkshopOperations(t, true)
	bike := f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	part := f.workshopCall(t, "add_gear_component", `{"gear_id":"`+bike+`","name":"Private chain","type":"chain"}`, OperationExecuted)
	f.workshopCall(t, "update_gear_component_status", `{"component_id":"`+part+`","status":"stored"}`, OperationPending)
	o := f.latest(t)
	blocker := f.blockWorkshopAccount(t)
	approve := func() (AccountOperation, error) {
		return f.a.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	}
	if _, err := approve(); !errors.Is(err, database.ErrWorkshopBusy) {
		t.Fatalf("blocked approval: %v", err)
	}
	if err := blocker.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if pending := f.latest(t); pending.ID != o.ID || pending.State != OperationPending || pending.PreviewHash != o.PreviewHash {
		t.Fatal("blocked approval changed")
	}
	f.assert(t, "SELECT gear_id=$2 FROM gear_components WHERE id=$1", part, bike)
	if got, err := approve(); err != nil || got.State != OperationExecuted {
		t.Fatalf("retry: %s %v", got.State, err)
	}
	f.assert(t, "SELECT count(*)=1 FROM workshop_operations WHERE user_id=$1 AND kind='status' AND target_id=$2", f.req.UserID, part)
}

func TestWorkshopOperationAttributeReasons(t *testing.T) {
	f := newWorkshopOperations(t, true)
	bike := f.workshopCall(t, "create_gear", string(f.req.Args), OperationExecuted)
	f.req.ToolName = "update_gear_metadata"
	for key, want := range map[string]string{"gtin": "gtin must be a valid", "PrivateKey": "unknown attribute"} {
		f.req.RequestID = uuid.NewString()
		f.req.Args = json.RawMessage(fmt.Sprintf(`{"gear_id":%q,"fields":{"attribute_changes":{%q:"PrivateValue"}}}`, bike, key))
		_, err := f.a.SubmitOperation(f.ctx, f.req)
		if err == nil {
			t.Fatalf("accepted %s", key)
		}
		got := failedChange(f.req, err).Summary
		if !strings.Contains(got, want) || strings.Contains(got, "Private") {
			t.Errorf("%s: %s", key, got)
		}
	}
}
