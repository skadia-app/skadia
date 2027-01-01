package tools

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// documentReads calls get_gear_documents the way a turn does: through the
// gateway, on the checked program connection and the assistant's reader.
type documentReads struct {
	gearToolFixture
	deps    *Deps
	gateway *Gateway
}

func newDocumentReads(t *testing.T) documentReads {
	t.Helper()
	fx := newGearToolFixture(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.ReadonlyPool.Close)
	reg := NewRegistry()
	reg.Register(GetGearDocumentsTool())
	deps := &Deps{DB: db}
	return documentReads{gearToolFixture: fx, deps: deps, gateway: NewGateway(reg, deps)}
}

// document stores one row. Every column a test does not name stays NULL, so a
// column default cannot supply a currency or a status.
func (d documentReads) document(t *testing.T, row map[string]any) string {
	t.Helper()
	values := map[string]any{
		"id": uuid.NewString(), "user_id": d.userID, "gear_id": d.gearID, "doc_type": "receipt",
		"original_filename": "synthetic.pdf", "content_type": "application/pdf", "file_size_bytes": 1,
		"document_amount": nil, "document_currency": nil, "extracted_data": nil,
	}
	maps.Copy(values, row)
	columns := make([]string, 0, len(values))
	for column := range values {
		columns = append(columns, column)
	}
	slices.Sort(columns)
	args, marks := make([]any, len(columns)), make([]string, len(columns))
	for i, column := range columns {
		args[i], marks[i] = values[column], "$"+strconv.Itoa(i+1)
	}
	_, err := d.pool.Exec(t.Context(), "INSERT INTO gear_documents ("+strings.Join(columns, ",")+") VALUES ("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		t.Fatalf("insert gear document: %v", err)
	}
	return values["id"].(string)
}

func (d documentReads) read(t *testing.T, user, gearID string, scopes ...agent.ReadScope) (agent.ToolRuntimeResult, error) {
	t.Helper()
	d.deps.Access = accessWith(agent.AccessSettings{ReadScopes: scopes})
	args, err := json.Marshal(map[string]string{"gear_id": gearID})
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.gateway.Read(dbaccount.Authenticated(context.Background(), user, true, true), ReadRequest{
		Access: agent.Assistant(),
		UserID: user, ToolName: "get_gear_documents", SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), Args: args,
	})
	return out.Result, err
}

// answer is the result as the model receives it.
func (d documentReads) answer(t *testing.T, scopes ...agent.ReadScope) (map[string]any, string) {
	t.Helper()
	got, err := d.read(t, d.userID, d.gearID, scopes...)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got.Result)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out, string(raw)
}

var (
	documentsOnly = []agent.ReadScope{agent.ScopeDocuments}
	documentsText = []agent.ReadScope{agent.ScopeDocuments, agent.ScopeDocumentsText}
)

// pick renders the named fields, so a test states a whole outcome at once.
func pick(t *testing.T, result map[string]any, keys ...string) string {
	t.Helper()
	out := map[string]any{}
	for _, key := range keys {
		if value, ok := result[key]; ok {
			out[key] = value
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

var documentTotalKeys = []string{"count", "included", "missing", "unknown", "currencies", "partial", "basis", "note", "total_cost", "total_cost_currency", "total_cost_by_currency"}

func TestGearDocumentTotalsCountOnlyStoredAmounts(t *testing.T) {
	d := newDocumentReads(t)
	// The extract carries other numbers and currencies; none of them counts.
	d.document(t, map[string]any{"document_amount": "0.00", "document_currency": "EUR", "extracted_data": `{"total_amount":30,"currency":"EUR"}`})
	d.document(t, map[string]any{"document_amount": "0.10", "document_currency": "EUR", "extracted_data": `{"total":99,"currency":"CHF"}`})
	d.document(t, map[string]any{"document_amount": "0.20", "document_currency": " eur "})
	d.document(t, map[string]any{"document_currency": "EUR", "extracted_data": `{"total_amount":7,"amount":7,"currency":"CHF"}`})
	d.document(t, map[string]any{"document_amount": "2.00", "extracted_data": `{"currency":"EUR"}`})
	d.document(t, map[string]any{"document_amount": "4.00", "document_currency": ""})

	const want = `{"basis":"stored","count":6,"currencies":1,"included":3,"missing":1,"partial":true,"total_cost":"0.30","total_cost_currency":"EUR","unknown":2}`
	for name, scopes := range map[string][]agent.ReadScope{"without text": documentsOnly, "with text": documentsText} {
		result, _ := d.answer(t, scopes...)
		if got := pick(t, result, documentTotalKeys...); got != want {
			t.Errorf("%s: %s\nwant %s", name, got, want)
		}
		var amounts []any
		for _, row := range result["documents"].([]any) {
			doc := row.(map[string]any)
			amounts = append(amounts, doc["document_amount"], doc["document_currency"])
		}
		got, _ := json.Marshal(amounts)
		if string(got) != `[0,"EUR",0.1,"EUR",0.2,"EUR",null,"EUR",2,null,4,null]` {
			t.Errorf("%s: stored amounts and currencies = %s", name, got)
		}
	}
}

func TestGearDocumentTotalsPerCurrency(t *testing.T) {
	for name, tc := range map[string]struct {
		rows [][2]any
		want string
	}{
		"no documents": {nil,
			`{"basis":"stored","count":0,"currencies":0,"included":0,"missing":0,"note":"no documents","partial":false,"unknown":0}`},
		"a stored zero": {[][2]any{{"0.00", "EUR"}},
			`{"basis":"stored","count":1,"currencies":1,"included":1,"missing":0,"partial":false,"total_cost":"0.00","total_cost_currency":"EUR","unknown":0}`},
		"amounts that cancel out": {[][2]any{{"5.00", "EUR"}, {"-5.00", "EUR"}},
			`{"basis":"stored","count":2,"currencies":1,"included":2,"missing":0,"partial":false,"total_cost":"0.00","total_cost_currency":"EUR","unknown":0}`},
		"a sum wider than one amount": {[][2]any{{"99999999.99", "EUR"}, {"99999999.99", "EUR"}, {"99999999.99", "EUR"}},
			`{"basis":"stored","count":3,"currencies":1,"included":3,"missing":0,"partial":false,"total_cost":"299999999.97","total_cost_currency":"EUR","unknown":0}`},
		"several currencies, a historical one among them": {[][2]any{{"1.05", "EUR"}, {"-0.10", "chf"}, {"3.00", "DEM"}, {nil, "SEK"}},
			`{"basis":"stored","count":4,"currencies":3,"included":3,"missing":1,"partial":true,"total_cost_by_currency":{"CHF":"-0.10","DEM":"3.00","EUR":"1.05"},"unknown":0}`},
		"only unknown codes": {[][2]any{{"1.00", "XXX"}, {"2.00", "Euro"}, {nil, nil}},
			`{"basis":"stored","count":3,"currencies":0,"included":0,"missing":1,"note":"no total possible","partial":true,"unknown":2}`},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDocumentReads(t)
			for _, row := range tc.rows {
				d.document(t, map[string]any{"document_amount": row[0], "document_currency": row[1]})
			}
			result, _ := d.answer(t, documentsOnly...)
			if got := pick(t, result, documentTotalKeys...); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
			if len(result["documents"].([]any)) != len(tc.rows) {
				t.Fatalf("documents = %v", result["documents"])
			}
		})
	}
}

func TestGearDocumentExtractFollowsTheTextRelease(t *testing.T) {
	d := newDocumentReads(t)
	for i, extract := range []any{`{"total":12345678901234567890.125,"n":9007199254740993}`, `{}`, `[1]`, `"text"`, `null`, nil} {
		d.document(t, map[string]any{"original_filename": "doc" + strconv.Itoa(i), "created_at": "2025-01-0" + strconv.Itoa(i+1), "extracted_data": extract})
	}
	states := func(result map[string]any) (out []string) {
		for _, row := range result["documents"].([]any) {
			doc := row.(map[string]any)
			if _, ok := doc["extracted_data"]; !ok {
				t.Fatalf("extracted_data missing: %v", doc)
			}
			if (doc["extracted_data"] != nil) != (doc["extract_status"] == "present") {
				t.Fatalf("status does not match the extract: %v", doc)
			}
			out = append(out, doc["extract_status"].(string))
		}
		return out
	}

	result, raw := d.answer(t, documentsText...)
	if got, want := states(result), []string{"present", "missing", "missing", "missing", "missing", "missing"}; !slices.Equal(got, want) || result["text"] != "available" {
		t.Fatalf("states = %v, text = %v", got, result["text"])
	}
	if !strings.Contains(raw, "12345678901234567890.125") || !strings.Contains(raw, "9007199254740993") {
		t.Fatalf("numbers of the extract lost precision: %s", raw)
	}

	unavailable := []string{"unavailable", "unavailable", "unavailable", "unavailable", "unavailable", "unavailable"}
	noDocumentText := func(context.Context) capabilities.Capabilities { return capabilities.Capabilities{} }
	for _, tc := range []struct {
		name         string
		scopes       []agent.ReadScope
		capabilities func(context.Context) capabilities.Capabilities
	}{
		{"setting off", documentsOnly, nil},
		{"no document text on this installation", documentsText, noDocumentText},
	} {
		d.deps.CapabilityProvider = tc.capabilities
		result, raw := d.answer(t, tc.scopes...)
		if got := states(result); !slices.Equal(got, unavailable) || result["text"] != "unavailable" || strings.Contains(raw, "12345678901234567890") {
			t.Fatalf("%s: states = %v, result %s", tc.name, got, raw)
		}
	}
}

func TestGearDocumentsStayWithTheirAccount(t *testing.T) {
	d := newDocumentReads(t)
	other := d.insertUser(t)
	foreignGear := d.insertGearForUser(t, other, "Other Bike", "bike", "bike", false)
	component := d.insertComponent(t, "Chain", "chain")

	// Same time: the ID decides. Without a time and a status: last, as null.
	first, second := "10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002"
	untimed := "00000000-0000-4000-8000-000000000001"
	d.document(t, map[string]any{"id": untimed, "original_filename": "untimed", "created_at": nil, "processing_status": nil})
	d.document(t, map[string]any{"id": second, "original_filename": "second", "created_at": "2025-03-01T10:00:00Z", "component_id": component})
	d.document(t, map[string]any{"id": first, "original_filename": "first", "created_at": "2025-03-01T10:00:00Z"})
	d.document(t, map[string]any{"original_filename": "component only", "gear_id": nil, "component_id": component, "document_amount": "8.00", "document_currency": "EUR"})
	// Rows whose links contradict their owner, in both directions.
	d.document(t, map[string]any{"original_filename": "mine on foreign gear", "gear_id": foreignGear, "document_amount": "1.00", "document_currency": "EUR"})
	d.document(t, map[string]any{"original_filename": "foreign on my gear", "user_id": other, "document_amount": "1.00", "document_currency": "EUR"})

	result, _ := d.answer(t, documentsOnly...)
	var names []any
	for _, row := range result["documents"].([]any) {
		names = append(names, row.(map[string]any)["original_filename"])
	}
	if got, _ := json.Marshal(names); string(got) != `["first","second","untimed"]` || result["total_cost"] != nil {
		t.Fatalf("documents = %s, total = %v", got, result["total_cost"])
	}
	last := result["documents"].([]any)[2].(map[string]any)
	if status, ok := last["processing_status"]; !ok || status != nil || last["date"] != nil {
		t.Fatalf("row without status and time = %v", last)
	}

	for name, read := range map[string][2]string{
		"foreign gear":            {d.userID, foreignGear},
		"own gear of another one": {other, d.gearID},
		"unknown gear":            {d.userID, uuid.NewString()},
	} {
		got, err := d.read(t, read[0], read[1], documentsOnly...)
		if err != nil {
			t.Fatal(name, err)
		}
		out := got.Result.(map[string]any)
		if out["count"] != 0 || len(out["documents"].([]map[string]any)) != 0 || out["note"] != "no documents" || out["total_cost"] != nil {
			t.Fatalf("%s: %v", name, out)
		}
	}
}

func TestGearDocumentsNeedTheDocumentRight(t *testing.T) {
	d := newDocumentReads(t)
	d.document(t, map[string]any{"document_amount": "3.00", "document_currency": "EUR"})

	// The equipment area is not needed for the documents of one item.
	result, _ := d.answer(t, documentsOnly...)
	if result["total_cost"] != "3.00" {
		t.Fatalf("result = %v", result)
	}
	for name, scopes := range map[string][]agent.ReadScope{
		"nothing":                            nil,
		"equipment and the text option only": {agent.ScopeGear, agent.ScopeDocumentsText},
	} {
		got, err := d.read(t, d.userID, d.gearID, scopes...)
		if _, ok := errors.AsType[*agent.AccessDeniedError](err); !ok || got.Result != nil {
			t.Fatalf("%s: %v, %v", name, got.Result, err)
		}
	}
}

func TestGearDocumentsCheckTheIDBeforeReading(t *testing.T) {
	// No database is set up: an ID that reached a query would fail otherwise.
	for _, id := range []string{"", "bike", "'; --", "{00000000-0000-4000-8000-000000000001}", "000000000000400080000000000000001"} {
		args, err := json.Marshal(map[string]string{"gear_id": id})
		if err != nil {
			t.Fatal(err)
		}
		_, err = executeGetGearDocuments(context.Background(), &Deps{}, uuid.NewString(), args)
		if _, ok := errors.AsType[agent.ToolInputError](err); !ok || id != "" && strings.Contains(err.Error(), id) {
			t.Fatalf("%q: %v", id, err)
		}
	}
}
