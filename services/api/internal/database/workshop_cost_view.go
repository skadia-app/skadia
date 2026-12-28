package database

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type WorkshopCostView struct {
	workshop.CostReport
	Receipts          []WorkshopCostReceipt        `json:"receipts"`
	Operations        map[string]string            `json:"operations"`
	ReceiptOperations map[string]string            `json:"receiptOperations"`
	Periods           []workshop.PeriodComparison  `json:"periods,omitempty"`
	Lifetimes         *workshop.LifetimeComparison `json:"lifetimes,omitempty"`
	// Names of the equipment and parts the bookings refer to, by ID. They can
	// be stored or mounted elsewhere and thus missing from the view's items.
	Names map[string]string `json:"names,omitempty"`
	// LegacyServices lists the service entries of the bookings that the
	// takeover imported. A correction has to refer to them as such.
	LegacyServices []string `json:"legacyServices,omitempty"`
	// Anchors names the activity boundary a booking was recorded at, by posting ID.
	Anchors map[string]WorkshopCostAnchor `json:"anchors,omitempty"`
}

// WorkshopCostAnchor is the activity boundary a booking was recorded at.
// Drifted marks one whose activity has been moved since, so that the boundary
// no longer is the instant of the booking.
type WorkshopCostAnchor struct {
	workshop.ActivityAnchor
	Drifted bool `json:"drifted,omitempty"`
}

// WorkshopCostReceipt is a receipt the bookings refer to. Deleted marks one
// that no longer exists (deleted, or missing from a restored archive); its
// bookings keep their amounts.
type WorkshopCostReceipt struct {
	workshop.CostReceipt
	Deleted bool `json:"deleted,omitempty"`
	// Title names the receipt: its document title, else its file name.
	Title string `json:"title,omitempty"`
}

func (s *workshopSnapshot) costView(q WorkshopQuery, v WorkshopView, u workshopUsage, ledger workshop.CostLedger) (*WorkshopCostView, error) {
	selection := workshop.CostQuery{Start: v.Range.Start, End: v.Range.End}
	switch {
	case q.Part != "":
		selection.Target = workshopPart(q.Part)
	case q.Gear != "":
		selection.Target = workshopGear(q.Gear)
		for _, span := range s.projection.Timeline.Effective {
			if span.GearID != q.Gear || q.Position != "" && span.Position != q.Position {
				continue
			}
			window := span.Window()
			matches := v.Range.Overlaps(span.Window())
			switch q.Mount {
			case "current":
				matches = window.Contains(v.Now)
			case "asOf":
				matches = window.Contains(v.AsOf)
			case "former":
				matches = matches && s.projection.Lifecycle.At(workshopPart(span.PartID), v.Now).GearID != q.Gear
			}
			if matches {
				selection.RelatedParts = append(selection.RelatedParts, span.PartID)
			}
		}
	}
	selection.Openings = s.projection.Openings[selection.Target]
	report, err := ledger.Costs(selection, u.index)
	if err != nil {
		return nil, err
	}
	out := &WorkshopCostView{CostReport: report, Operations: ledger.Operations, ReceiptOperations: ledger.ReceiptOperations}
	postings := slices.Concat(report.Postings, report.Undated, report.RelatedPurchases)
	out.Anchors = s.costAnchors(ledger.Operations)
	out.Names = s.costNames(postings)
	out.LegacyServices = s.legacyServices(postings)
	for _, r := range ledger.Receipts() {
		out.Receipts = append(out.Receipts, WorkshopCostReceipt{CostReceipt: r, Deleted: s.deletedReceipts[r.ID], Title: s.receiptTitles[r.ID]})
	}
	if out.Receipts == nil {
		out.Receipts = []WorkshopCostReceipt{}
	}
	if v.SecondRange != nil && !v.Range.Start.IsZero() && selection.Target.ID != "" {
		loc, err := workshop.LoadZone(v.Zone)
		if err != nil {
			return nil, err
		}
		periods, err := ledger.ComparePeriods(q.periodCounters(selection.Target, selection.Openings), workshop.CostPeriod{From: q.From, Through: q.Through},
			workshop.CostPeriod{From: q.SecondFrom, Through: q.SecondThrough}, loc, u.index)
		if err != nil {
			return nil, err
		}
		out.Periods = periods[:]
	}
	if q.View == "compare" {
		rows, err := ledger.CompareLifetimes(s.costLifetimes(q, v), v.AsOf, s.projection.Timeline, u.index)
		if err != nil {
			return nil, err
		}
		out.Lifetimes = &rows
		// The compared parts and their equipment can be missing from the items of the view.
		for _, row := range rows.Rows {
			s.addCostNames(out.Names, workshopPart(row.PartID))
			for _, span := range row.Positions {
				s.addCostNames(out.Names, workshopGear(span.GearID))
			}
		}
	}
	return out, nil
}

// costAnchors finds the activity boundaries of the bookings by the operations that recorded them.
func (s *workshopSnapshot) costAnchors(operations map[string]string) map[string]WorkshopCostAnchor {
	recorded := make(map[string]WorkshopCostAnchor, len(s.projection.Anchors))
	for _, a := range s.projection.Anchors {
		drifted := slices.ContainsFunc(s.anchorIssues, func(issue WorkshopIssue) bool { return issue.Parameters["operationId"] == a.OperationID })
		recorded[a.OperationID] = WorkshopCostAnchor{ActivityAnchor: a.ActivityAnchor, Drifted: drifted}
	}
	anchors := map[string]WorkshopCostAnchor{}
	for posting, operation := range operations {
		if anchor, ok := recorded[operation]; ok {
			anchors[posting] = anchor
		}
	}
	return anchors
}

// costNames names what the postings were spent on and what they count towards.
func (s *workshopSnapshot) costNames(postings []workshop.CostPosting) map[string]string {
	names := map[string]string{}
	for _, p := range postings {
		s.addCostNames(names, p.Target, workshopGear(p.PayerGearID))
	}
	return names
}

func (s *workshopSnapshot) legacyServices(postings []workshop.CostPosting) []string {
	referred := map[string]bool{}
	for _, p := range postings {
		referred[p.ServiceID] = p.ServiceID != ""
	}
	var ids []string
	for _, e := range s.projection.Services.Events {
		if e.Legacy && referred[e.ID] {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

func (s *workshopSnapshot) addCostNames(names map[string]string, targets ...workshop.Target) {
	for _, t := range targets {
		if name := s.byTarget[t].Name; name != "" {
			names[t.ID] = name
		}
	}
}

// Use the lifecycle at the selected instant, so a later reactivation opens
// the lifetime again. Only a documented new start proves complete history.
func (s *workshopSnapshot) costLifetimes(q WorkshopQuery, v WorkshopView) []workshop.LifetimePart {
	// The parts of one basic type compare with each other: a front tire with a rear one.
	types := s.catalog.WorkshopCatalog().ComponentTypes
	family := func(typeKey string) string {
		if path := catalog.Lineage(types, typeKey); len(path) != 0 {
			return path[len(path)-1]
		}
		return typeKey
	}
	compared := family(s.byTarget[workshopPart(q.Part)].TypeKey)
	selected := map[string]bool{}
	for _, span := range s.projection.Timeline.Effective {
		if (q.Gear == "" || q.Gear == span.GearID) && (q.Position == "" || q.Position == span.Position) && !span.Start.After(v.AsOf) {
			selected[span.PartID] = true
		}
	}
	started := map[workshop.Target]bool{}
	last := map[workshop.Target]workshop.StatusChange{}
	for _, c := range s.projection.Statuses {
		if c.Target.Kind != workshop.PartTarget || c.At.After(v.AsOf) {
			continue
		}
		started[c.Target] = started[c.Target] || c.State == workshop.StatusNew
		prior := last[c.Target]
		if prior.At.Before(c.At) || prior.At.Equal(c.At) && prior.Order < c.Order {
			last[c.Target] = c
		}
	}
	reasons := map[workshop.Target]string{}
	for _, op := range s.projection.Operations {
		if op.Kind == "status" && op.At.Equal(last[op.Target].At) && op.Order == last[op.Target].Order {
			if e, err := workshop.DecodeEffects(op); err == nil {
				reasons[op.Target] = e.Reason
			}
		}
	}
	var rows []workshop.LifetimePart
	for _, item := range s.items {
		t := item.Target
		if t.Kind != workshop.PartTarget || item.TypeKey == "" || compared != "" && compared != family(item.TypeKey) ||
			(q.Gear != "" || q.Position != "") && !selected[t.ID] || !workshop.Confirmed(item.Review) {
			continue
		}
		row := workshop.LifetimePart{PartID: t.ID, TypeID: item.TypeKey, TypePath: catalog.Lineage(types, item.TypeKey), HistoryComplete: started[t], Openings: s.projection.Openings[t]}
		switch s.projection.Lifecycle.At(t, v.AsOf).State {
		case workshop.StatusMounted:
			row.Status = workshop.LifetimeActive
		case workshop.StatusNew, workshop.StatusStored:
			row.Status = workshop.LifetimeStored
		case workshop.StatusRetired, workshop.StatusConsumed:
			row.Status = workshop.LifetimeStatus(last[t].State)
			row.End, row.RemovalReason = last[t].At, reasons[t]
		default:
			row.Status = workshop.LifetimeUnknown
		}
		rows = append(rows, row)
	}
	return rows
}
