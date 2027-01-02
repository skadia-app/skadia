package database

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopRead selects one collection from the confirmed inventory. Holder
// is the direct attachment, independent of the effective gear.
type WorkshopRead struct {
	Collection              string
	Gear, Part, Holder      workshop.Target
	Search, TypeKey, Status string
	From, Through           string
	// Day is the day of an installation, today if empty.
	Day           string
	Offset, Limit int
}

type WorkshopPage struct {
	Revision, Zone  string
	Now             time.Time
	Targets         map[string]workshop.Target
	Total, Pending  int
	Parts           []WorkshopRow
	Mounts          []WorkshopInterval
	Costs           workshop.CostReport
	DeletedReceipts map[string]bool
	Labels          map[workshop.Target]WorkshopLabel
	// Places are judged from Day until today. NotMountable says why the part
	// cannot be installed anywhere at the moment.
	Places       []WorkshopPlace
	Day          string
	NotMountable WorkshopMountReason
}

type WorkshopLabel struct {
	Name, TypeKey string
}

func (x *workshopSelection) addLabel(page *WorkshopPage, target workshop.Target) {
	if item, ok := x.byTarget[target]; ok && workshop.Confirmed(item.Review) {
		if page.Labels == nil {
			page.Labels = make(map[workshop.Target]WorkshopLabel)
		}
		page.Labels[target] = WorkshopLabel{item.Name, item.TypeKey}
	}
}

// ReadWorkshop returns nil for accounts still using the original editor.
// Resolve, count, measure and check receipt existence in the same snapshot.
func ReadWorkshop(ctx context.Context, pool *pgxpool.Pool, owner string, q WorkshopRead) (*WorkshopPage, error) {
	var page *WorkshopPage
	err := withMaintenanceReader(ctx, pool, owner, func(tx pgx.Tx) error {
		s, err := takenOverEvidence(ctx, tx, owner)
		if err != nil || s == nil {
			return err
		}
		page = &WorkshopPage{Revision: s.revision, Zone: s.zone, Now: time.Now().UTC(), Targets: map[string]workshop.Target{}}
		for key, t := range map[string]workshop.Target{"gear": q.Gear, "part": q.Part, "holder": q.Holder} {
			if t.ID == "" {
				continue
			}
			current := s.projection.Holder(t)
			if _, err := s.resolve(current.Kind, current.ID); err != nil {
				return err
			}
			page.Targets[key] = current
		}
		v := &WorkshopView{Now: page.Now, Zone: s.zone}
		if err := v.dates(WorkshopQuery{From: q.From, Through: q.Through}); err != nil {
			return err
		}
		usage, err := s.usage(s.projection)
		if err != nil {
			return err
		}
		x := s.selection(usage, v)
		target := cmp.Or(page.Targets["part"], page.Targets["gear"])
		switch q.Collection {
		case "parts":
			return x.readParts(q, page)
		case "mounts":
			return x.readMounts(q, target, page)
		case "costs":
			return x.readCosts(ctx, tx, q, target, page)
		case "places":
			return x.readPlaces(ctx, tx, q, page)
		default:
			return invalidWorkshop(WorkshopInvalidQuery, nil)
		}
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func (p *WorkshopPage) include(q WorkshopRead) bool {
	p.Total++
	return p.Total > q.Offset && p.Total-q.Offset <= q.Limit
}

func (x *workshopSelection) readParts(q WorkshopRead, page *WorkshopPage) error {
	x.indexMounts()
	x.q.View = "inventory"
	search := strings.ToLower(strings.TrimSpace(q.Search))
	x.indexTypeMatches(search)
	// The snapshot orders by kind, name and ID, including ties on name.
	for _, item := range x.items {
		if item.Review == workshop.ReviewPending {
			page.Pending++
		}
		if item.Target.Kind != workshop.PartTarget || !workshop.Confirmed(item.Review) ||
			q.TypeKey != "" && item.TypeKey != q.TypeKey || !x.matchesIdentity(item, search) {
			continue
		}
		at := x.location(item.Target, page.Now)
		if !page.matchesPlace(item.Target, at) || !workshopStatusMatches(q.Status, at) || !page.include(q) {
			continue
		}
		row := WorkshopRow{WorkshopItem: item, Today: at}
		if err := x.totals(&row); err != nil {
			return err
		}
		page.Parts = append(page.Parts, row)
	}
	return nil
}

// Holder distinguishes an assembly in storage from a loose part.
func (at WorkshopLocation) Holder() workshop.Target {
	if at.ParentID != "" {
		return workshopPart(at.ParentID)
	}
	if at.GearID != "" {
		return workshopGear(at.GearID)
	}
	return workshop.Target{}
}

func (p *WorkshopPage) matchesPlace(part workshop.Target, at WorkshopLocation) bool {
	if holder, ok := p.Targets["holder"]; ok && holder != at.Holder() {
		return false
	}
	if t, ok := p.Targets["part"]; ok && part != t {
		return false
	}
	// A converted gear ID selects the part itself. Keep both filters if
	// the caller also specified a part, even when they disagree.
	gear, ok := p.Targets["gear"]
	return !ok || gear == part || gear == workshopGear(at.GearID)
}

func (x *workshopSelection) readMounts(q WorkshopRead, target workshop.Target, page *WorkshopPage) error {
	x.effective = effectiveByPart(x.projection)
	// Effective spans are ordered by start and part. Unlike the inventory's
	// mounting date, they retain each change in the documented position.
	for _, s := range slices.Backward(x.projection.Timeline.Effective) {
		if target != workshopGear(s.GearID) && target != workshopPart(s.PartID) || !x.v.Range.Overlaps(s.Window()) || !page.include(q) {
			continue
		}
		bar, err := x.interval(WorkshopMount{Span: s})
		if err != nil {
			return err
		}
		x.addLabel(page, workshopPart(s.PartID))
		x.addLabel(page, workshopGear(s.GearID))
		page.Mounts = append(page.Mounts, bar)
	}
	return nil
}

func (x *workshopSelection) readCosts(ctx context.Context, tx pgx.Tx, q WorkshopRead, target workshop.Target, page *WorkshopPage) error {
	report, err := x.projection.Costs.Costs(workshop.CostQuery{
		Target: target, Openings: x.projection.Openings[target], Start: x.v.Range.Start, End: x.v.Range.End,
	}, x.usage.index)
	if err != nil {
		return err
	}
	// Undated charges follow dated ones. On a bounded report the ledger
	// separates them for review and leaves them out of totals.
	postings := append(report.Postings, report.Undated...)
	slices.SortFunc(postings, func(a, b workshop.CostPosting) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.ID, b.ID))
	})
	page.Total = len(postings)
	start := min(q.Offset, len(postings))
	report.Postings = postings[start : start+min(q.Limit, len(postings)-start)]
	report.Undated = nil
	page.Costs = report
	var ids []string
	for _, p := range report.Postings {
		x.addLabel(page, p.Target)
		ids = append(ids, p.ReceiptIDs...)
	}
	slices.Sort(ids)
	page.DeletedReceipts, _, err = receiptDocuments(ctx, tx, x.owner, slices.Compact(ids), false)
	return err
}
