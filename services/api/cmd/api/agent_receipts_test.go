package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// receiptServer is an account with a bike in its workshop.
type receiptServer struct {
	*agentServer
	user accessUser
	bike string
	day  string
}

func newReceiptServer(t *testing.T, s *agentServer) *receiptServer {
	t.Helper()
	r := &receiptServer{agentServer: s, user: s.user(false), day: time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly)}
	if res, err := s.db.RunWorkshopTakeover(dbaccount.As(t.Context(), r.user.id), r.user.id, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("activate: %+v, %v", res, err)
	}
	r.bike, _ = s.made(r.agent().Key, "create_gear", "fixture:bike", `{"name":"Example bike","gear_type":"bike"}`)["gear_id"].(string)
	return r
}

func (r *receiptServer) agent() issuedAccess {
	r.t.Helper()
	return r.writer(r.user, []string{"gear", "documents"}, []string{"gear"})
}

func (r *receiptServer) pdf(key, text string) string {
	r.t.Helper()
	return r.upload(r.router, r.uploadToken(key), strings.NewReader("%PDF-1.4\n% "+r.user.id+text+"\n%%EOF\n"), http.StatusOK)
}

// receipt returns the arguments of an invented receipt with some of them replaced.
func (r *receiptServer) receipt(file string, changes map[string]any) string {
	r.t.Helper()
	args := map[string]any{
		"file_id": file, "seller": "Example shop", "receipt_number": "A-1", "date": r.day, "currency": "EUR",
		"total": "121.90", "discount": "10", "shipping": "4.90",
		"positions": []map[string]any{
			{"kind": "new_part", "type": "bike.chain", "name": "Example chain", "amount": "27"},
			{"kind": "new_part", "type": "bike.tire", "name": "Example tyre", "quantity": 2, "amount": "60", "charge_gear_id": r.bike},
			{"kind": "work", "gear_id": r.bike, "description": "Wheels trued", "amount": "40"},
		},
	}
	maps.Copy(args, changes)
	raw, err := json.Marshal(args)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

func (r *receiptServer) stock() (n [5]int) {
	r.t.Helper()
	for i, table := range []string{"gear_documents", "gear_components", "workshop_operations", "agent_import_origins", "user_files"} {
		n[i] = r.count(`SELECT count(*) FROM `+table+` WHERE user_id = $1`, r.user.id)
	}
	return n
}

// A program records a receipt with new parts, work, shipping and a discount, and
// learns which part is which. Handing it over again gives the same answer.
func TestExternalAgentsRecordAReceipt(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		r := newReceiptServer(t, s)
		first := r.agent()
		args := r.receipt(r.pdf(first.Key, "one"), nil)
		got := r.made(first.Key, "record_receipt", "receipt:one", args)
		document := fmt.Sprint(got["document_id"])
		positions, _ := got["positions"].([]any)
		if got["state"] != "recorded" || len(positions) != 3 {
			t.Fatalf("result: %v", got)
		}
		var ids [][]string
		for _, p := range positions {
			var entries []string
			for _, e := range p.(map[string]any)["entries"].([]any) {
				entries = append(entries, e.(map[string]any)["id"].(string))
			}
			ids = append(ids, entries)
		}
		if len(ids[0]) != 1 || len(ids[1]) != 2 || len(ids[2]) != 1 {
			t.Fatalf("entries: %v", ids)
		}

		// 127 without the discount of 10: the chain keeps 27 - 2.13.
		want := map[string]string{ids[0][0]: "24.87", ids[1][0]: "27.64", ids[1][1]: "27.64", r.bike: "36.85", "": "4.9"}
		amounts := map[string]string{}
		rows, err := s.fixture.Query(t.Context(), `SELECT COALESCE(target_id::text, ''), payload#>>'{cost,posting,amount}' FROM workshop_operations
			WHERE user_id = $1 AND kind = 'cost' AND payload#>'{cost,posting,receiptIds}' ? $2`, r.user.id, document)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var target, amount string
			if err := rows.Scan(&target, &amount); err != nil {
				t.Fatal(err)
			}
			if target == r.user.id {
				target = ""
			}
			amounts[target] = amount
		}
		if rows.Err() != nil || !maps.Equal(amounts, want) {
			t.Errorf("amounts %v, want %v (%v)", amounts, want, rows.Err())
		}
		if s.count(`SELECT count(*) FROM gear_documents d JOIN user_files f ON f.id = d.file_id WHERE d.id = $1 AND d.title = 'Example shop A-1' AND d.doc_type = 'receipt' AND d.document_amount = 121.9
			AND d.processing_status = 'idle' AND f.file_hash = d.file_hash`, document) != 1 {
			t.Error("the document does not belong to the receipt")
		}

		before := r.stock()
		same := func(name string, got map[string]any, state string) {
			t.Helper()
			if got["state"] != state || got["document_id"] != document || !reflect.DeepEqual(got["positions"], any(positions)) {
				t.Errorf("%s: %v", name, got)
			}
			if after := r.stock(); after != before {
				t.Errorf("%s: %v became %v", name, before, after)
			}
		}
		same("same request", r.made(first.Key, "record_receipt", "receipt:one", args), "recorded")
		same("new request", r.made(first.Key, "record_receipt", "receipt:two", args), "already_recorded")
		second := r.agent()
		again := r.pdf(second.Key, "one")
		same("other access and name", r.made(second.Key, "record_receipt", "receipt:one", r.receipt(again, map[string]any{"seller": "Example store", "receipt_number": "B-7"})), "already_recorded")
		got = r.made(second.Key, "record_receipt", "receipt:three", r.receipt(r.pdf(second.Key, "other"), nil))
		if got["file_differs"] != true {
			t.Errorf("another file: %v", got)
		}
		same("other file", got, "already_recorded")

		similar := r.made(second.Key, "record_receipt", "receipt:four", r.receipt(r.pdf(second.Key, "other"), map[string]any{"receipt_number": "A-2"}))
		if similar["state"] != "similar" || similar["document_id"] != document || similar["has_costs"] != true || r.stock() != before {
			t.Errorf("similar: %v, %v", similar, r.stock())
		}

		// The stored answer names the document only as long as it may be read.
		r.permit(r.user, first.Access.ID, []string{"gear"}, []string{"gear"})
		if got := r.change(first.Key, "record_receipt", "receipt:one", args); got.Result != nil {
			t.Errorf("result without the right: %s", got.raw)
		}
		if got := r.change(first.Key, "record_receipt", "receipt:five", args); !got.refused || slices.Contains(r.offer(first.Key).tools(), "record_receipt") {
			t.Errorf("without the right: %s", got.raw)
		}
	})
}

// Two instances get the same receipt at the same time.
func TestExternalAgentsRecordAReceiptAtOnce(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		r := newReceiptServer(t, s)
		var wg sync.WaitGroup
		var states [4]string
		for i := range states {
			access := r.agent()
			args := r.receipt(r.pdf(access.Key, "one"), nil)
			router := s.instance(true)
			wg.Go(func() {
				args := strings.Replace(args, "{", `{"request_id":"receipt:at-once",`, 1)
				got := readChange(s.send(context.WithoutCancel(t.Context()), router, access.Key, olderProtocol, "tools/call", "record_receipt", callMessage("record_receipt", args)))
				states[i] = fmt.Sprint(got.Result["state"])
			})
		}
		wg.Wait()
		slices.Sort(states[:])
		if states != [4]string{"already_recorded", "already_recorded", "already_recorded", "recorded"} {
			t.Errorf("states %v", states)
		}
		if got := r.stock(); got[0] != 1 || got[1] != 3 || got[3] != 1 || got[4] != 1 {
			t.Errorf("stock %v", got)
		}
	})
}

// What is wrong with a receipt comes in one answer, and nothing stays behind.
func TestExternalAgentsReceiptProblems(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		r := newReceiptServer(t, s)
		key := r.agent().Key
		file, before := r.pdf(key, "one"), r.stock()
		part := func(changes map[string]any) map[string]any {
			p := map[string]any{"kind": "new_part", "type": "bike.chain", "name": "Example chain", "amount": "10"}
			maps.Copy(p, changes)
			return p
		}
		for name, tc := range map[string]struct {
			changes map[string]any
			parts   []string
		}{
			"a cent": {map[string]any{"total": "121.91"}, []string{"0.01 EUR less than total"}},
			"unknown type": {map[string]any{"total": "10", "discount": "", "shipping": "", "positions": []any{part(map[string]any{"type": "chain with magic"})}},
				[]string{"position 1: unknown type, similar are", "bike.chain"}},
			"everything at once": {map[string]any{"total": "20", "discount": "", "shipping": "", "positions": []any{
				part(map[string]any{"name": " ", "amount": "-10"}), part(map[string]any{"type": "gizmo"}), map[string]any{"kind": "other", "amount": "10", "name": "Sealant"},
			}}, []string{"position 1: name is missing", "position 1: amount is no amount", "position 2: unknown type, ask the user", "position 3: name does not apply"}},
			"too many":      {map[string]any{"total": "10", "discount": "", "shipping": "", "positions": []any{part(map[string]any{"quantity": 100}), part(map[string]any{"amount": "0"})}}, []string{"more than 100 pieces"}},
			"three places":  {map[string]any{"currency": "KWD"}, []string{"three decimal places"}},
			"tomorrow":      {map[string]any{"date": time.Now().UTC().AddDate(0, 0, 3).Format(time.DateOnly)}, []string{"date is no usable day"}},
			"foreign bike":  {map[string]any{"total": "10", "discount": "", "shipping": "", "positions": []any{part(map[string]any{"charge_gear_id": "0198c0de-0000-7000-8000-000000000001"})}}, []string{"position 1: charge_gear_id is unknown"}},
			"no such file":  {map[string]any{"file_id": "0198c0de-0000-7000-8000-000000000001"}, []string{"upload the file again"}},
			"two targets":   {map[string]any{"total": "10", "discount": "", "shipping": "", "positions": []any{map[string]any{"kind": "existing", "amount": "10"}}}, []string{"either gear_id or component_id"}},
			"large voucher": {map[string]any{"discount": "127.01"}, []string{"discount is more than the sum"}},
		} {
			r.refused(key, "record_receipt", "receipt:"+strings.ReplaceAll(name, " ", "-"), r.receipt(file, tc.changes), tc.parts...)
		}
		gpx := r.writer(r.user, []string{"gear", "documents", "activities"}, []string{"gear", "activities"}).Key
		r.refused(gpx, "record_receipt", "receipt:gpx", r.receipt(r.upload(r.router, r.uploadToken(gpx), strings.NewReader("<gpx/>"), http.StatusOK), nil), "no PDF")
		if after := r.stock(); after != before {
			t.Errorf("%v became %v", before, after)
		}
	})
}
