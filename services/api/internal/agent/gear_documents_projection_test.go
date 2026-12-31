package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

const gearDocumentsTool = "get_gear_documents"

// gearDocumentResult has the shape of get_gear_documents: a long extract on
// the first row, one missing and one unassigned amount.
func gearDocumentResult(rows, currencies int) string {
	documents := []any{}
	for i := range rows {
		row := map[string]any{"doc_type": "receipt", "original_filename": fmt.Sprintf("synthetic-receipt-%03d.pdf", i), "document_date": nil,
			"document_amount": 1.5, "document_currency": "EUR", "processing_status": "processed", "date": "2025-01-01",
			"extracted_data": nil, "extract_status": "missing"}
		if i == 0 {
			row["extracted_data"], row["extract_status"] = map[string]any{"vendor": strings.Repeat("ä", 3000)}, "present"
		}
		documents = append(documents, row)
	}
	data := map[string]any{"documents": documents, "count": rows, "included": rows - 2, "missing": 1, "unknown": 1,
		"currencies": currencies, "partial": true, "basis": "stored", "text": "available"}
	totals := map[string]string{}
	for i := range currencies {
		totals["C"+strconv.Itoa(10+i)] = "99999999999.99"
	}
	if currencies == 1 {
		data["total_cost"], data["total_cost_currency"] = "0.30", "EUR"
	} else if currencies > 1 {
		data["total_cost_by_currency"] = totals
	}
	return marshalReplay(data)
}

var smallestDocumentForm = []string{"basis", "count", "currencies", "missing", "text", "unknown"}

// checkDocumentPage holds for every reduction: the totals and counts keep
// covering all documents, and nothing shortened looks like a complete answer.
func checkDocumentPage(t *testing.T, data map[string]any, rows, currencies int) {
	t.Helper()
	for key, want := range map[string]int{"count": rows, "missing": 1, "unknown": 1, "currencies": currencies} {
		if got := resultCount(data[key]); got != want {
			t.Fatalf("%s = %d, want %d: %s", key, got, want, marshalReplay(data))
		}
	}
	if data["basis"] != "stored" || data["text"] != "available" {
		t.Fatalf("basis or text lost: %s", marshalReplay(data))
	}
	byCurrency, many := data["total_cost_by_currency"].(map[string]any)
	if many && len(byCurrency) != currencies || data["total_cost"] != nil && (currencies != 1 || data["total_cost_currency"] != "EUR") || data["total_cost"] == nil && data["total_cost_currency"] != nil {
		t.Fatalf("part of the totals: %s", marshalReplay(data))
	}
	if (many || data["total_cost"] != nil) && (data["partial"] != true || resultCount(data["included"]) != rows-2) {
		t.Fatalf("totals without their limits: %s", marshalReplay(data))
	}
	visible, listed := data["documents"].([]any)
	if data["visible_count"] != nil && resultCount(data["visible_count"]) != len(visible) || listed && len(visible) == 0 && rows > 0 {
		t.Fatalf("visible rows are miscounted: %s", marshalReplay(data))
	}
	smallest := slices.Equal(slices.Sorted(maps.Keys(data)), smallestDocumentForm)
	if len(visible) < rows && data["visible_count"] == nil && rows > 0 && !smallest {
		t.Fatalf("left out rows without saying so: %s", marshalReplay(data))
	}
	for _, item := range visible {
		row := item.(map[string]any)
		for _, key := range []string{"doc_type", "document_amount", "document_currency", "extract_status"} {
			if _, ok := row[key]; !ok {
				t.Fatalf("row is not complete: %s", marshalReplay(row))
			}
		}
		if value, ok := row["extracted_data"]; ok && value == nil && row["extract_status"] == "present" {
			t.Fatalf("left out extract reads as empty: %s", marshalReplay(row))
		}
	}
}

func TestGearDocumentProjectionBudgets(t *testing.T) {
	const rows = 40
	for _, currencies := range []int{1, 3, 30} {
		p := newProjection(gearDocumentsTool, gearDocumentResult(rows, currencies), ResultStatus{Outcome: OutcomeSucceeded})
		if p.Coverage != "complete" {
			t.Fatalf("coverage = %s", p.Coverage)
		}
		for _, budget := range []int{100_000, 9000, 3000, 1200, 500, 350, 200} {
			p = p.fitBudget(gearDocumentsTool, budget)
			raw := marshalReplay(p)
			if budget == 100_000 {
				if p.DetailsLimited || !strings.Contains(raw, "vendor") {
					t.Fatal("a result within the budget changed")
				}
				continue
			}
			data, ok := p.Data.(map[string]any)
			if !ok || utf8.RuneCountInString(raw) > budget || !p.DetailsLimited || p.Coverage != "complete" {
				t.Fatalf("%d currencies at %d: %s", currencies, budget, raw)
			}
			checkDocumentPage(t, data, rows, currencies)
			switch {
			case budget == 9000 && len(data["documents"].([]any)) == 0:
				t.Fatalf("no rows left: %s", raw)
			case budget == 500 && currencies == 1 && data["total_cost"] != "0.30":
				t.Fatalf("the one total was dropped: %s", raw)
			case budget == 500 && currencies == 3 && len(data["total_cost_by_currency"].(map[string]any)) != 3:
				t.Fatalf("three totals were dropped: %s", raw)
			case budget == 500 && currencies == 30 && (data["total_cost_by_currency"] != nil || data["partial"] != true || resultCount(data["included"]) != rows-2):
				t.Fatalf("thirty totals cannot fit, the limits can: %s", raw)
			case budget == 200 && !slices.Equal(slices.Sorted(maps.Keys(data)), smallestDocumentForm):
				t.Fatalf("smallest form = %s", raw)
			}
		}
		// What was dropped once stays dropped.
		p = p.fitBudget(gearDocumentsTool, 200)
		before := marshalReplay(p)
		if got := marshalReplay(p.fitBudget(gearDocumentsTool, 100_000)); got != before {
			t.Fatalf("a later fit restored data: %s", got)
		}
		p = p.fitBudget(gearDocumentsTool, 100)
		if p.Data != nil || p.Coverage != "unknown" || !p.DetailsLimited {
			t.Fatalf("missing marker: %s", marshalReplay(p))
		}
	}
}

// An answer without a total, without documents or without document text keeps
// saying so when it is shortened.
func TestGearDocumentProjectionKeepsWhatIsAbsent(t *testing.T) {
	for name, tc := range map[string]struct {
		data map[string]any
		want []string
	}{
		"no documents": {map[string]any{"documents": []any{}, "count": 0, "included": 0, "missing": 0, "unknown": 0, "currencies": 0,
			"partial": false, "basis": "stored", "text": "unavailable", "note": "no documents"},
			[]string{`"count":0`, `"currencies":0`, `"text":"unavailable"`}},
		"nothing to total": {map[string]any{"documents": []any{map[string]any{"doc_type": "receipt", "original_filename": strings.Repeat("x", 600),
			"document_amount": 2.0, "document_currency": nil, "extracted_data": nil, "extract_status": "unavailable"}},
			"count": 1, "included": 0, "missing": 0, "unknown": 1, "currencies": 0, "partial": true, "basis": "stored", "text": "unavailable", "note": "no total possible"},
			[]string{`"count":1`, `"unknown":1`, `"currencies":0`, `"text":"unavailable"`}},
	} {
		p := newProjection(gearDocumentsTool, marshalReplay(tc.data), ResultStatus{Outcome: OutcomeSucceeded})
		for _, budget := range []int{500, 200} {
			p = p.fitBudget(gearDocumentsTool, budget)
			raw := marshalReplay(p)
			if utf8.RuneCountInString(raw) > budget || strings.Contains(raw, "total_cost") {
				t.Fatalf("%s at %d: %s", name, budget, raw)
			}
			for _, part := range tc.want {
				if !strings.Contains(raw, part) {
					t.Fatalf("%s at %d lost %s: %s", name, budget, part, raw)
				}
			}
		}
	}
}

// Extracts and file names go first, then rows.
func TestGearDocumentProjectionLeavesDetailsOutFirst(t *testing.T) {
	const rows = 10
	full := newProjection(gearDocumentsTool, gearDocumentResult(rows, 1), ResultStatus{Outcome: OutcomeSucceeded})
	p := full.fitBudget(gearDocumentsTool, 2500)
	data := p.Data.(map[string]any)
	visible := data["documents"].([]any)
	if len(visible) != rows || strings.Contains(marshalReplay(p), "extracted_data") || visible[0].(map[string]any)["extract_status"] != "present" {
		t.Fatalf("extracts should go before rows: %s", marshalReplay(p))
	}
	p = full.fitBudget(gearDocumentsTool, 2000)
	data = p.Data.(map[string]any)
	if len(data["documents"].([]any)) != rows || strings.Contains(marshalReplay(p), "original_filename") {
		t.Fatalf("file names should go before rows: %s", marshalReplay(p))
	}
}

type fixedResultRuntime struct {
	plainRuntime
	summary string
}

func (r fixedResultRuntime) Execute(context.Context, ToolRuntimeRequest, SSESink) (ToolRuntimeResult, error) {
	return ToolRuntimeResult{Outcome: OutcomeSucceeded, Summary: r.summary}, nil
}

// The model request and the card are reduced from the full result, and a
// later request only reduces further.
func TestGearDocumentResultReachesModelAndCardReduced(t *testing.T) {
	const rows, currencies = 40, 30
	a := &Agent{tools: fixedResultRuntime{summary: gearDocumentResult(rows, currencies)}}
	for _, limit := range []int{500, 200} {
		sink := &captureSink{}
		msg, _, err := a.executeToolCall(t.Context(), ChatRequest{MessageID: "m1"}, pendingToolCall{ID: "c1", Name: gearDocumentsTool, Args: `{}`}, 1,
			sink, &exposureState{loaded: []string{gearDocumentsTool}}, nil, &toolTurn{limit: limit}, false)
		if err != nil {
			t.Fatal(err)
		}
		card := sink.events[len(sink.events)-1]
		for name, raw := range map[string]string{"model": msg.Content, "card": card.Summary} {
			var out map[string]any
			dec := json.NewDecoder(strings.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&out); err != nil || utf8.RuneCountInString(raw) > 500 {
				t.Fatalf("%s at %d: %v %s", name, limit, err, raw)
			}
			if name == "model" {
				if utf8.RuneCountInString(raw) > limit || out["details_limited"] != true || out["coverage"] != "complete" {
					t.Fatalf("model at %d: %s", limit, raw)
				}
				out = out["data"].(map[string]any)
			}
			checkDocumentPage(t, out, rows, currencies)
		}
		if !card.DetailsLimited || card.Coverage != "complete" {
			t.Fatalf("card status = %+v", card.ResultStatus)
		}
		msg.reduce(200)
		if utf8.RuneCountInString(msg.Content) > 200 || !strings.Contains(msg.Content, `"basis":"stored"`) || strings.Contains(msg.Content, "documents\"") {
			t.Fatalf("next request: %s", msg.Content)
		}
	}
}
