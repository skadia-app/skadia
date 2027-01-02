package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestOperationPolicies(t *testing.T) {
	r := NewRegistry()
	RegisterAll(r)
	for _, name := range r.Names() {
		tool, _ := r.Get(name)
		if tool.Permission == PermissionRead {
			continue
		}
		policy := tool.ExternalWrite
		if policy.Enabled() {
			if !tool.allowsExternalWrite() {
				t.Errorf("%s cannot run independently", name)
			}
		} else if policy.Mode != "" || strings.TrimSpace(policy.Unavailable) == "" {
			t.Errorf("%s needs an explicit external write policy", name)
		}
	}
}

type operationFixture struct {
	a, b *Gateway
	db   *pgxpool.Pool
	ctx  context.Context
	req  OperationRequest
	tag  string
}

func newOperations(t *testing.T, mode ExternalWriteMode, observers ...pgx.QueryTracer) *operationFixture {
	t.Helper()
	owner, user := executionEnvelopeTestDB(t)
	ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), user), 30*time.Second)
	t.Cleanup(cancel)
	f := &operationFixture{db: owner.Pool, ctx: ctx, tag: uuid.NewString()}
	f.req = OperationRequest{UserID: user, Access: agent.ExternalAccess(uuid.NewString()), ToolName: "change_sample", RequestID: "sample:01", Args: json.RawMessage(`{ "id": "private-value" }`)}
	f.exec(t, "INSERT INTO tags(id,user_id,name,color) VALUES ($1,$2,'test','#111111')", f.tag, user)
	f.addAccess(t, f.req.Access)
	process := func(tracers ...pgx.QueryTracer) *Gateway {
		pool, accounts := strict.Open(t, tracers...)
		db := &database.DB{Pool: pool, Accounts: accounts}
		reg := NewRegistry()
		tool := testWriteTool(f.req.ToolName, func(ctx context.Context, d *WriteExecutionDeps, user string, _ json.RawMessage) (any, error) {
			var color string
			err := d.Tx.QueryRow(ctx, `UPDATE tags SET color=CASE color WHEN '#111111' THEN '#222222' ELSE '#333333' END WHERE user_id=$1 AND id=$2 RETURNING color`, user, f.tag).Scan(&color)
			return map[string]any{"color": color}, err
		})
		tool.Rights = rightsIn(agent.ScopeTags)
		tool.ExternalWrite = ExternalWritePolicy{Mode: mode}
		tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"expected_version":{"type":"integer"}},"required":["id"],"additionalProperties":false}`)
		tool.PrepareWrite = func(ctx context.Context, d *Deps, user string, _ json.RawMessage) (*PreparedWrite, error) {
			var name string
			if err := d.DB.Pool.QueryRow(ctx, "SELECT name FROM tags WHERE user_id=$1 AND id=$2", user, f.tag).Scan(&name); err != nil {
				return nil, err
			}
			return &PreparedWrite{Summary: "Recolor " + name, SummaryParams: map[string]any{"name": name}, Preview: map[string]any{"current": name}, Args: json.RawMessage(fmt.Sprintf(`{"id":"prepared","expected_version":%d}`, len(name))), ExternalScopes: []agent.ReadScope{agent.ScopeGear}}, nil
		}
		reg.Register(tool)
		return NewGateway(reg, &Deps{DB: db, Access: agent.StoredAccess(db)})
	}
	f.a = process(observers...)
	f.b = process()
	return f
}

func (f *operationFixture) addAccess(t *testing.T, access agent.AccessRef) {
	t.Helper()
	f.exec(t, `INSERT INTO agent_accesses(id,user_id,kind,name,read_scopes,write_scopes) VALUES ($1,$2,'external','Example','["tags","gear"]','["tags"]')`, access.ExternalID(), f.req.UserID)
}

func (f *operationFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Exec(f.ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *operationFixture) assert(t *testing.T, sql string, args ...any) {
	t.Helper()
	var ok bool
	if err := f.db.QueryRow(f.ctx, sql, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("%.80s: %v, %v", sql, ok, err)
	}
}

func (f *operationFixture) latest(t *testing.T) AccountOperation {
	t.Helper()
	rows, err := f.b.ListOperations(f.ctx, f.req.UserID, OperationPage{Limit: 1})
	if err != nil || len(rows) != 1 {
		t.Fatal("history", len(rows), err)
	}
	return rows[0]
}

func (f *operationFixture) submit(t *testing.T) AccountOperation {
	t.Helper()
	if _, err := f.a.SubmitOperation(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	return f.latest(t)
}

func TestOperationCreateTagOnce(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	f.req.ToolName = CreateTagTool().Name
	f.req.Args = json.RawMessage(`{"name":"Sample label"}`)
	var result json.RawMessage
	for _, g := range []*Gateway{f.a, f.b} {
		tool := CreateTagTool()
		// Opt in only within this registry.
		tool.ExternalWrite = ExternalWritePolicy{Mode: ExternalDirect}
		g.Registry.Register(tool)
		got, err := g.SubmitOperation(f.ctx, f.req)
		if err != nil || got.State != "executed" || !bytes.Contains(got.Result, []byte("tag_id")) {
			t.Fatal(got.State, err)
		}
		if result != nil && !bytes.Equal(result, got.Result) {
			t.Fatal("duplicate creation returned another ID")
		}
		result = got.Result
	}
	f.assert(t, "SELECT count(*)=1 FROM tags WHERE user_id=$1 AND name='Sample label'", f.req.UserID)
}

func TestOperationConcurrentReplay(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	var wg sync.WaitGroup
	var results [2]OperationStatus
	for i, g := range []*Gateway{f.a, f.b} {
		wg.Go(func() {
			r, err := g.SubmitOperation(f.ctx, f.req)
			if err != nil {
				t.Error(err)
			}
			results[i] = r
		})
	}
	wg.Wait()
	if results[0].State != "executed" || !bytes.Equal(results[0].Result, results[1].Result) || !bytes.Contains(results[0].Result, []byte("#222222")) {
		t.Fatal("different outcomes", results)
	}
	f.assert(t, `SELECT color='#222222' FROM tags WHERE id=$1`, f.tag)
	f.assert(t, `SELECT count(*)=1 AND bool_and(a.args='{}' AND a.tool_call_id NOT LIKE '%sample%' AND o.request IS NULL AND o.preview IS NULL AND o.preview_hash IS NULL) FROM agent_operations o JOIN agent_audit_log a ON a.id=o.audit_id WHERE o.user_id=$1`, f.req.UserID)
	f.exec(t, "DELETE FROM tags WHERE id=$1", f.tag)
	f.req.Args = json.RawMessage(`{"id":"private-value"}`)
	replay, err := f.b.SubmitOperation(f.ctx, f.req)
	if err != nil || !bytes.Equal(replay.Result, results[0].Result) {
		t.Fatal(replay, err)
	}
	f.req.Args = json.RawMessage(`{"id":"different-value"}`)
	if _, err = f.a.SubmitOperation(f.ctx, f.req); !errors.Is(err, ErrOperationConflict) {
		t.Fatal(err)
	}
}

func TestOperationCommitRecovery(t *testing.T) {
	for _, undo := range []bool{false, true} {
		t.Run(fmt.Sprint("rollback=", undo), func(t *testing.T) {
			lost := &testdb.LostCommit{After: "INSERT INTO agent_operations", Undo: undo}
			f := newOperations(t, ExternalDirect, lost)
			o := f.submit(t)
			lost.Require(t)
			if o.State != "executed" {
				t.Fatal(o.State)
			}
			if _, err := f.b.SubmitOperation(f.ctx, f.req); err != nil {
				t.Fatal(err)
			}
			f.assert(t, "SELECT color='#222222' FROM tags WHERE id=$1", f.tag)
		})
	}
	fail := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, "INSERT INTO agent_operations") }}
	f := newOperations(t, ExternalDirect, fail)
	if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil {
		t.Fatal("expected failure")
	}
	fail.Require(t)
	f.assert(t, "SELECT color='#111111' FROM tags WHERE id=$1", f.tag)
	f.assert(t, "SELECT NOT EXISTS(SELECT FROM agent_audit_log WHERE user_id=$1)", f.req.UserID)
	if _, err := f.b.SubmitOperation(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	f.assert(t, "SELECT color='#222222' FROM tags WHERE id=$1", f.tag)
}

func TestOperationApprovalCommitRecovery(t *testing.T) {
	for _, undo := range []bool{false, true} {
		t.Run(fmt.Sprint("rollback=", undo), func(t *testing.T) {
			lost := &testdb.LostCommit{After: "UPDATE agent_operations", Undo: undo}
			f := newOperations(t, ExternalApproval, lost)
			o := f.submit(t)
			for _, g := range []*Gateway{f.a, f.b} {
				got, err := g.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
				if err != nil || got.State != "executed" {
					t.Fatal(got.State, err)
				}
			}
			lost.Require(t)
			f.assert(t, "SELECT color='#222222' FROM tags WHERE id=$1", f.tag)
		})
	}
}

func TestOperationConcurrentDecisions(t *testing.T) {
	for _, decline := range []bool{true, false} {
		t.Run(fmt.Sprint("decline=", decline), func(t *testing.T) {
			f := newOperations(t, ExternalApproval)
			o := f.submit(t)
			var wg sync.WaitGroup
			for i, g := range []*Gateway{f.a, f.b} {
				wg.Go(func() {
					var err error
					if i == 0 && decline {
						_, err = g.DeclineOperation(f.ctx, f.req.UserID, o.ID)
					} else {
						_, err = g.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
					}
					if err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			current := f.latest(t)
			if current.PreviewHash != "" || current.State != "executed" && (!decline || current.State != "declined") {
				t.Fatal(current.State)
			}
			f.assert(t, "SELECT color=CASE WHEN $2 THEN '#222222' ELSE '#111111' END FROM tags WHERE id=$1", f.tag, current.State == "executed")
			f.assert(t, "SELECT confirmation_source=CASE WHEN result_status='executed' THEN 'user' ELSE 'declined' END FROM agent_audit_log WHERE id=$1", o.ID)
			f.assert(t, "SELECT NOT has_request AND preview IS NULL AND preview_hash IS NULL FROM agent_operations WHERE audit_id=$1", o.ID)
		})
	}
}

func TestOperationApprovalRefresh(t *testing.T) {
	f := newOperations(t, ExternalApproval)
	o := f.submit(t)
	f.assert(t, "SELECT request=$2 AND expires_at>now()+interval '29 days' FROM agent_operations WHERE audit_id=$1", o.ID, []byte(f.req.Args))
	f.exec(t, "UPDATE tags SET name='changed' WHERE id=$1", f.tag)
	fresh, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if err != nil || fresh.PreviewHash == o.PreviewHash || fresh.State != "pending" || fresh.Summary != "Recolor changed" {
		t.Fatal(fresh.State, err)
	}
	again, err := f.a.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if err != nil || again.State != "pending" {
		t.Fatal(again.State, err)
	}
	f.exec(t, "DELETE FROM tags WHERE id=$1", f.tag)
	if _, err = f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, fresh.PreviewHash); !errors.Is(err, pgx.ErrNoRows) || f.latest(t).State != "pending" {
		t.Fatal(err)
	}
	if _, err = f.a.GetActionStatus(f.ctx, formatActionID(o.ID), f.req.UserID); err == nil {
		t.Error("legacy status accepted operation")
	}
	if err = f.a.RecordDeclinedAction(f.ctx, formatActionID(o.ID), f.req.UserID, "decline"); err == nil || f.latest(t).State != "pending" {
		t.Error("legacy decline accepted operation")
	}
}

func TestOperationSuppliedVersion(t *testing.T) {
	f := newOperations(t, ExternalApproval)
	f.req.Args = json.RawMessage(`{"id":"example","expected_version":4}`)
	o := f.submit(t)
	f.exec(t, "UPDATE tags SET name='changed' WHERE id=$1", f.tag)
	if _, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash); !errors.Is(err, database.ErrRuleVersionMismatch) || f.latest(t).PreviewHash != o.PreviewHash {
		t.Fatal(err)
	}
	if _, err := f.b.SubmitOperation(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	f.req.RequestID = "sample:02"
	if _, err := f.a.SubmitOperation(f.ctx, f.req); !errors.Is(err, database.ErrRuleVersionMismatch) {
		t.Fatal(err)
	}
}

func TestOperationAccessBoundaries(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	first := f.submit(t)
	other := agent.ExternalAccess(uuid.NewString())
	f.addAccess(t, other)
	if _, err := f.b.OperationStatuses(f.ctx, f.req.UserID, other, f.req.RequestID); !errors.Is(err, ErrOperationNotFound) {
		t.Fatal(err)
	}
	second := f.req
	second.Access = other
	if _, err := f.b.SubmitOperation(f.ctx, second); err != nil {
		t.Fatal(err)
	}
	f.assert(t, "SELECT color='#333333' FROM tags WHERE id=$1", f.tag)
	if _, err := f.a.DeclineOperation(agent.WithAccess(f.ctx, other), f.req.UserID, first.ID); !errors.Is(err, agent.ErrToolForbidden) {
		t.Fatal(err)
	}
	_, stranger := strictEnvelopeDB(t)
	if _, err := f.a.DeclineOperation(dbaccount.As(t.Context(), stranger), stranger, first.ID); !errors.Is(err, ErrOperationNotFound) {
		t.Fatal(err)
	}
	f.exec(t, "DELETE FROM tags WHERE id=$1", f.tag)
	f.exec(t, `UPDATE agent_accesses SET read_scopes='["tags"]' WHERE id=$1`, first.AccessID)
	status, err := f.a.OperationStatuses(f.ctx, f.req.UserID, f.req.Access, "")
	if err != nil || len(status) != 1 || status[0].State != "executed" || status[0].Result != nil {
		t.Fatal(status, err)
	}
	repeat, err := f.b.SubmitOperation(f.ctx, f.req)
	if err != nil || repeat.State != "executed" || repeat.Result != nil {
		t.Fatal(repeat, err)
	}
	f.exec(t, `UPDATE agent_accesses SET read_scopes='["tags","gear"]' WHERE id=$1`, first.AccessID)
	repeat, err = f.b.SubmitOperation(f.ctx, f.req)
	if err != nil || len(repeat.Result) == 0 {
		t.Fatal(repeat, err)
	}
}

func TestOperationEndAndExpiry(t *testing.T) {
	for _, end := range []bool{false, true} {
		t.Run(fmt.Sprint("end=", end), func(t *testing.T) {
			f := newOperations(t, ExternalApproval)
			o := f.submit(t)
			want := "expired"
			if end {
				want = "ended"
				f.exec(t, "DELETE FROM agent_accesses WHERE id=$1", o.AccessID)
				f.assert(t, "SELECT access_id IS NULL AND NOT has_request AND preview IS NULL AND preview_hash IS NULL FROM agent_operations WHERE audit_id=$1", o.ID)
			} else {
				f.exec(t, "UPDATE agent_operations SET expires_at=now()-interval '1 second' WHERE audit_id=$1", o.ID)
			}
			got, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
			if err != nil || got.State != want || got.AccessName != "Example" || got.AccessID != o.AccessID || got.Preview != nil {
				t.Fatal(got, err)
			}
			got, err = f.a.DeclineOperation(f.ctx, f.req.UserID, o.ID)
			if err != nil || got.State != want {
				t.Fatal(got, err)
			}
			f.assert(t, "SELECT result_status='pending' FROM agent_audit_log WHERE id=$1", o.ID)
		})
	}
}

func TestOperationExpiryDuringPreparation(t *testing.T) {
	f := newOperations(t, ExternalApproval)
	o := f.submit(t)
	tool, _ := f.b.Registry.Get(f.req.ToolName)
	prepare := tool.PrepareWrite
	tool.PrepareWrite = func(ctx context.Context, d *Deps, user string, args json.RawMessage) (*PreparedWrite, error) {
		p, err := prepare(ctx, d, user, args)
		f.exec(t, "UPDATE agent_operations SET expires_at=now()-interval '1 second' WHERE audit_id=$1", o.ID)
		return p, err
	}
	current, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if err != nil || current.State != "expired" {
		t.Fatal(current.State, err)
	}
	f.assert(t, "SELECT color='#111111' FROM tags WHERE id=$1", f.tag)
}

func TestOperationAccessEndsDuringWrite(t *testing.T) {
	for _, mode := range []ExternalWriteMode{ExternalDirect, ExternalApproval} {
		t.Run(string(mode), func(t *testing.T) {
			f := newOperations(t, mode)
			tool, _ := f.b.Registry.Get(f.req.ToolName)
			write := tool.ExecuteWrite
			tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
				result, err := write(ctx, d, user, args)
				if err != nil {
					return nil, err
				}
				_, err = f.a.Deps.DB.EndExternalAccess(f.ctx, user, f.req.Access.ExternalID())
				return result, err
			}
			var err error
			if mode == ExternalDirect {
				_, err = f.b.SubmitOperation(f.ctx, f.req)
			} else {
				o := f.submit(t)
				_, err = f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
				if f.latest(t).State != "ended" {
					t.Error("wrong outcome")
				}
			}
			if !errors.Is(err, database.ErrAccessNotFound) {
				t.Fatal(err)
			}
			f.assert(t, "SELECT color='#111111' FROM tags WHERE id=$1", f.tag)
		})
	}
}

func TestOperationPurgeExclusion(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	tool, _ := f.a.Registry.Get(f.req.ToolName)
	write := tool.ExecuteWrite
	f.exec(t, "UPDATE users SET deleted_at=now()-interval '31 days' WHERE id=$1", f.req.UserID)
	tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
		out, err := write(ctx, d, user, args)
		if err != nil {
			return nil, err
		}
		if err = f.b.Deps.DB.DeleteUserData(f.ctx, user, nil); !errors.Is(err, database.ErrPurgeSkipped) {
			return nil, fmt.Errorf("concurrent purge: %w", err)
		}
		return out, nil
	}
	o := f.submit(t)
	f.req.RequestID = "sample:02"
	err := f.b.Deps.DB.DeleteUserData(f.ctx, f.req.UserID, func(ctx context.Context, _ string) error {
		_, err := f.a.SubmitOperation(ctx, f.req)
		if !errors.Is(err, database.ErrPurgeInProgress) {
			return fmt.Errorf("concurrent change: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.assert(t, "SELECT NOT EXISTS(SELECT FROM agent_operations WHERE audit_id=$1)", o.ID)
	f.assert(t, "SELECT user_id IS NULL AND result_detail IS NULL AND args='{}' FROM agent_audit_log WHERE id=$1", o.ID)
	f.exec(t, "DELETE FROM background_jobs WHERE user_id=$1", f.req.UserID)
}

func TestOperationManualAndRights(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	tool, _ := f.a.Registry.Get(f.req.ToolName)
	prepare := tool.PrepareWrite
	tool.PrepareWrite = func(ctx context.Context, d *Deps, user string, args json.RawMessage) (*PreparedWrite, error) {
		p, err := prepare(ctx, d, user, args)
		if p != nil {
			p.RequireManualConfirm = true
		}
		return p, err
	}
	o := f.submit(t)
	if o.State != "pending" || !o.NeedsApproval {
		t.Fatal(o.State)
	}
	f.exec(t, `UPDATE agent_accesses SET read_scopes='["tags"]' WHERE id=$1`, o.AccessID)
	if _, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash); err == nil || f.latest(t).State != "pending" {
		t.Fatal("missing extra area")
	}
	f.exec(t, `UPDATE agent_accesses SET read_scopes='["tags","gear"]' WHERE id=$1`, o.AccessID)
	current, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if err != nil || current.State != "executed" {
		t.Fatal(current.State, err)
	}
}

// Withdrawing the right to read a supplied tag while an import is being
// accepted must roll back both the origin and the operation.
func TestOperationImportLosesTagAccess(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	user := f.req.UserID
	random := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	access, err := f.a.Deps.DB.CreateExternalAccess(f.ctx, "Example import", []string{"activities", "tags"}, database.NewAPIKey{UserID: user, Prefix: "ska_" + random[:8], Hash: random})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE agent_accesses SET write_scopes='["activities"]' WHERE id=$1`, access.ID)
	file := uuid.NewString()
	f.exec(t, `INSERT INTO agent_files(id,user_id,access_id,content_hash,format,content,expires_at)
 VALUES ($1,$2,$3,repeat('a',64),'gpx','<gpx/>',now()+interval '1 hour')`, file, user, access.ID)
	tool := importTool(false)
	f.req.Access = agent.ExternalAccess(access.ID)
	f.req.ToolName = tool.Name
	f.req.Args = json.RawMessage(fmt.Sprintf(`{"source":"Archive","entries":[{"external_id":"one","file_id":"%s","tags":["test"]}]}`, file))
	write := tool.ExecuteWrite
	tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
		result, err := write(ctx, d, user, args)
		if err == nil {
			f.exec(t, `UPDATE agent_accesses SET read_scopes='["activities"]' WHERE id=$1`, access.ID)
		}
		return result, err
	}
	f.a.Registry.Register(tool)
	if _, err := f.a.SubmitOperation(f.ctx, f.req); !errors.Is(err, database.ErrImportAccessEnded) {
		t.Fatalf("import after withdrawal: %v", err)
	}
	f.assert(t, "SELECT count(*)=0 FROM agent_import_origins WHERE user_id=$1", user)
	if rows, err := f.a.ListOperations(f.ctx, user, OperationPage{Limit: 1}); err != nil || len(rows) != 0 {
		t.Fatalf("stored operation: %d, %v", len(rows), err)
	}
}

func TestOperationChecksRightsAfterPreparation(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	tool, _ := f.a.Registry.Get(f.req.ToolName)
	prepare := tool.PrepareWrite
	tool.PrepareWrite = func(ctx context.Context, d *Deps, user string, args json.RawMessage) (*PreparedWrite, error) {
		p, err := prepare(ctx, d, user, args)
		f.exec(t, `UPDATE agent_accesses SET read_scopes='["tags"]' WHERE id=$1`, f.req.Access.ExternalID())
		return p, err
	}
	if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil {
		t.Fatal("change admitted without required read access")
	}
	f.assert(t, "SELECT color='#111111' FROM tags WHERE id=$1", f.tag)
	f.exec(t, `UPDATE agent_accesses SET read_scopes='["tags","gear"]' WHERE id=$1`, f.req.Access.ExternalID())
	if _, err := f.b.SubmitOperation(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE agent_accesses SET write_scopes='[]' WHERE id=$1`, f.req.Access.ExternalID())
	repeat, err := f.b.SubmitOperation(f.ctx, f.req)
	if err != nil || repeat.State != "executed" || repeat.Result != nil {
		t.Fatal(repeat, err)
	}
}

// The last look at the rights is at those of the access that asked, also when
// another program of the same account still has them.
func TestOperationChecksItsOwnAccess(t *testing.T) {
	for name, own := range map[string]bool{"its own right is gone": true, "the right of another access is gone": false} {
		t.Run(name, func(t *testing.T) {
			f := newOperations(t, ExternalDirect)
			other := agent.ExternalAccess(uuid.NewString())
			f.addAccess(t, other)
			closed := other
			if own {
				closed = f.req.Access
			}
			tool, _ := f.a.Registry.Get(f.req.ToolName)
			prepare := tool.PrepareWrite
			tool.PrepareWrite = func(ctx context.Context, d *Deps, user string, args json.RawMessage) (*PreparedWrite, error) {
				p, err := prepare(ctx, d, user, args)
				f.exec(t, `UPDATE agent_accesses SET write_scopes='[]' WHERE id=$1`, closed.ExternalID())
				return p, err
			}
			_, err := f.a.SubmitOperation(f.ctx, f.req)
			if denied := errors.As(err, new(*agent.AccessDeniedError)); denied != own || (err == nil) == own {
				t.Errorf("%v", err)
			}
			f.assert(t, "SELECT (color='#111111')=$2 FROM tags WHERE id=$1", f.tag, own)
		})
	}
}

func TestOperationPreparationLosesRace(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	tool, _ := f.a.Registry.Get(f.req.ToolName)
	tool.PrepareWrite = func(context.Context, *Deps, string, json.RawMessage) (*PreparedWrite, error) {
		if _, err := f.b.SubmitOperation(f.ctx, f.req); err != nil {
			t.Fatal(err)
		}
		return nil, pgx.ErrNoRows
	}
	if got := f.submit(t); got.State != "executed" {
		t.Fatal(got.State)
	}
	f.assert(t, "SELECT color='#222222' FROM tags WHERE id=$1", f.tag)
}

func TestOperationPendingLimit(t *testing.T) {
	f := newOperations(t, ExternalApproval)
	for i := range 50 {
		f.req.RequestID = fmt.Sprintf("sample:%02d", i)
		if _, err := f.a.SubmitOperation(f.ctx, f.req); err != nil {
			t.Fatal(err)
		}
	}
	f.req.RequestID = "sample:50"
	if _, err := f.b.SubmitOperation(f.ctx, f.req); !errors.Is(err, database.ErrPendingOperationLimit) {
		t.Fatal(err)
	}
	page, err := f.b.ListOperations(f.ctx, f.req.UserID, OperationPage{Pending: true, Limit: 3})
	if err != nil || len(page) != 3 {
		t.Fatal(len(page), err)
	}
	if _, err = f.a.DeclineOperation(f.ctx, f.req.UserID, page[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.b.SubmitOperation(f.ctx, f.req); err != nil {
		t.Fatal(err)
	}
	next, err := f.a.ListOperations(f.ctx, f.req.UserID, OperationPage{Pending: true, Before: page[2].ID, Limit: 3})
	if err != nil || len(next) != 3 || next[0].ID >= page[2].ID {
		t.Fatal(len(next), err)
	}
}

// Ending an access locks the user before the access. The activity trigger
// updates that same user. The write must not hold even a foreign-key lock
// on the access when it reaches the trigger.
func TestOperationAccessEndsDuringActivityUpdate(t *testing.T) {
	for _, mode := range []ExternalWriteMode{ExternalDirect, ExternalApproval} {
		t.Run(string(mode), func(t *testing.T) {
			f := newOperations(t, mode)
			user, access := f.req.UserID, f.req.Access.ExternalID()
			activity := uuid.NewString()
			f.exec(t, `INSERT INTO activities(id,user_id,started_at,sport_type)
 VALUES ($1,$2,'2025-01-01 10:00:00+00','running')`, activity, user)
			var pending AccountOperation
			if mode == ExternalApproval {
				pending = f.submit(t)
			}
			gate, err := f.db.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(context.WithoutCancel(f.ctx))
			if _, err := gate.Exec(f.ctx, "SELECT id FROM agent_accesses WHERE id=$1 FOR KEY SHARE", access); err != nil {
				t.Fatal(err)
			}
			ready := make(chan uint32, 1)
			proceed := make(chan struct{})
			tool, _ := f.b.Registry.Get(f.req.ToolName)
			tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, _ json.RawMessage) (any, error) {
				// Time changes run as account work, in the same transaction.
				_, err := dbaccount.FollowUp(ctx, d.Tx, func(call context.Context) error {
					ready <- d.Tx.Conn().PgConn().PID()
					select {
					case <-proceed:
					case <-call.Done():
						return call.Err()
					}
					_, err := d.Tx.Exec(call, "UPDATE activities SET started_at=started_at+interval '1 minute' WHERE user_id=$1 AND id=$2", user, activity)
					return err
				})
				return nil, err
			}
			write := make(chan error, 1)
			go func() {
				if mode == ExternalDirect {
					_, err := f.b.SubmitOperation(f.ctx, f.req)
					write <- err
				} else {
					_, err := f.b.ApproveOperation(f.ctx, user, pending.ID, pending.PreviewHash)
					write <- err
				}
			}()
			var writer uint32
			select {
			case writer = <-ready:
			case err := <-write:
				t.Fatal("write did not reach the activity", err)
			case <-f.ctx.Done():
				t.Fatal(f.ctx.Err())
			}
			ended := make(chan error, 1)
			go func() {
				_, err := f.a.Deps.DB.EndExternalAccess(f.ctx, user, access)
				ended <- err
			}()
			// First the access removal waits for the gate. Then the activity
			// trigger waits for the removal. Releasing the gate must suffice.
			waitForOperationLock(t, f, gate.Conn().PgConn().PID(), 0)
			close(proceed)
			waitForOperationLock(t, f, gate.Conn().PgConn().PID(), writer)
			if err := gate.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if err := <-write; !errors.Is(err, database.ErrAccessNotFound) {
				t.Fatal("expected rollback after access removal", err)
			}
			f.assert(t, "SELECT started_at='2025-01-01 10:00:00+00' FROM activities WHERE id=$1", activity)
		})
	}
}

func waitForOperationLock(t *testing.T, f *operationFixture, gate, writer uint32) {
	t.Helper()
	for {
		var blocked bool
		err := f.db.QueryRow(f.ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
 WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid))
 AND ($2::int=0 OR pid=ANY(pg_blocking_pids($2))))`, gate, writer).Scan(&blocked)
		if err != nil {
			t.Fatal("waiting for lock chain", err)
		}
		if blocked {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOperationAccessDeletionBeforeSave(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	tx, err := f.db.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(f.ctx))
	if _, err := tx.Exec(f.ctx, "DELETE FROM agent_accesses WHERE id=$1", f.req.Access.ExternalID()); err != nil {
		t.Fatal(err)
	}
	out := make(chan error, 1)
	go func() {
		_, err := f.a.SubmitOperation(f.ctx, f.req)
		out <- err
	}()
	waitForOperationLock(t, f, tx.Conn().PgConn().PID(), 0)
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-out; !errors.Is(err, database.ErrAccessNotFound) {
		t.Fatal(err)
	}
	f.assert(t, "SELECT color='#111111' FROM tags WHERE id=$1", f.tag)
}

func TestOperationFollowUpAfterLostCommit(t *testing.T) {
	for _, undo := range []bool{false, true} {
		t.Run(fmt.Sprint("rollback=", undo), func(t *testing.T) {
			lost := &testdb.LostCommit{After: "pg_current_xact_id()", Undo: undo}
			f := newOperations(t, ExternalDirect, lost)
			f.a.launchSaved = func(fn func()) { fn() }
			tool, _ := f.a.Registry.Get(f.req.ToolName)
			write := tool.ExecuteWrite
			calls := 0
			tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
				*d.AfterCommit = append(*d.AfterCommit, func(context.Context) { calls++ })
				return write(ctx, d, user, args)
			}
			f.submit(t)
			lost.Require(t)
			if calls != 1 {
				t.Fatalf("started follow-up work %d times", calls)
			}
		})
	}
}

func TestOperationCanceledCaller(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	request, cancel := context.WithCancel(f.ctx)
	defer cancel()
	tool, _ := f.a.Registry.Get(f.req.ToolName)
	write := tool.ExecuteWrite
	tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
		result, err := write(ctx, d, user, args)
		cancel()
		return result, err
	}
	// The program learns that the change was made, and how to get its result.
	got, err := f.a.Change(request, f.req)
	if !errors.Is(err, ErrOperationResultUnavailable) || got.Outcome != agent.OutcomeSucceeded || !strings.Contains(got.Summary, textResultLater) || strings.Contains(got.Summary, "#222222") {
		t.Fatal(got.Summary, err)
	}
	again, err := f.b.SubmitOperation(f.ctx, f.req)
	if err != nil || !bytes.Contains(again.Result, []byte("#222222")) {
		t.Fatal(again.State, err)
	}
	f.assert(t, "SELECT color='#222222' FROM tags WHERE id=$1", f.tag)
}

func TestOperationCapabilityUnavailable(t *testing.T) {
	f := newOperations(t, ExternalDirect)
	f.submit(t)
	tool, _ := f.b.Registry.Get(f.req.ToolName)
	tool.RequiredCapabilities = CreateRoutingProfileVariantTool().RequiredCapabilities
	f.b.Deps.CapabilityProvider = routingUnavailableCapabilitiesForTest
	got, err := f.b.SubmitOperation(f.ctx, f.req)
	if err != nil || got.State != "executed" || got.Result != nil {
		t.Fatal(got.State, err)
	}
	// The access lacks no right, so the answer does not blame one.
	if answer, err := f.b.Change(f.ctx, f.req); err != nil || !strings.Contains(answer.Summary, "or Skadia itself, now lacks something") {
		t.Fatal(answer.Summary, err)
	}
	f.req.RequestID = "sample:02"
	if _, err = f.b.SubmitOperation(f.ctx, f.req); !errors.Is(err, agent.ErrFunctionUnavailable) {
		t.Fatal(err)
	}
}

func TestOperationImmediateResultAndPendingCheck(t *testing.T) {
	f := newOperations(t, ExternalApproval)
	tool, _ := f.b.Registry.Get(f.req.ToolName)
	prepare := tool.PrepareWrite
	blocked := true
	closed := 0
	tool.PrepareWrite = func(ctx context.Context, d *Deps, user string, args json.RawMessage) (*PreparedWrite, error) {
		p, err := prepare(ctx, d, user, args)
		if err != nil {
			return nil, err
		}
		p.ImmediateResult = map[string]any{"unchanged": true}
		p.checkPending = func(context.Context) (func(context.Context) error, func(), error) {
			return func(context.Context) error {
				if blocked {
					return database.ErrNotFound
				}
				return nil
			}, func() { closed++ }, nil
		}
		return p, nil
	}
	o := f.submit(t)
	approve := func(hash string) (AccountOperation, error) {
		return f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, hash)
	}
	if _, err := approve(o.PreviewHash); !errors.Is(err, database.ErrNotFound) {
		t.Fatal(err)
	}
	blocked = false
	updated, err := approve(o.PreviewHash)
	if err != nil || updated.State != "pending" || updated.PreviewHash == o.PreviewHash {
		t.Fatal(updated.State, err)
	}
	done, err := approve(updated.PreviewHash)
	if err != nil || done.State != "executed" || closed != 3 {
		t.Fatal(done.State, closed, err)
	}
	f.assert(t, "SELECT color='#111111' FROM tags WHERE id=$1", f.tag)
	f.assert(t, `SELECT result_detail='{"unchanged":true}' FROM agent_audit_log WHERE id=$1`, o.ID)
}

func TestOperationDirectPolicy(t *testing.T) {
	for _, tool := range []*Tool{DeleteTagTool(), testWriteTool("batch", nil)} {
		if tool.Name == "batch" {
			tool.Impact = Impact{Objects: ObjectsMany}
		}
		tool.ExternalWrite = ExternalWritePolicy{Mode: ExternalDirect}
		if tool.allowsExternalWrite() {
			t.Errorf("%s may run directly", tool.Name)
		}
	}
}

// Exercise the opt-in contract on a real tool. The second preparation must
// match the first, and a failure saving the decision must undo creation.
func TestOperationApprovalRollsBackTagCreation(t *testing.T) {
	fail := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, "UPDATE agent_operations") }}
	f := newOperations(t, ExternalApproval, fail)
	f.req.ToolName = CreateTagTool().Name
	f.req.Args = json.RawMessage(`{"name":"Sample label"}`)
	for _, g := range []*Gateway{f.a, f.b} {
		tool := CreateTagTool()
		tool.ExternalWrite = ExternalWritePolicy{Mode: ExternalApproval}
		g.Registry.Register(tool)
	}
	o := f.submit(t)
	if _, err := f.a.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash); err == nil {
		t.Fatal("expected save failure")
	}
	fail.Require(t)
	f.assert(t, "SELECT count(*)=0 FROM tags WHERE user_id=$1 AND name='Sample label'", f.req.UserID)
	done, err := f.b.ApproveOperation(f.ctx, f.req.UserID, o.ID, o.PreviewHash)
	if err != nil || done.State != "executed" {
		t.Fatal(done.State, err)
	}
	f.assert(t, "SELECT count(*)=1 FROM tags WHERE user_id=$1 AND name='Sample label'", f.req.UserID)
}
