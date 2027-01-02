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

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const nothingOfReceipt = `SELECT NOT EXISTS(SELECT FROM gear_documents WHERE user_id=$1) AND NOT EXISTS(SELECT FROM gear_components WHERE user_id=$1)
	AND NOT EXISTS(SELECT FROM agent_import_origins WHERE user_id=$1) AND NOT EXISTS(SELECT FROM user_files WHERE user_id=$1) AND NOT EXISTS(SELECT FROM agent_operations WHERE user_id=$1)`

const oneReceipt = `SELECT (SELECT count(*) FROM gear_documents WHERE user_id=$1)=1 AND (SELECT count(*) FROM gear_components WHERE user_id=$1)=2
	AND (SELECT count(*) FROM agent_import_origins WHERE user_id=$1)=1 AND (SELECT count(*) FROM user_files WHERE user_id=$1)=1`

// newReceiptOperations prepares the call of an invented receipt of two chains.
// stored runs after its file was stored.
func newReceiptOperations(t *testing.T, stored func(f *operationFixture, file string), tracers ...pgx.QueryTracer) *operationFixture {
	t.Helper()
	f := newWorkshopOperations(t, true, tracers...)
	keep := func(ctx context.Context, user, name, hash string, content []byte) (string, func(), error) {
		file := uuid.NewString()
		f.exec(t, `INSERT INTO user_files (id, user_id, file_type, storage_backend, storage_path, content_type, file_name, file_hash, size_bytes)
			VALUES ($1, $2, 'document', 'local', $3, 'application/pdf', $3, $4, $5)`, file, user, name, hash, len(content))
		if stored != nil {
			stored(f, file)
		}
		return file, func() {
			f.exec(t, `DELETE FROM user_files f WHERE id=$1 AND NOT EXISTS(SELECT FROM gear_documents WHERE file_id=f.id)`, file)
		}, nil
	}
	for _, g := range []*Gateway{f.a, f.b} {
		g.Registry.Register(RecordReceiptTool())
		g.Deps.KeepReceipt = keep
	}
	f.exec(t, `UPDATE agent_accesses SET read_scopes='["gear","documents"]' WHERE id=$1`, f.req.Access.ExternalID())
	// The account looks for a valid key again before it is done.
	f.exec(t, `INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, access_id)
		SELECT user_id, name, 'ska_abcdefgh', md5(id::text) || md5(id::text), '{agent:access}', id FROM agent_accesses WHERE id=$1`, f.req.Access.ExternalID())
	file, content := uuid.NewString(), []byte("%PDF-1.4 "+f.req.UserID)
	f.exec(t, `INSERT INTO agent_files (id, user_id, access_id, content_hash, format, content, expires_at)
		VALUES ($1, $2, $3, encode(sha256($4), 'hex'), 'pdf', $4, now() + interval '1 hour')`, file, f.req.UserID, f.req.Access.ExternalID(), content)
	f.req.ToolName = "record_receipt"
	f.req.Args = fmt.Appendf(nil, `{"file_id":%q,"seller":"Example\nshop","receipt_number":"A-1","date":%q,"currency":"eur","total":"50","positions":[{"kind":"new_part","type":"bike.chain","name":"Private chain","quantity":2,"amount":"50"}]}`,
		file, time.Now().UTC().AddDate(0, 0, -3).Format(time.DateOnly))
	return f
}

func (f *operationFixture) records(t *testing.T, g *Gateway) {
	t.Helper()
	got, err := g.SubmitOperation(f.ctx, f.req)
	if err != nil || got.State != OperationExecuted || !bytes.Contains(got.Result, []byte(`"state": "recorded"`)) && !bytes.Contains(got.Result, []byte(`"state":"recorded"`)) {
		t.Fatalf("%s %s %v", got.State, got.Result, err)
	}
	if bytes.Contains(got.Result, []byte("Private")) || bytes.Contains(got.Result, []byte("Example")) {
		t.Errorf("text of the receipt in the result: %s", got.Result)
	}
	f.assert(t, oneReceipt, f.req.UserID)
}

// Whatever fails, the receipt is recorded completely or not at all, and a later
// call finishes it.
func TestReceiptOperationRollback(t *testing.T) {
	for _, statement := range []string{"INSERT INTO gear_documents", "UPDATE gear_components", "INSERT INTO agent_import_origins", "UPDATE agent_files", "INSERT INTO agent_operations"} {
		t.Run(statement, func(t *testing.T) {
			fail := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, statement) }}
			f := newReceiptOperations(t, nil, fail)
			if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil {
				t.Fatal("missing failure")
			}
			fail.Require(t)
			f.assert(t, nothingOfReceipt, f.req.UserID)
			f.records(t, f.b)
			if o := f.latest(t); o.Summary != "Receipt A-1 from Example shop" {
				t.Errorf("summary %q", o.Summary)
			}
		})
	}
}

func TestReceiptOperationLostCommit(t *testing.T) {
	for _, undo := range []bool{false, true} {
		t.Run(fmt.Sprint(undo), func(t *testing.T) {
			lost := &testdb.LostCommit{After: "INSERT INTO agent_operations", Undo: undo}
			f := newReceiptOperations(t, nil, lost)
			f.records(t, f.a)
			lost.Require(t)
		})
	}
}

// A stored file can be removed before its document exists.
func TestReceiptOperationFileGone(t *testing.T) {
	gone := 0
	f := newReceiptOperations(t, func(f *operationFixture, file string) {
		if gone++; gone == 1 {
			f.exec(t, `DELETE FROM user_files WHERE id=$1`, file)
		}
	})
	f.records(t, f.a)
	if gone != 2 {
		t.Errorf("stored %d times", gone)
	}
}

// A full file store only matters for a receipt that gets a document.
func TestReceiptOperationWithoutStorage(t *testing.T) {
	f := newReceiptOperations(t, nil)
	full := errors.New("the store is full")
	for _, g := range []*Gateway{f.a, f.b} {
		g.Deps.KeepReceipt = func(context.Context, string, string, string, []byte) (string, func(), error) { return "", nil, full }
	}
	if _, err := f.a.SubmitOperation(f.ctx, f.req); !errors.Is(err, full) {
		t.Fatalf("new receipt: %v", err)
	}
	f.assert(t, nothingOfReceipt, f.req.UserID)
	f.exec(t, `INSERT INTO gear_documents (user_id, doc_type, original_filename, content_type, file_size_bytes, document_date, document_amount, document_currency)
		VALUES ($1, 'receipt', 'receipt.pdf', 'application/pdf', 1, $2::text::date, 50, 'EUR')`, f.req.UserID, time.Now().UTC().AddDate(0, 0, -3).Format(time.DateOnly))
	got, err := f.a.SubmitOperation(f.ctx, f.req)
	if err != nil || !bytes.Contains(got.Result, []byte(`similar`)) {
		t.Errorf("similar receipt: %s, %v", got.Result, err)
	}
	// It may come back with even_if_similar, so the file stays as long as before.
	f.assert(t, `SELECT expires_at > now() + interval '30 minutes' FROM agent_files WHERE user_id=$1`, f.req.UserID)

	f.exec(t, `UPDATE gear_documents d SET file_hash=f.content_hash FROM agent_files f WHERE d.user_id=$1 AND f.user_id=$1`, f.req.UserID)
	f.req.RequestID = "receipt:stored"
	got, err = f.a.SubmitOperation(f.ctx, f.req)
	if err != nil || !bytes.Contains(got.Result, []byte(`document_exists`)) {
		t.Errorf("stored receipt: %s, %v", got.Result, err)
	}
	f.assert(t, `SELECT expires_at < now() + interval '30 minutes' FROM agent_files WHERE user_id=$1`, f.req.UserID)
}

// Another change may hold the workshop for a moment.
func TestReceiptOperationWaitsForWorkshop(t *testing.T) {
	trace := &beforeWorkshopLock{}
	f := newReceiptOperations(t, nil, trace)
	blocker, err := f.db.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(f.ctx)
	if _, err := blocker.Exec(f.ctx, "SELECT FROM workshop_accounts WHERE user_id=$1 FOR NO KEY UPDATE", f.req.UserID); err != nil {
		t.Fatal(err)
	}
	trace.release = func() {
		if err := blocker.Rollback(f.ctx); err != nil {
			t.Error(err)
		}
	}
	f.records(t, f.a)
	if trace.release != nil {
		t.Fatal("did not encounter the lock")
	}
}

// beforeAuditSlot runs edit when a prepared call is about to wait for its slot.
type beforeAuditSlot struct{ edit func() }

func (b *beforeAuditSlot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if edit := b.edit; edit != nil && q.SQL == "SELECT pg_advisory_xact_lock(hashtext($1))" {
		b.edit = nil
		edit()
	}
	return ctx
}

func (*beforeAuditSlot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The right to read documents counts until the end of the change.
func TestReceiptOperationWithoutDocuments(t *testing.T) {
	withdraw := func(f *operationFixture) {
		f.exec(t, `UPDATE agent_accesses SET read_scopes='["gear"]' WHERE id=$1`, f.req.Access.ExternalID())
	}
	refused := func(t *testing.T, f *operationFixture) {
		t.Helper()
		got, err := f.a.SubmitOperation(f.ctx, f.req)
		if err == nil || got.Result != nil {
			t.Errorf("recorded without the right: %+v", got)
		}
		f.assert(t, nothingOfReceipt, f.req.UserID)
	}
	t.Run("before", func(t *testing.T) {
		f := newReceiptOperations(t, nil)
		withdraw(f)
		refused(t, f)
	})
	t.Run("while the file is stored", func(t *testing.T) {
		refused(t, newReceiptOperations(t, func(f *operationFixture, _ string) { withdraw(f) }))
	})
	t.Run("while a refused one waits", func(t *testing.T) {
		trace := &beforeWorkshopLock{}
		f := newReceiptOperations(t, nil, trace)
		f.req.Args = bytes.Replace(f.req.Args, []byte(`"bike.chain"`), []byte(`"bike.chian"`), 1)
		if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil || !strings.Contains(err.Error(), "similar are bike.chain") {
			t.Fatalf("with the right: %v", err)
		}
		f.req.RequestID = "receipt:refused"
		trace.edit = func() { withdraw(f) }
		if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil || strings.Contains(err.Error(), "chain") || trace.edit != nil {
			t.Errorf("without the right: %v", err)
		}
	})
	t.Run("while one with a wrong total waits", func(t *testing.T) {
		trace := &beforeAuditSlot{}
		f := newReceiptOperations(t, nil, trace)
		f.req.Args = bytes.Replace(f.req.Args, []byte(`"bike.chain"`), []byte(`"bike.chian"`), 1)
		f.req.Args = bytes.Replace(f.req.Args, []byte(`"total":"50"`), []byte(`"total":"-1"`), 1)
		if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil || !strings.Contains(err.Error(), "similar are bike.chain") {
			t.Fatalf("with the right: %v", err)
		}
		trace.edit = func() { withdraw(f) }
		if _, err := f.a.SubmitOperation(f.ctx, f.req); err == nil || strings.Contains(err.Error(), "chain") || trace.edit != nil {
			t.Errorf("without the right: %v", err)
		}
	})
	t.Run("while it is recorded", func(t *testing.T) {
		trace := &beforeWorkshopLock{}
		f := newReceiptOperations(t, nil, trace)
		trace.edit = func() { withdraw(f) }
		refused(t, f)
		if trace.edit != nil {
			t.Error("not withdrawn")
		}
	})
}

// What is wrong with the call alone needs no database.
func TestReceiptArgs(t *testing.T) {
	const day = "2026-04-05"
	parse := func(t *testing.T, head, positions string) (*receiptCall, string) {
		t.Helper()
		raw := json.RawMessage(`{"file_id":"0198c0de-0000-7000-8000-000000000001","seller":"Example shop","receipt_number":"A-1","date":"` + day + `",` + head + `,"positions":[` + positions + `]}`)
		if err := validateArgs("record_receipt", explained, recordReceiptInputSchema, raw); err != nil {
			t.Fatal(err)
		}
		var in receiptArgs
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		var problems receiptProblems
		call := in.parsed(&problems)
		if err := problems.err(); err != nil {
			return call, err.Error()
		}
		return call, ""
	}
	const other = `{"kind":"other","amount":"10"}`
	for name, tc := range map[string]struct{ head, positions, want string }{
		"one position":          {`"currency":"EUR","total":"10.00"`, other, ""},
		"free":                  {`"currency":"EUR","total":"0"`, `{"kind":"other","amount":"0"}`, ""},
		"one position differs":  {`"currency":"EUR","total":"9.99"`, other, "0.01 EUR more than total"},
		"whole yen":             {`"currency":"JPY","total":"10"`, other, ""},
		"yen with places":       {`"currency":"JPY","total":"10.5"`, other, "total is no amount"},
		"discount over the sum": {`"currency":"EUR","total":"0","discount":"11"`, other, "discount is more"},
		"all off, with tax":     {`"currency":"EUR","total":"2","discount":"10","tax":"2"`, other, "tax has no amount"},
		"negative":              {`"currency":"EUR","total":"-10"`, `{"kind":"other","amount":"-10"}`, "position 1: amount is no amount"},
		"101 pieces":            {`"currency":"EUR","total":"10"`, `{"kind":"new_part","type":"bike.chain","name":"Chain","quantity":100,"amount":"0"},` + other, "more than 100 pieces"},
		"no currency":           {`"currency":"XXX","total":"10"`, other, "currency is no ISO 4217 code"},
		"payer of work":         {`"currency":"EUR","total":"10"`, `{"kind":"work","amount":"10","gear_id":"0198c0de-0000-7000-8000-000000000002","description":"Check","charge_gear_id":"0198c0de-0000-7000-8000-000000000002"}`, "charge_gear_id does not apply"},
		"long type":             {`"currency":"EUR","total":"10"`, `{"kind":"new_part","name":"Chain","amount":"10","type":"` + strings.Repeat("chain", 21) + `"}`, "type is longer than 100 characters"},
		"unknown sport":         {`"currency":"EUR","total":"10"`, `{"kind":"new_gear","type":"shoes","name":"Shoes","amount":"10","applicable_sport_predicates":[{"sport_type":" "}]}`, "unknown sport"},
		"time of work":          {`"currency":"EUR","total":"10"`, `{"kind":"work","gear_id":"0198c0de-0000-7000-8000-000000000002","description":"Check","amount":"10","work_date":"2026-04-05T00:00:00+14:00"}`, "work_date is no usable day"},
		"long name":             {`"currency":"EUR","total":"10"`, `{"kind":"new_part","type":"bike.chain","amount":"10","name":"` + strings.Repeat("ä", 201) + `"}`, "name is longer than 200 characters"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, got := parse(t, tc.head, tc.positions); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
	// A call that breaks the schema names every position too.
	raw := `{"file_id":"0198c0de-0000-7000-8000-000000000001","seller":"Example shop","receipt_number":"A-1","date":"` + day + `","currency":"EUR","positions":[` +
		`{"kind":"other"},{"kind":"new_part","type":"bike.chain","name":"Chain","amount":"1","quantity":0},{"kind":"new_part","type":"bike.chain","amount":"1"},` +
		`{"kind":"new_gear","type":"shoes","name":"Shoes","amount":"1","applicable_sport_predicates":[{"sport":"running"}]},` +
		`{"kind":"work","gear_id":"0198c0de-0000-7000-8000-000000000002","description":"Check","amount":"1","work_date":"2026-04-05T00:00:00+14:00"},` + other + `]}`
	err := ValidateToolArgs(RecordReceiptTool(), json.RawMessage(raw))
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"total", "position 1: ", "position 2: ", "position 3: name is missing", "position 4: ", "position 5: work_date"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is not in %q", want, err)
		}
	}
	if strings.Contains(err.Error(), "position 6") {
		t.Error(err)
	}
	call, problem := parse(t, `"currency":"EUR","total":"10"`, `{"kind":"new_gear","type":"shoes","amount":"10","name":"Trail\u0000\n shoes\u202e \u2028 blue"}`)
	if got := call.plan.Positions[0].Identity; problem != "" || got.Name != "Trail shoes blue" || got.ApplicableSportPredicates == nil || len(got.ApplicableSportPredicates) != 0 {
		t.Errorf("%+v, %s", got, problem)
	}
}
