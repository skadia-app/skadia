package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Document extraction writes proposals with the statement below (the ML
// service's document proposal insert). Running it again after the proposal
// was confirmed and converted into a part must neither restore the
// equipment nor start any period for it.
const documentProposalInsert = `INSERT INTO gear (id, user_id, name, type, scope, brand, model,
                  purchase_price, currency, review_status, source_document_id, created_at)
SELECT gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, $8, 'pending_review', $9, NOW()
WHERE NOT EXISTS (
    SELECT 1 FROM gear
    WHERE user_id = $1 AND source_document_id = $9 AND name = $2 AND type = $3
      AND brand IS NOT DISTINCT FROM $5 AND model IS NOT DISTINCT FROM $6
      AND purchase_price IS NOT DISTINCT FROM $7 AND currency IS NOT DISTINCT FROM $8)`

func TestWorkshopDocumentReextractionAfterConversion(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	doc, bike := uuid.NewString(), uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Tour','bike','bike')`, bike, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_documents(id,user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes)
 VALUES($1,$2,$3,'invoice','invoice.pdf','application/pdf',10)`, doc, owner, bike); err != nil {
		t.Fatal(err)
	}
	extract := func(price string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, documentProposalInsert, owner, "Chain", "bike.chain", "bike", "Maker", "C12", price, "EUR", doc); err != nil {
			t.Fatal(err)
		}
	}
	extract("29.90")
	var source string
	if err := db.Pool.QueryRow(ctx, `SELECT id FROM gear WHERE user_id=$1 AND source_document_id=$2`, owner, doc).Scan(&source); err != nil {
		t.Fatal(err)
	}
	// A legacy review confirms the proposal before the account is taken over.
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET review_status='confirmed' WHERE id=$1`, source); err != nil {
		t.Fatal(err)
	}
	read := func() WorkshopView {
		t.Helper()
		v, err := db.WorkshopView(ctx, owner, WorkshopQuery{})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	submit := func(changes ...WorkshopChange) WorkshopResult {
		t.Helper()
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: read().Revision, Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("%v %+v", err, preview.Issues)
		}
		return result
	}
	submit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	seed, _ := json.Marshal(map[string]string{"sourceGearId": source})
	part := submit(
		WorkshopChange{Kind: "create", At: at, Target: WorkshopRef{Kind: "part", LocalRef: "p"}, Data: seed},
		WorkshopChange{Kind: "conversion", At: at, Order: 1, Target: WorkshopRef{Kind: "gear", ID: source}, Data: json.RawMessage(`{"conversion":{"action":"convert","partId":"p"}}`)},
	).References["p"]

	type state struct {
		gear, pending, operations int
		review, status            string
	}
	snapshot := func() state {
		t.Helper()
		var s state
		if err := db.Pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM gear WHERE user_id=$1),
 (SELECT count(*) FROM gear WHERE user_id=$1 AND review_status='pending_review'),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1),
 (SELECT review_status||'/'||status FROM gear WHERE id=$2),
 (SELECT status FROM gear_components WHERE id=$3)`, owner, source, part.ID).Scan(&s.gear, &s.pending, &s.operations, &s.review, &s.status); err != nil {
			t.Fatal(err)
		}
		return s
	}
	confirmed := func(v WorkshopView) (n int) {
		for _, item := range v.Items {
			if item.Review == "none" || item.Review == "confirmed" {
				n++
			}
		}
		return n
	}
	converted := snapshot()
	if converted.review != "converted/retired" || converted.pending != 0 {
		t.Fatalf("after conversion %+v", converted)
	}
	beforeView := read()
	if confirmed(beforeView) != 2 {
		t.Fatalf("inventory after conversion %+v", beforeView.Items)
	}

	// Identical re-extraction: the converted row still identifies the source.
	extract("29.90")
	if again := snapshot(); again != converted {
		t.Fatalf("re-extraction changed %+v to %+v", converted, again)
	}
	if v := read(); confirmed(v) != 2 || len(v.Items) != len(beforeView.Items) {
		t.Fatalf("re-extraction resurrected equipment %+v", v.Items)
	}

	// A differing extraction is a new proposal only: no journal entry, no
	// confirmed item and the converted part keeps its state.
	extract("31.90")
	changed := snapshot()
	if changed.pending != 1 || changed.operations != converted.operations || changed.status != converted.status || changed.review != converted.review {
		t.Fatalf("new extraction %+v, before %+v", changed, converted)
	}
	if v := read(); confirmed(v) != 2 {
		t.Fatalf("proposal counted as confirmed inventory %+v", v.Items)
	}
}
