package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// ReceiptItem says what a position of a receipt paid for.
type ReceiptItem string

const (
	ReceiptNewPart  ReceiptItem = "new_part"
	ReceiptNewGear  ReceiptItem = "new_gear"
	ReceiptExisting ReceiptItem = "existing"
	ReceiptWork     ReceiptItem = "work"
	// ReceiptOther is a purchase for the storage that nobody follows by itself.
	ReceiptOther ReceiptItem = "other"
)

// ReceiptPosition is one position of a receipt.
type ReceiptPosition struct {
	Item ReceiptItem
	// Identity describes each new piece. The day of the receipt is added.
	Identity workshop.IdentityInput
	// Target is the gear or part that existed before.
	Target workshop.Target
	// PayerGearID is the gear whose costs a part adds to. Empty is the storage.
	PayerGearID string
	// Work, if anything was done, with the tasks it settled and its day.
	Text    string
	TaskIDs []string
	Day     string
	// Shares is what each piece cost, in units of the currency.
	Shares []int64
}

// ReceiptPlan is a receipt whose amounts are divided.
type ReceiptPlan struct {
	DocumentID    string
	Day, Currency string
	// Total and Shipping are units of the currency.
	Total, Shipping int64
	Positions       []ReceiptPosition
}

// ReceiptEntry is what one piece of a position became.
type ReceiptEntry struct {
	Kind string `json:"kind"` // gear, part, service or cost
	ID   string `json:"id"`
}

// Why a position of a receipt cannot be recorded.
const (
	ReceiptUnknownType    = "unknown_type"
	ReceiptInvalidDetails = "invalid_details"
	ReceiptUnknownItem    = "unknown_item"
	ReceiptUnknownPayer   = "unknown_payer"
	ReceiptPurchased      = "already_purchased"
	ReceiptItemTwice      = "named_twice"
	ReceiptUnknownTask    = "unknown_task"
	ReceiptTaskStarted    = "task_starts_later"
	ReceiptWorkDay        = "work_day"
)

// ReceiptProblem is the reason for one position, counted from 1.
type ReceiptProblem struct {
	Position int
	Reason   string
	Similar  []string // keys of types that the text could mean
}

// ReceiptProblemsError lists everything that keeps a receipt from being recorded.
type ReceiptProblemsError struct{ Problems []ReceiptProblem }

func (e *ReceiptProblemsError) Error() string {
	reasons := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		reasons[i] = fmt.Sprintf("%d: %s", p.Position, p.Reason)
	}
	return "positions of the receipt cannot be recorded: " + strings.Join(reasons, ", ")
}

// ErrReceiptDay means that the day of a receipt is no day or lies in the future.
var ErrReceiptDay = errors.New("the receipt has no usable day")

// CheckReceipt returns the problems of the positions as far as the recorded
// equipment shows them. Amounts do not matter.
func (db *DB) CheckReceipt(ctx context.Context, owner, day string, positions []ReceiptPosition) ([]ReceiptProblem, error) {
	s, err := loadWorkshopEvidence(ctx, db.Pool, owner)
	if err != nil {
		return nil, err
	}
	b := receiptBooking{d: &workshopDraft{s: s, at: time.Now().UTC()}, plan: ReceiptPlan{Day: day, Positions: positions}}
	if err := b.check(); err != nil {
		return nil, err
	}
	return b.problems, nil
}

// RecordReceipt records all positions of a receipt with their costs, or none. The
// entries follow the order of the positions and their pieces.
func (w *WorkshopWriter) RecordReceipt(ctx context.Context, plan ReceiptPlan) ([][]ReceiptEntry, error) {
	b := receiptBooking{plan: plan}
	result, err := w.draft(ctx, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		b.d = d
		if err := b.check(); err != nil {
			return err
		}
		if len(b.problems) > 0 {
			return &ReceiptProblemsError{b.problems}
		}
		return b.book()
	})
	if err != nil {
		return nil, err
	}
	// Entries of new pieces and of work carry a name or a place in the request.
	for i, id := range result.OperationIDs {
		if at, ok := b.byOperation[i]; ok {
			b.entries[at[0]][at[1]].ID = id
		}
	}
	for _, pieces := range b.entries {
		for i := range pieces {
			if target, ok := result.References[pieces[i].ID]; ok {
				pieces[i].ID = target.ID
			}
		}
	}
	return b.entries, nil
}

// receiptBooking turns a receipt into changes of the journal.
type receiptBooking struct {
	d        *workshopDraft
	plan     ReceiptPlan
	at       time.Time // the start of the day of the receipt
	work     map[int]receiptWork
	problems []ReceiptProblem

	entries [][]ReceiptEntry
	// byOperation names the entries whose ID is that of a change.
	byOperation map[int][2]int
}

// receiptWork is when work was done and the tasks it settled.
type receiptWork struct {
	at    time.Time
	tasks []string
}

func (b *receiptBooking) refuse(position int, reason string, similar ...string) {
	b.problems = append(b.problems, ReceiptProblem{Position: position + 1, Reason: reason, Similar: similar})
}

func (b *receiptBooking) check() error {
	var err error
	if b.at, err = b.d.statedTime(b.plan.Day); err != nil || b.plan.Day == "" {
		return ErrReceiptDay
	}
	b.work = map[int]receiptWork{}
	seen := map[workshop.Target]bool{}
	for i := range b.plan.Positions {
		p := &b.plan.Positions[i]
		if p.PayerGearID != "" && !b.exists(workshopGear(p.PayerGearID)) {
			b.refuse(i, ReceiptUnknownPayer)
		}
		switch p.Item {
		case ReceiptNewPart, ReceiptNewGear:
			b.checkNew(i, p)
		case ReceiptExisting, ReceiptWork:
			if !b.exists(p.Target) {
				b.refuse(i, ReceiptUnknownItem)
				continue
			}
			if p.Item == ReceiptWork {
				b.checkWork(i, p)
				continue
			}
			switch {
			case seen[p.Target]:
				b.refuse(i, ReceiptItemTwice)
			case b.d.s.projection.Costs.Purchased(p.Target):
				b.refuse(i, ReceiptPurchased)
			}
			seen[p.Target] = true
		}
	}
	return nil
}

func (b *receiptBooking) exists(t workshop.Target) bool {
	_, err := b.d.s.resolve(t.Kind, t.ID)
	return err == nil && t.Kind != "account"
}

// checkNew resolves the type of a new piece. An unknown one is never guessed.
func (b *receiptBooking) checkNew(i int, p *ReceiptPosition) {
	c := b.d.s.catalog
	c.ComponentAttributeDefaults, c.GearAttributeDefaults = nil, nil
	target := workshopPart("new")
	kinds := c.ComponentTypeResolver()
	if p.Item == ReceiptNewPart {
		key, ok := kinds.Resolve(p.Identity.TypeKey)
		if !ok {
			b.refuse(i, ReceiptUnknownType, c.SimilarComponentTypes(p.Identity.TypeKey)...)
			return
		}
		p.Identity.TypeKey = key
	} else {
		target = workshopGear("new")
		if kinds.EntryKind(p.Identity.TypeKey) != gear.EntryGear {
			b.refuse(i, ReceiptUnknownType, c.SimilarGearTypes(p.Identity.TypeKey)...)
			return
		}
	}
	p.Identity.PurchasedAt = b.plan.Day
	if _, err := workshop.ResolveIdentity(c, target, p.Identity); err != nil {
		b.refuse(i, ReceiptInvalidDetails)
	}
}

func (b *receiptBooking) checkWork(i int, p *ReceiptPosition) {
	day := b.plan.Day
	if p.Day != "" {
		day = p.Day
	}
	at, err := b.d.statedTime(day)
	if err != nil {
		b.refuse(i, ReceiptWorkDay)
		return
	}
	work := receiptWork{}
	for _, id := range p.TaskIDs {
		task, ok := b.d.task(id)
		if !ok || b.d.s.projection.Holder(task.Target) != p.Target {
			b.refuse(i, ReceiptUnknownTask)
			return
		}
		if !task.UnknownStart {
			if at, err = b.d.following(at, day, task.Start); err != nil {
				b.refuse(i, ReceiptTaskStarted)
				return
			}
		}
		work.tasks = append(work.tasks, task.ID)
	}
	work.at = at
	b.work[i] = work
}

// payerOfWork is the gear itself, or the one that the part was at. A day names no
// hour, so a part that came to a gear only later that day counts as well.
func (b *receiptBooking) payerOfWork(t workshop.Target, at time.Time) string {
	if t.Kind == workshop.GearTarget {
		return t.ID
	}
	var later workshop.Span
	zone, err := workshop.LoadZone(b.d.s.zone)
	if err != nil {
		return ""
	}
	end := timezone.DayBoundary(calendar.Day(at.In(zone)).AddDate(0, 0, 1), zone)
	for _, span := range b.d.s.projection.Timeline.Effective {
		if span.PartID != t.ID {
			continue
		}
		if span.Window().Contains(at) {
			return span.GearID
		}
		if span.Start.After(at) && span.Start.Before(end) && (later.GearID == "" || span.Start.Before(later.Start)) {
			later = span
		}
	}
	return later.GearID
}

func (b *receiptBooking) book() error {
	charges := 0
	for _, p := range b.plan.Positions {
		charges += len(p.Shares)
	}
	if b.plan.Shipping > 0 {
		charges++
	}
	b.byOperation = map[int][2]int{}
	stock := WorkshopRef{Kind: "account"}
	// The ledger checks the sum of the shares as soon as there are two.
	if err := b.cost(stock, workshop.CostChange{Receipt: &workshop.CostReceipt{ID: b.plan.DocumentID,
		Amount: workshop.ReceiptDecimal(b.plan.Total, b.plan.Currency), Currency: b.plan.Currency, Split: charges > 1}}); err != nil {
		return err
	}
	for i, p := range b.plan.Positions {
		b.entries = append(b.entries, make([]ReceiptEntry, len(p.Shares)))
		for piece, units := range p.Shares {
			if err := b.bookPiece(i, piece, p, units); err != nil {
				return err
			}
		}
	}
	if b.plan.Shipping == 0 {
		return nil
	}
	return b.charge(stock, workshop.CostPurchase, "", "", b.plan.Shipping)
}

func (b *receiptBooking) bookPiece(i, piece int, p ReceiptPosition, units int64) error {
	target, payer := WorkshopRef{Kind: p.Target.Kind, ID: p.Target.ID}, p.PayerGearID
	entry := ReceiptEntry{Kind: p.Target.Kind, ID: p.Target.ID}
	kind, service := workshop.CostPurchase, ""
	switch p.Item {
	case ReceiptNewPart, ReceiptNewGear:
		target = WorkshopRef{Kind: workshop.PartTarget, LocalRef: fmt.Sprintf("item%d_%d", i, piece)}
		if p.Item == ReceiptNewGear {
			target.Kind, payer = workshop.GearTarget, target.LocalRef
		}
		if err := b.d.add(workshopIdentityChange("create", target, b.at, 0, p.Identity)); err != nil {
			return err
		}
		entry = ReceiptEntry{Kind: target.Kind, ID: target.LocalRef}
	case ReceiptExisting:
		if p.Target.Kind == workshop.GearTarget {
			payer = p.Target.ID
		}
	case ReceiptWork:
		work := b.work[i]
		kind, service, payer = workshop.CostService, fmt.Sprintf("work%d", i), b.payerOfWork(p.Target, work.at)
		raw, err := json.Marshal(map[string]any{"service": workshop.ServiceChange{Event: &workshop.ServiceWork{TaskIDs: work.tasks, Description: p.Text}}})
		if err := b.d.add(WorkshopChange{Ref: service, Kind: "service", Target: target, At: work.at, Data: raw}, err); err != nil {
			return err
		}
		b.byOperation[len(b.d.changes)-1] = [2]int{i, piece}
		entry = ReceiptEntry{Kind: "service"}
	case ReceiptOther:
		target = WorkshopRef{Kind: "account"}
		b.byOperation[len(b.d.changes)] = [2]int{i, piece}
		entry = ReceiptEntry{Kind: "cost"}
	}
	b.entries[i][piece] = entry
	return b.charge(target, kind, payer, service, units)
}

// charge books a share on the day of the receipt. Without a payer it is stock.
func (b *receiptBooking) charge(target WorkshopRef, kind workshop.CostKind, payer, service string, units int64) error {
	return b.cost(target, workshop.CostChange{Posting: &workshop.CostEntry{Kind: kind, State: workshop.CostBooked, PayerGearID: payer, Storage: payer == "",
		Amount: workshop.ReceiptDecimal(units, b.plan.Currency), Currency: b.plan.Currency, ServiceID: service, ReceiptIDs: []string{b.plan.DocumentID}}})
}

func (b *receiptBooking) cost(target WorkshopRef, change workshop.CostChange) error {
	raw, err := json.Marshal(map[string]any{"cost": change})
	return b.d.add(WorkshopChange{Kind: "cost", Target: target, At: b.at, Data: raw}, err)
}
