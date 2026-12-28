package database

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type WorkshopItem struct {
	// metadata is the identity as recorded. The fields below repeat what the
	// views show, with the resolved type.
	metadata workshop.IdentityInput
	// proposedGear is the gear an unconfirmed part proposal names.
	proposedGear      string
	PresetGearTypeKey string          `json:"presetGearTypeKey,omitempty"`
	Target            workshop.Target `json:"target"`
	Number            int64           `json:"number,omitempty"`
	Name              string          `json:"name"`
	TypeKey           string          `json:"typeKey"`
	Scope             string          `json:"scope,omitempty"`
	Review            string          `json:"review"`
	Brand             string          `json:"brand,omitempty"`
	Model             string          `json:"model,omitempty"`
	Attributes        map[string]any  `json:"attributes,omitempty"`
}

type workshopSnapshot struct {
	merge         *workshop.Merge
	mergeSource   workshop.Target
	conversions   []workshop.Conversion
	seeds         map[string]string
	registrations []workshop.Identity
	proposals     []WorkshopProposal
	decisions     []assignmentDecision
	base          gear.GearSchema
	catalog       gear.AccountCatalog
	anchorIssues  []WorkshopIssue
	owner         string
	revision      string
	zone          string
	takeover      *time.Time
	items         []WorkshopItem
	byTarget      map[workshop.Target]WorkshopItem
	photos        map[workshop.Target]string
	// Receipts the bookings refer to that no longer exist; loaded for the
	// cost views only.
	deletedReceipts map[string]bool
	receiptTitles   map[string]string
	assignments     []workshop.Assignment
	history         []workshop.Operation
	projection      workshop.Projection
}

func (s *workshopSnapshot) resolve(kind, id string) (string, error) {
	if kind == "account" && (id == "" || id == s.owner) {
		return s.owner, nil
	}
	if item, exists := s.byTarget[workshop.Target{Kind: kind, ID: id}]; !exists || !workshop.Confirmed(item.Review) {
		return "", ErrWorkshopTarget
	}
	return id, nil
}

func loadWorkshopSnapshot(ctx context.Context, q Querier, userID string) (*workshopSnapshot, error) {
	s, err := loadWorkshopEvidence(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	if s.proposals, err = loadAssignmentProposals(ctx, q, userID, s.projection); err != nil {
		return nil, err
	}
	s.anchorIssues, err = s.checkAnchors(ctx, q, s.projection, nil)
	return s, err
}

// Read-only maintenance consumers need the confirmed history and usage,
// without assignment review queues or pending activity anchor checks.
func loadWorkshopEvidence(ctx context.Context, q Querier, userID string) (*workshopSnapshot, error) {
	s := &workshopSnapshot{owner: userID, byTarget: map[workshop.Target]WorkshopItem{}}
	err := q.QueryRow(ctx, `SELECT revision::text,zone,taken_over_at FROM workshop_accounts WHERE user_id=$1`, userID).Scan(&s.revision, &s.zone, &s.takeover)
	if err == pgx.ErrNoRows {
		s.revision, s.zone = "0", "UTC"
	} else if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT 'gear' kind,id,0::bigint,review_status,name,'',`+recordedGearIdentitySQL+`
 FROM gear WHERE user_id=$1 UNION ALL
 SELECT 'part',id,part_number,review_status,name,
 CASE WHEN review_status='pending_review' THEN coalesce(gear_id::text,'') ELSE '' END,`+recordedPartIdentitySQL+`
 FROM gear_components WHERE user_id=$1 ORDER BY kind,name,id`, userID)
	if err != nil {
		return nil, fmt.Errorf("read inventory: %w", err)
	}
	s.items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkshopItem, error) {
		var item WorkshopItem
		err := row.Scan(&item.Target.Kind, &item.Target.ID, &item.Number, &item.Review, &item.Name, &item.proposedGear, &item.metadata)
		in := item.metadata
		item.TypeKey, item.Scope, item.Brand, item.Model = in.TypeKey, in.Scope, in.Brand, in.Model
		item.Attributes, item.PresetGearTypeKey = in.Attributes, in.PresetGearTypeKey
		s.byTarget[item.Target] = item
		return item, err
	})
	if err != nil {
		return nil, err
	}
	if s.assignments, err = loadWorkshopAssignments(ctx, q, userID, nil); err != nil {
		return nil, err
	}
	slices.SortFunc(s.assignments, func(a, b workshop.Assignment) int { return cmp.Compare(a.AssignmentID, b.AssignmentID) })
	if s.history, err = loadWorkshopOperations(ctx, q, userID); err != nil {
		return nil, err
	}
	if s.projection, err = workshop.Replay(s.history); err != nil {
		return nil, err
	}
	if s.base, err = baseGearSchema(ctx, q, userID); err != nil {
		return nil, err
	}
	if s.catalog, err = resolveGearCatalog(s.base, s.projection.Catalog); err != nil {
		return nil, err
	}
	s.resolvePartTypes()
	return s, nil
}

// resolvePartTypes replaces recorded short keys and names of part types by
// their catalog keys. An unresolved type and a part proposed for a gear keep
// their original text for review.
func (s *workshopSnapshot) resolvePartTypes() {
	types := s.catalog.ComponentTypeResolver()
	for i := range s.items {
		if item := &s.items[i]; item.Target.Kind == workshop.PartTarget && item.proposedGear == "" {
			item.TypeKey = types.ResolveOrKeep(item.TypeKey)
			s.byTarget[item.Target] = *item
		}
	}
}

type workshopUsage struct {
	uses      []workshop.Use
	index     workshop.UsageIndex
	conflicts []workshop.AssignmentConflict
}

func (s *workshopSnapshot) usage(p workshop.Projection) (workshopUsage, error) {
	return s.usageOf(p, s.assignments)
}

// usageOf resolves a selection of the assignments, such as a single role.
// Select before resolving: a session's legs replace its parent only among
// the rows that count.
func (s *workshopSnapshot) usageOf(p workshop.Projection, rows []workshop.Assignment) (workshopUsage, error) {
	if len(p.Redirects) > 0 {
		rows = slices.DeleteFunc(slices.Clone(rows), func(a workshop.Assignment) bool { return p.Redirects[a.GearID] != "" })
	}
	assignments, conflicts := p.Lifecycle.CheckAssignments(rows)
	uses, err := workshop.ResolveUsage(assignments, p.Timeline.Effective)
	if err != nil {
		return workshopUsage{}, err
	}
	zone, err := workshop.LoadZone(cmp.Or(p.Zone, s.zone))
	if err != nil {
		return workshopUsage{}, err
	}
	return workshopUsage{uses: uses, index: workshop.NewUsageIndex(uses, zone).WithOpeningGaps(p), conflicts: conflicts}, nil
}

func (u workshopUsage) lifetime(p workshop.Projection, target workshop.Target) (map[workshop.Metric]workshop.Counter, error) {
	return u.index.Counters(workshop.CounterQuery{Target: target, Mode: workshop.Lifetime, Openings: p.Openings[target]})
}
