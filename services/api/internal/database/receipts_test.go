package database

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// receiptFixture is an account with a bike, a chain on it, a stored tyre and an
// access. Its connections are strict, owner prepares and inspects.
type receiptFixture struct {
	t                  *testing.T
	ctx                context.Context
	db, owner          *DB
	user, access       string
	bike, chain, tyre  string
	today, day, before string // the day of the receipts and one before the bike
	since              time.Time
}

func newReceiptFixture(t *testing.T) *receiptFixture {
	t.Helper()
	db, ctx, user := workshopWriterFixture(t)
	now := time.Now().UTC()
	date := func(days int) string { return now.AddDate(0, 0, -days).Format(time.DateOnly) }
	f := &receiptFixture{t: t, ctx: ctx, db: db, owner: &DB{Pool: testdb.Open(t)}, user: user, today: date(0), day: date(10), before: date(40)}
	access, err := db.CreateExternalAccess(ctx, "Agent", []string{"gear", "documents"}, newAccessKey(user))
	if err != nil {
		t.Fatal(err)
	}
	f.access = access.ID
	f.since = now.AddDate(0, 0, -30).Truncate(24 * time.Hour)
	result := f.change(
		f.created("gear", "bike", "bike.road"), f.created("part", "chain", "bike.chain"), f.created("part", "tyre", "bike.tire"),
		WorkshopChange{Kind: "move", At: f.since, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: json.RawMessage(`{"moves":[{"partId":"chain","gearId":"bike","slot":"chain"}]}`)},
	)
	f.bike, f.chain, f.tyre = result.References["bike"].ID, result.References["chain"].ID, result.References["tyre"].ID
	return f
}

func (f *receiptFixture) created(kind, ref, typeKey string) WorkshopChange {
	return WorkshopChange{Kind: "create", At: f.since, Target: WorkshopRef{Kind: kind, LocalRef: ref}, Data: fmt.Appendf(nil, `{"identity":{"typeKey":%q,"name":%q},"skipAttributeDefaults":true}`, typeKey, ref)}
}

func (f *receiptFixture) change(changes ...WorkshopChange) WorkshopResult {
	f.t.Helper()
	for i := range changes {
		changes[i].Order = int64(i)
	}
	result, err := f.db.commitWorkshopCompat(f.ctx, f.user, changes)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

// task adds a maintenance task that starts on a day.
func (f *receiptFixture) task(target workshop.Target, start time.Time) string {
	f.t.Helper()
	return f.change(WorkshopChange{Kind: "service", At: start, Target: WorkshopRef{Kind: target.Kind, ID: target.ID},
		Data: fmt.Appendf(nil, `{"service":{"task":{"name":"Check","zone":"UTC","start":%q,"conditions":[{"metric":"distance_m","limit":500000}]}}}`, start.Format(time.RFC3339))}).OperationIDs[0]
}

// receipt is one of 30 euros whose file holds the text.
func (f *receiptFixture) receipt(source ImportSource, number, text string) Receipt {
	hash, title := fmt.Sprintf("%x", sha256.Sum256([]byte(f.user+text))), "Example shop "+number
	return Receipt{Source: source, Number: number, Document: model.GearDocument{UserID: f.user, DocType: "receipt", Title: &title,
		OriginalFilename: "receipt.pdf", ContentType: "application/pdf", FileSizeBytes: 7, FileHash: &hash,
		DocumentDate: &f.day, DocumentAmount: new(30.0), DocumentCurrency: new("EUR")}}
}

func (f *receiptFixture) file() (id string) {
	f.t.Helper()
	if err := f.owner.Pool.QueryRow(f.t.Context(), `INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
		VALUES ($1, 'document', 'local', $2, 'application/pdf', 'receipt.pdf', 7) RETURNING id::text`, f.user, uuid.NewString()).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// record runs the three parts of one call in a transaction.
func (f *receiptFixture) record(r Receipt, positions ...ReceiptPosition) (ReceiptOutcome, error) {
	f.t.Helper()
	r.Document.FileID = new(f.file())
	var out ReceiptOutcome
	err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) (err error) {
		if out, err = BeginReceiptTx(f.ctx, tx, f.user, r); err != nil || out.State != ReceiptRecorded {
			return err
		}
		if err := f.db.Accounts.InAgent(f.ctx, tx, func(ctx context.Context) error {
			w, err := f.db.WorkshopWriterTx(ctx, tx, f.user)
			if err != nil {
				return err
			}
			plan := ReceiptPlan{DocumentID: out.DocumentID, Day: f.day, Currency: "EUR", Total: 3000, Positions: positions}
			if r.Document.DocumentDate != nil {
				plan.Day = *r.Document.DocumentDate
			}
			for _, p := range positions {
				for _, units := range p.Shares {
					plan.Shipping -= units
				}
			}
			plan.Shipping += plan.Total
			out.Entries, err = w.RecordReceipt(ctx, plan)
			return err
		}); err != nil {
			return err
		}
		return EndReceiptTx(f.ctx, tx, f.user, f.access, r, uuid.NewString(), out.DocumentID, out.Entries)
	})
	return out, err
}

func (f *receiptFixture) recorded(r Receipt, positions ...ReceiptPosition) ReceiptOutcome {
	f.t.Helper()
	out, err := f.record(r, positions...)
	if err != nil || out.State != ReceiptRecorded {
		f.t.Fatalf("%s: %+v, %v", r.Number, out, err)
	}
	return out
}

// nothing expects a state without anything new.
func (f *receiptFixture) nothing(r Receipt, want ReceiptState) ReceiptOutcome {
	f.t.Helper()
	before := f.stock()
	out, err := f.record(r, newChain(1500, 1500))
	if err != nil || out.State != want {
		f.t.Fatalf("%s: %+v, %v, want %s", r.Number, out, err, want)
	}
	if after := f.stock(); after != before {
		f.t.Fatalf("%s: %s became %s", want, before, after)
	}
	return out
}

func (f *receiptFixture) stock() (all string) {
	f.t.Helper()
	if err := f.owner.Pool.QueryRow(f.t.Context(), `SELECT concat_ws(' ', (SELECT count(*) FROM gear_documents WHERE user_id = $1), (SELECT count(*) FROM gear_components WHERE user_id = $1),
		(SELECT count(*) FROM workshop_operations WHERE user_id = $1), (SELECT count(*) FROM agent_import_origins WHERE user_id = $1))`, f.user).Scan(&all); err != nil {
		f.t.Fatal(err)
	}
	return all
}

func (f *receiptFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.owner.Pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

// bookings are all purchases and services in the journal.
func (f *receiptFixture) bookings() (out []workshop.CostPosting) {
	f.t.Helper()
	for _, op := range f.snapshot().projection.Operations {
		if op.Kind != "cost" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			f.t.Fatal(err)
		}
		if p := e.Cost.Posting; p != nil {
			out = append(out, workshop.CostPosting{ID: op.ID, Target: op.Target, At: op.At, Kind: p.Kind, Amount: p.Amount, Currency: p.Currency, PayerGearID: p.PayerGearID, Storage: p.Storage, ReceiptIDs: p.ReceiptIDs})
		}
	}
	return out
}

func (f *receiptFixture) snapshot() *workshopSnapshot {
	f.t.Helper()
	s, err := loadWorkshopEvidence(f.ctx, f.db.Pool, f.user)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func newChain(shares ...int64) ReceiptPosition {
	return ReceiptPosition{Item: ReceiptNewPart, Identity: workshop.IdentityInput{Name: "Spare chain", TypeKey: "chain", Brand: "Example"}, Shares: shares}
}

func other(units int64) ReceiptPosition {
	return ReceiptPosition{Item: ReceiptOther, Shares: []int64{units}}
}

func TestRecordReceipt(t *testing.T) {
	f := newReceiptFixture(t)
	tasks := []string{f.task(workshopPart(f.chain), f.since), f.task(workshopPart(f.chain), f.since.Add(time.Hour))}
	gearTask := f.task(workshopGear(f.bike), f.since)
	charged := newChain(301, 300)
	charged.PayerGearID = f.bike
	out := f.recorded(f.receipt("example shop", "A-1", "one"), charged,
		ReceiptPosition{Item: ReceiptNewGear, Identity: workshop.IdentityInput{Name: "Trail shoes", TypeKey: "shoes.cycling.gravel", ApplicableSportPredicates: []gear.GearDefaultPredicate{}}, Shares: []int64{0}},
		ReceiptPosition{Item: ReceiptExisting, Target: workshopPart(f.tyre), Shares: []int64{499}},
		ReceiptPosition{Item: ReceiptWork, Target: workshopPart(f.chain), Text: "Waxed", TaskIDs: tasks, Shares: []int64{500}},
		ReceiptPosition{Item: ReceiptWork, Target: workshopGear(f.bike), Text: "Inspection", TaskIDs: []string{gearTask}, Day: f.today, Shares: []int64{1000}},
		other(150))
	if sizes := [][]ReceiptEntry{out.Entries[0], slices.Concat(out.Entries[1:]...)}; len(sizes[0]) != 2 || len(sizes[1]) != 5 {
		t.Fatalf("entries = %+v", out.Entries)
	}
	s := f.snapshot()
	bookings := f.bookings()
	sum := map[string]int64{}
	for _, c := range []struct {
		target workshop.Target
		want   string // kind, amount, payer
	}{
		{workshopPart(out.Entries[0][0].ID), "purchase 3.01 " + f.bike}, {workshopPart(out.Entries[0][1].ID), "purchase 3 " + f.bike},
		{workshopGear(out.Entries[1][0].ID), "purchase 0 " + out.Entries[1][0].ID}, {workshopPart(f.tyre), "purchase 4.99 "},
		{workshopPart(f.chain), "service 5 " + f.bike}, {workshopGear(f.bike), "service 10 " + f.bike},
	} {
		found := false
		for _, p := range bookings {
			if p.Target != c.target {
				continue
			}
			found = true
			got := fmt.Sprintf("%s %s %s", p.Kind, p.Amount, p.PayerGearID)
			if got != c.want || p.Storage != (p.PayerGearID == "") || !slices.Equal(p.ReceiptIDs, []string{out.DocumentID}) || p.At.Format(time.DateOnly) != f.day {
				t.Errorf("%v: %+v, want %s", c.target, p, c.want)
			}
		}
		if !found {
			t.Errorf("%v: no booking", c.target)
		}
	}
	for _, p := range bookings {
		units, err := workshop.ReceiptUnits(p.Amount, p.Currency)
		if err != nil {
			t.Fatal(err)
		}
		sum[p.Currency] += units
	}
	if sum["EUR"] != 3000 || len(sum) != 1 {
		t.Errorf("bookings add up to %v", sum)
	}
	shoes := s.projection.Identities[workshopGear(out.Entries[1][0].ID)]
	if shoes == nil || len(shoes.ApplicableSportPredicates) != 0 || shoes.PurchasedAt != f.day {
		t.Errorf("shoes = %+v", shoes)
	}
	for i, want := range map[int][]string{3: tasks, 4: {gearTask}} {
		at := slices.IndexFunc(s.projection.Services.Events, func(e workshop.ServiceEvent) bool { return e.ID == out.Entries[i][0].ID })
		if at < 0 || !slices.Equal(s.projection.Services.Events[at].TaskIDs, want) {
			t.Errorf("work %d = %+v, want tasks %v", i, s.projection.Services.Events, want)
		}
	}
	// A new part can take its place on the day it was bought.
	f.change(WorkshopChange{Kind: "move", At: f.since.AddDate(0, 0, 21), Target: WorkshopRef{Kind: "part", ID: out.Entries[0][0].ID},
		Data: fmt.Appendf(nil, `{"moves":[{"partId":%q},{"partId":%q,"gearId":%q,"slot":"chain"}]}`, f.chain, out.Entries[0][0].ID, f.bike)})
}

// One position alone and a receipt without costs are no split.
func TestRecordReceiptOfOnePosition(t *testing.T) {
	f := newReceiptFixture(t)
	f.recorded(f.receipt("shop", "1", "single"), newChain(3000))
	free := f.receipt("shop", "2", "free")
	free.EvenIfSimilar, free.Document.DocumentAmount = true, new(0.0)
	f.t.Run("free", func(t *testing.T) {
		out, err := f.recordPlan(free, ReceiptPlan{Day: f.day, Currency: "EUR", Positions: []ReceiptPosition{newChain(0, 0)}})
		if err != nil || len(out.Entries[0]) != 2 {
			t.Fatal(out, err)
		}
	})
}

func (f *receiptFixture) recordPlan(r Receipt, plan ReceiptPlan) (out ReceiptOutcome, err error) {
	r.Document.FileID = new(f.file())
	err = f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
		if out, err = BeginReceiptTx(f.ctx, tx, f.user, r); err != nil || out.State != ReceiptRecorded {
			return err
		}
		plan.DocumentID = out.DocumentID
		return f.db.Accounts.InAgent(f.ctx, tx, func(ctx context.Context) error {
			w, err := f.db.WorkshopWriterTx(ctx, tx, f.user)
			if err == nil {
				out.Entries, err = w.RecordReceipt(ctx, plan)
			}
			return err
		})
	})
	return out, err
}

func TestReceiptTwice(t *testing.T) {
	f := newReceiptFixture(t)
	first := f.recorded(f.receipt("shop", "A-1", "one"), newChain(1500, 1500))
	same := func(r Receipt, otherFile bool) {
		t.Helper()
		out := f.nothing(r, ReceiptKnown)
		if out.DocumentID != first.DocumentID || out.OtherFile != otherFile || !slices.EqualFunc(out.Entries, first.Entries, slices.Equal) {
			t.Errorf("again = %+v, want %+v", out, first)
		}
	}
	same(f.receipt("shop", "A-1", "one"), false)
	same(f.receipt("another name", "7", "one"), false)
	same(f.receipt("shop", "A-1", "printed again"), true)

	// The same day and amount under another number.
	like := f.nothing(f.receipt("shop", "A-2", "two"), ReceiptSimilar)
	if like.DocumentID != first.DocumentID || !like.Charged {
		t.Errorf("similar = %+v", like)
	}
	second := f.receipt("shop", "A-2", "two")
	second.EvenIfSimilar = true
	f.recorded(second, newChain(1500, 1500))
	if out := f.nothing(f.receipt("shop", "A-1", "two"), ReceiptConflict); out.DocumentID != "" || out.Entries != nil {
		t.Errorf("conflict = %+v", out)
	}

	if _, err := f.db.DeleteGearDocument(f.ctx, first.DocumentID, f.user); err != nil {
		t.Fatal(err)
	}
	gone := f.receipt("shop", "A-1", "one")
	gone.EvenIfSimilar = true
	if out := f.nothing(gone, ReceiptDeleted); out.DocumentID != "" {
		t.Errorf("deleted = %+v", out)
	}

	// Without the origins, as after restoring a backup, document and bookings count.
	f.exec(`DELETE FROM agent_import_origins WHERE user_id = $1`, f.user)
	if out := f.nothing(f.receipt("shop", "A-2", "two"), ReceiptStored); !out.Charged {
		t.Errorf("document = %+v", out)
	}
	if out := f.nothing(f.receipt("shop", "A-1", "one"), ReceiptSimilar); out.DocumentID == "" {
		t.Errorf("similar = %+v", out)
	}
	f.exec(`DELETE FROM gear_documents WHERE user_id = $1`, f.user)
	if out := f.nothing(f.receipt("shop", "A-1", "one"), ReceiptSimilar); !out.Charged {
		t.Errorf("booking without document = %+v", out)
	}
}

func TestReceiptProblems(t *testing.T) {
	f := newReceiptFixture(t)
	stranger := newReceiptFixture(t)
	late := f.task(workshopPart(f.chain), f.since.AddDate(0, 0, 25))
	wrongPayer, wrongType, badText := newChain(0), newChain(0), newChain(0)
	wrongPayer.PayerGearID, wrongType.Identity.TypeKey, badText.Identity.Name = stranger.bike, "chian", " "
	work := func(target workshop.Target, task, day string) ReceiptPosition {
		p := ReceiptPosition{Item: ReceiptWork, Target: target, Text: "Service", Day: day, Shares: []int64{0}}
		if task != "" {
			p.TaskIDs = []string{task}
		}
		return p
	}
	existing := func(part string) ReceiptPosition {
		return ReceiptPosition{Item: ReceiptExisting, Target: workshopPart(part), Shares: []int64{0}}
	}
	gearType := ReceiptPosition{Item: ReceiptNewGear, Identity: workshop.IdentityInput{Name: "Bike", TypeKey: "bike.chain"}, Shares: []int64{0}}
	f.recorded(f.receipt("shop", "bought", "bought"), ReceiptPosition{Item: ReceiptExisting, Target: workshopPart(f.chain), Shares: []int64{3000}})
	positions := []ReceiptPosition{other(3000), wrongPayer, wrongType, badText, existing(stranger.chain), existing(f.chain), existing(f.tyre), existing(f.tyre),
		work(workshopPart(f.chain), late, ""), work(workshopGear(f.bike), late, f.today), work(workshopGear(f.bike), "", "2999-01-01"), gearType, work(workshopPart(f.chain), late, f.today)}
	want := map[int]string{2: ReceiptUnknownPayer, 3: ReceiptUnknownType, 4: ReceiptInvalidDetails, 5: ReceiptUnknownItem, 6: ReceiptPurchased, 8: ReceiptItemTwice,
		9: ReceiptTaskStarted, 10: ReceiptUnknownTask, 11: ReceiptWorkDay, 12: ReceiptUnknownType}
	r := f.receipt("shop", "A-1", "one")
	r.EvenIfSimilar = true
	before := f.stock()
	_, err := f.record(r, positions...)
	refused, ok := errors.AsType[*ReceiptProblemsError](err)
	if !ok {
		t.Fatal(err)
	}
	checked, err := f.db.CheckReceipt(f.ctx, f.user, f.day, positions)
	if err != nil {
		t.Fatal(err)
	}
	for _, problems := range [][]ReceiptProblem{refused.Problems, checked} {
		got := map[int]string{}
		for _, p := range problems {
			got[p.Position] = p.Reason
		}
		if len(problems) != len(want) || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("problems = %v, want %v", got, want)
		}
	}
	if after := f.stock(); after != before {
		t.Errorf("%s became %s", before, after)
	}
	for _, day := range []string{"", "2026-02-30", "2999-01-01"} {
		if _, err := f.db.CheckReceipt(f.ctx, f.user, day, nil); !errors.Is(err, ErrReceiptDay) {
			t.Errorf("day %q: %v", day, err)
		}
	}
}

// Only a purchase that was not reversed stands in the way of another.
func TestReceiptOfAPurchasedPart(t *testing.T) {
	f := newReceiptFixture(t)
	purchase := func(body string) string {
		return f.change(WorkshopChange{Kind: "cost", At: f.since, Target: WorkshopRef{Kind: "part", ID: f.tyre}, Data: json.RawMessage(`{"cost":` + body + `}`)}).OperationIDs[0]
	}
	reverse := func(id string) { purchase(`{"decision":{"postingId":"` + id + `","action":"reverse"}}`) }
	position := ReceiptPosition{Item: ReceiptExisting, Target: workshopPart(f.tyre), Shares: []int64{3000}}
	for _, body := range []string{`{"posting":{"kind":"purchase","state":"booked","amount":"30","currency":"EUR","storage":true}}`, `{"posting":{"kind":"purchase","state":"unknownPrice","storage":true}}`} {
		id := purchase(body)
		if _, err := f.record(f.receipt("shop", "A-1", "one"), position); err == nil {
			t.Errorf("%s: booked twice", body)
		}
		reverse(id)
	}
	f.recorded(f.receipt("shop", "A-1", "one"), position)
}

// The user may upload the file of a recorded receipt later on.
func TestInsertEvaluatedDocument(t *testing.T) {
	f := newReceiptFixture(t)
	recorded, unknown := f.receipt("shop", "A-1", "one"), f.receipt("shop", "A-2", "two")
	f.recorded(recorded, newChain(3000))
	for _, c := range []struct {
		r    Receipt
		want string
	}{{recorded, "idle"}, {unknown, "pending"}} {
		doc := c.r.Document
		doc.GearID, doc.ProcessingStatus = &f.bike, "pending"
		stored, evaluate, err := f.db.InsertEvaluatedDocument(f.ctx, &doc)
		if err != nil || stored.ProcessingStatus != c.want || evaluate != (c.want == "pending") {
			t.Errorf("%s: %+v, %v, %v", c.r.Number, stored, evaluate, err)
		}
	}
}

// The user uploads the file while a program records it. Whoever comes second
// sees what the first one did.
func TestReceiptWhileItIsUploaded(t *testing.T) {
	f := newReceiptFixture(t)
	upload := func(r Receipt) model.GearDocument {
		doc := r.Document
		doc.GearID, doc.ProcessingStatus = &f.bike, "pending"
		return doc
	}
	pid := func(tx pgx.Tx) int { return int(tx.Conn().PgConn().PID()) }

	r, done := f.receipt("shop", "A-1", "one"), make(chan error, 1)
	r.Document.FileID = new(f.file())
	if err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
		out, err := BeginReceiptTx(f.ctx, tx, f.user, r)
		if err != nil {
			return err
		}
		go func() {
			doc := upload(r)
			stored, evaluate, err := f.db.InsertEvaluatedDocument(f.ctx, &doc)
			if err == nil && (evaluate || stored.ProcessingStatus != "idle") {
				err = fmt.Errorf("evaluated: %s", stored.ProcessingStatus)
			}
			done <- err
		}()
		gearMergeWaitForBlock(t, f.owner, pid(tx), done)
		return EndReceiptTx(f.ctx, tx, f.user, f.access, r, uuid.NewString(), out.DocumentID, [][]ReceiptEntry{})
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	r = f.receipt("shop", "A-2", "two")
	r.Document.FileID = new(f.file())
	var out ReceiptOutcome
	if err := f.db.withImportOrigins(f.ctx, f.user, func(tx pgx.Tx) error {
		go func() {
			done <- f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) (err error) {
				out, err = BeginReceiptTx(f.ctx, tx, f.user, r)
				return err
			})
		}()
		gearMergeWaitForBlock(t, f.owner, pid(tx), done)
		doc := upload(r)
		_, err := insertGearDocument(f.ctx, tx, &doc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || out.State != ReceiptStored {
		t.Errorf("after the upload: %+v, %v", out, err)
	}
}

// The document is deleted while the same receipt waits for its turn.
func TestReceiptWhileItIsDeleted(t *testing.T) {
	f := newReceiptFixture(t)
	first := f.recorded(f.receipt("shop", "A-1", "one"), newChain(3000))
	done := make(chan error, 1)
	var out ReceiptOutcome
	if err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
		if err := lockWorkshop(f.ctx, tx, f.user); err != nil {
			return err
		}
		go func() {
			done <- f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) (err error) {
				out, err = BeginReceiptTx(f.ctx, tx, f.user, f.receipt("shop", "A-1", "one"))
				return err
			})
		}()
		gearMergeWaitForBlock(t, f.owner, int(tx.Conn().PgConn().PID()), done)
		_, err := tx.Exec(f.ctx, `DELETE FROM gear_documents WHERE id = $1`, first.DocumentID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || out.State != ReceiptDeleted {
		t.Errorf("%+v, %v", out, err)
	}
}

// A receipt without what it became could not be answered again.
func TestReceiptOriginIsComplete(t *testing.T) {
	f := newReceiptFixture(t)
	for i, c := range []struct {
		own             any
		reason, entries any
		ok              bool
	}{{true, "done", "[]", true}, {true, "done", nil, false}, {true, nil, "[]", false}, {nil, "done", "[]", false}, {true, "done", "{}", false}, {true, "failed", "[]", false}} {
		_, err := f.owner.Pool.Exec(t.Context(), `INSERT INTO agent_import_origins (user_id, kind, source, external_id, access_id, file_hash, target_id, target_own, end_reason, entries)
			VALUES ($1, 'receipt', 'shop', $2, $3, $2, gen_random_uuid(), $4, $5, $6)`, f.user, fmt.Sprintf("%064d", i), f.access, c.own, c.reason, c.entries)
		if (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// A handed over receipt is no recording.
func TestReceiptIsNoRecording(t *testing.T) {
	f := newImportFixture(t)
	file := f.file()
	f.exec(`UPDATE agent_files SET format = 'pdf' WHERE id = $1`, file)
	if err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
		got, err := AcceptRecordingsTx(f.ctx, tx, f.user, f.access, "logbook", []ImportEntry{{ExternalID: "one", FileID: file}})
		if err == nil && !errors.Is(got[0].Err, ErrNotRecording) {
			t.Errorf("%+v", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReceiptFileGone(t *testing.T) {
	f := newReceiptFixture(t)
	r := f.receipt("shop", "A-1", "one")
	r.Document.FileID = new(uuid.NewString())
	err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
		_, err := BeginReceiptTx(f.ctx, tx, f.user, r)
		return err
	})
	if !errors.Is(err, ErrReceiptFileGone) {
		t.Fatal(err)
	}
}

// A merged part and gear that became a part are named where they are now.
func TestReceiptOutcomeFollowsMerges(t *testing.T) {
	p := workshop.Projection{Merges: map[workshop.Target]workshop.Target{workshopPart("double"): workshopPart("kept")}, Redirects: map[string]string{"wheelset": "part"}}
	o := receiptOrigin{documentID: "document", hash: "one", entries: [][]ReceiptEntry{{{"part", "double"}, {"part", "same"}}, {{"gear", "wheelset"}}, {{"cost", "double"}}}}
	got := o.outcome(p, "two")
	want := [][]ReceiptEntry{{{"part", "kept"}, {"part", "same"}}, {{"part", "part"}}, {{"cost", "double"}}}
	if got.State != ReceiptKnown || !got.OtherFile || !slices.EqualFunc(got.Entries, want, slices.Equal) {
		t.Errorf("outcome = %+v", got)
	}
}
