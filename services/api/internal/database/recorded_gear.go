package database

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// RecordedGear is the gear a source names for one activity.
type RecordedGear struct {
	// Items is the gear the activity was recorded with, in source order.
	Items []string
	// Candidates is gear the source leaves open: one of several items a name
	// stands for, or gear that also fits another part of the recording. Only an
	// account kept in the workshop can be asked about it.
	Candidates []string
	// WithLegs marks a recording whose first import is still running. What the
	// source names for the recording then stands next to what it names for a
	// leg. Otherwise gear of a leg can stand for gear of the recording.
	WithLegs bool
}

// recordedGearStep is the point of an import at which recorded gear is settled.
type recordedGearStep int

const (
	// linkRecordedGear assigns the items whose use is certain and proposes
	// those of unknown status.
	linkRecordedGear recordedGearStep = iota
	// offerOpenGear proposes the candidates once the items and the rules had
	// their turn.
	offerOpenGear
	// offerAllGear proposes everything for a known activity that the import
	// leaves as it is.
	offerAllGear
)

// recordedItem is recorded gear of the account with its state at the activity.
type recordedItem struct {
	gearpkg.PrimaryCandidate
	candidate bool
	removed   bool   // the user took it off the activity or its recording
	assigned  bool   // the activity has it, in any role
	elsewhere bool   // the recording or a leg of the activity has it, or gear it stands for
	proposed  bool   // a proposal waits for a decision
	state     string // recorded status at the start of the activity
}

func (i recordedItem) inactive() bool {
	return !i.assigned && i.state != workshop.StatusActive && i.state != workshop.StatusUnknown
}

// gone reports that the item takes no role at the activity any more.
func (i recordedItem) gone() bool { return i.elsewhere || i.unusable() }

// unusable reports that a comparable item can take the item's place. Gear that
// the recording or a leg already has keeps its place.
func (i recordedItem) unusable() bool { return !i.elsewhere && (i.removed || i.inactive()) }

// waits reports that only the account can decide on the item.
func (i recordedItem) waits() bool {
	return !i.assigned && (i.proposed || i.state == workshop.StatusUnknown)
}

type plannedGear struct{ gearID, role string }

// recordedGearPlan is what becomes of recorded gear. A best match that is
// linked may still find a protected primary gear; it is then listed next to it.
type recordedGearPlan struct {
	primary   string // the item to link as primary gear, "" for none
	secondary []plannedGear
	proposals []plannedGear
	inactive  bool
}

// planRecordedGear decides on every item by one rule: gear the activity or its
// recording already has, and gear the user removed, stays as it is. The best
// match for the sport becomes the primary gear and the others take the role
// their type has next to it. An item known to be in use is linked, one of
// unknown status is proposed with its role, and one that was stored or retired
// is only reported.
//
// Gear the recording or a leg already has is left out only after the roles are
// chosen: skis keep their role next to a bike that the recording has.
//
// If the best match cannot be used, only a comparable item takes its place, so
// neither a helmet nor skis become the primary gear of a ride without its bike.
// If it waits for a decision, no other item takes the primary role meanwhile.
// Candidates that can stand in for each other are all proposed as primary gear,
// because the account has to choose between them.
func planRecordedGear(items []recordedItem, hasPrimary bool, step recordedGearStep, sportType, subType string, modifiers sport.ModifierValues) recordedGearPlan {
	var plan recordedGearPlan
	selectBest := func(from []recordedItem) *recordedItem {
		if len(from) == 0 {
			return nil
		}
		fits := make([]gearpkg.PrimaryCandidate, len(from))
		for i, item := range from {
			fits[i] = item.PrimaryCandidate
		}
		return &from[gearpkg.SelectPrimary(fits, sportType, subType, modifiers)]
	}
	best := selectBest(items)
	if best != nil && best.unusable() {
		best = selectBest(slices.DeleteFunc(slices.Clone(items), func(item recordedItem) bool {
			return item.unusable() || !comparablePrimaryGear(best.Type, item.Type)
		}))
	}
	isPrimary := func(item recordedItem) bool {
		return best != nil && (item.ID == best.ID || item.candidate && best.candidate && comparablePrimaryGear(best.Type, item.Type))
	}
	for _, item := range items {
		if step == offerOpenGear && !item.candidate {
			continue
		}
		plan.inactive = plan.inactive || item.inactive() && !item.removed && !item.elsewhere
		if item.gone() {
			continue
		}
		role := secondaryActivityGearRole(item.Type)
		if isPrimary(item) {
			role = "primary"
		}
		if step != linkRecordedGear || item.waits() {
			if item.assigned || item.proposed {
				continue
			}
			if role == "primary" && hasPrimary {
				// The only item the source names does not compete with the
				// gear the activity has meanwhile.
				if step != linkRecordedGear || len(items) == 1 {
					continue
				}
				role = secondaryActivityGearRole(item.Type)
			}
			plan.proposals = append(plan.proposals, plannedGear{item.ID, role})
			continue
		}
		if role == "primary" {
			plan.primary = item.ID
			if len(items) == 1 {
				continue
			}
		}
		plan.secondary = append(plan.secondary, plannedGear{item.ID, secondaryActivityGearRole(item.Type)})
	}
	return plan
}

// notMergedSQL is the condition that neither activity is a hidden source of the
// other. The sources of a merged activity are linked like legs, but count no use.
func notMergedSQL(a, b string) string {
	return `NOT EXISTS (SELECT FROM activity_fusion_memberships fm WHERE fm.user_id=` + a + `.user_id
   AND (fm.source_id,fm.merged_id) IN ((` + a + `.id,` + b + `.id),(` + b + `.id,` + a + `.id)))`
}

// gearUsedElsewhereSQL is the condition that the recording the activity
// belongs to, or one of its legs, has the gear. Its use then already counts.
func gearUsedElsewhereSQL(activity, gearID string) string {
	return `EXISTS (SELECT FROM activity_gear_assignments used JOIN activities part ON part.id=used.activity_id AND part.user_id=used.user_id
  WHERE used.user_id=` + activity + `.user_id AND used.gear_id=` + gearID + `
  AND (part.id=` + activity + `.parent_id OR part.parent_id=` + activity + `.id) AND ` + notMergedSQL("part", activity) + `)`
}

// usedGear is the gear of one type that a recording or its legs have.
type usedGear struct {
	Type   string
	Chosen bool // by the user
}

// standsFor reports whether the gear already counts for what a source names as
// an item of the given type. A ride has one bike, so any bike of a recording
// covers its legs and the other way round; comparablePrimaryGear decides.
// Every leg can have its own shoes or helmet, unless the user chose an item of
// the very same type.
func (u usedGear) standsFor(gearType string) bool {
	if defaultActivityGearRole(gearType) != "primary" {
		return u.Chosen && u.Type == gearType
	}
	return comparablePrimaryGear(u.Type, gearType)
}

// usedGearOf reads the gear of the recording that the activity is a leg of and,
// on request, that of its own legs.
func usedGearOf(ctx context.Context, tx pgx.Tx, userID, activityID string, legs bool) ([]usedGear, error) {
	rows, err := tx.Query(ctx, `SELECT g.type, bool_or(s.source='user') FROM activities a
		  JOIN activities part ON part.user_id=a.user_id AND (part.id=a.parent_id OR $3 AND part.parent_id=a.id) AND `+notMergedSQL("part", "a")+`
		  JOIN activity_gear_assignments s ON s.user_id=part.user_id AND s.activity_id=part.id
		  JOIN gear g ON g.user_id=s.user_id AND g.id=s.gear_id
		 WHERE a.user_id=$1 AND a.id=$2 GROUP BY g.type`, userID, activityID, legs)
	if err != nil {
		return nil, fmt.Errorf("load gear of the recording: %w", err)
	}
	used, err := pgx.CollectRows(rows, pgx.RowToStructByPos[usedGear])
	if err != nil {
		return nil, fmt.Errorf("load gear of the recording: %w", err)
	}
	return used, nil
}

// settleRecordedGearTx is the only way recorded gear reaches an activity.
// Callers hold the workshop and activity locks and, to link, the gear locks, so
// items deleted since the import read them drop out before the best match is
// chosen. It uses the stored sport: that of the file or service, or the one the user set.
// Existing assignments are reused, so usage counts each item once.
func settleRecordedGearTx(ctx context.Context, tx pgx.Tx, userID, activityID string, gear RecordedGear, step recordedGearStep) (outcome model.GearOutcome, err error) {
	if len(gear.Items)+len(gear.Candidates) == 0 {
		return outcome, nil
	}
	lifecycle, err := assignmentLifecycle(ctx, tx, userID)
	if err != nil || (lifecycle == nil && step != linkRecordedGear) {
		return outcome, err
	}
	activity, err := loadRecordedActivity(ctx, tx, userID, activityID)
	if err != nil {
		return outcome, err
	}
	if step == offerAllGear && activity.hasPrimary {
		return outcome, nil
	}
	items, err := loadRecordedItems(ctx, tx, userID, activityID, gear, lifecycle, activity.started)
	if err != nil {
		return outcome, err
	}
	plan := planRecordedGear(items, activity.hasPrimary, step, activity.sportType, activity.subType, activity.modifiers)
	if step != offerOpenGear {
		outcome.Missing = slices.ContainsFunc(gear.Items, func(id string) bool {
			return !slices.ContainsFunc(items, func(item recordedItem) bool { return item.ID == id })
		})
	}
	err = applyRecordedGearTx(ctx, tx, userID, activityID, activity.started, "import", nil, plan, &outcome)
	return outcome, err
}

// recordedActivity is what the choice of gear depends on.
type recordedActivity struct {
	sportType, subType string
	modifiers          sport.ModifierValues
	started            time.Time
	hasPrimary         bool
}

func loadRecordedActivity(ctx context.Context, tx pgx.Tx, userID, activityID string) (a recordedActivity, err error) {
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(sport_type,''), COALESCE(sub_type,''), COALESCE(is_electric,false),
		       COALESCE(is_indoor,false), COALESCE(is_virtual,false), started_at,
		       EXISTS (SELECT FROM activity_gear_assignments WHERE user_id=$2 AND activity_id=$1 AND role_key='primary')
		  FROM activities WHERE id=$1 AND user_id=$2`, activityID, userID).
		Scan(&a.sportType, &a.subType, &a.modifiers.IsElectric, &a.modifiers.IsIndoor, &a.modifiers.IsVirtual, &a.started, &a.hasPrimary)
	if err != nil {
		return a, fmt.Errorf("load activity for recorded gear: %w", err)
	}
	return a, nil
}

// applyRecordedGearTx links and proposes the planned gear. A proposal that is
// carried over keeps what made it, by gear in proposedBy.
func applyRecordedGearTx(ctx context.Context, tx pgx.Tx, userID, activityID string, started time.Time, source string, proposedBy map[string]string, plan recordedGearPlan, outcome *model.GearOutcome) (err error) {
	outcome.Inactive = plan.inactive
	if outcome.Linked, err = linkPlannedGearTx(ctx, tx, userID, activityID, source, plan); err != nil {
		return err
	}
	for _, p := range plan.proposals {
		tag, err := tx.Exec(ctx, `INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source,role_key)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, userID, activityID, p.gearID, started, cmp.Or(proposedBy[p.gearID], source), p.role)
		if err != nil {
			return fmt.Errorf("propose recorded gear: %w", err)
		}
		outcome.Proposed = outcome.Proposed || tag.RowsAffected() > 0
	}
	return nil
}

// inheritableProposalSQL is the condition that a proposal r for one of the
// activities $2 moves on with them. What the user took off one of them does not.
var inheritableProposalSQL = undecidedProposalSQL + `
 AND NOT EXISTS (SELECT FROM activity_gear_removals t WHERE t.gear_id=r.gear_id AND t.activity_id=ANY($2::uuid[]))`

// PrimaryGearProposedTx reports whether activityID, one of the sources of a
// merge, has primary gear that waits for a decision.
func PrimaryGearProposedTx(ctx context.Context, q Querier, activityID string, sourceIDs []string) (waits bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT FROM workshop_assignment_reviews r JOIN activities a ON a.id=r.activity_id AND a.user_id=r.user_id
		 WHERE r.activity_id=$1 AND r.role_key='primary' AND `+inheritableProposalSQL+`)`, activityID, sourceIDs).Scan(&waits)
	if err != nil {
		return false, fmt.Errorf("check primary gear proposals: %w", err)
	}
	return waits, nil
}

// loadRecordedItems reads the still existing gear in source order. An account
// kept in the workshop has no history for gear it has not confirmed. Without
// the workshop there is no recorded status that speaks against an item. Only
// here is decided what gear of the recording or its legs stands for; callers
// hold the workshop lock, so it cannot change until tx ends.
func loadRecordedItems(ctx context.Context, tx pgx.Tx, userID, activityID string, gear RecordedGear, lifecycle *workshop.Lifecycle, started time.Time) ([]recordedItem, error) {
	known := workshop.NotConvertedSQL
	if lifecycle != nil {
		known = workshop.ConfirmedSQL
	}
	rows, err := tx.Query(ctx, `SELECT g.id::text, g.type, g.applicable_sport_predicates, g.modifiers, NOT g.id=ANY($3::uuid[]),
		       EXISTS (SELECT FROM activity_gear_removals r WHERE r.gear_id=g.id AND r.activity_id IN (a.id,a.parent_id)),
		       EXISTS (SELECT FROM activity_gear_assignments s WHERE s.user_id=a.user_id AND s.activity_id=a.id AND s.gear_id=g.id),
		       `+gearUsedElsewhereSQL("a", "g.id")+`,
		       EXISTS (SELECT FROM workshop_assignment_reviews p WHERE p.user_id=a.user_id AND p.activity_id=a.id AND p.gear_id=g.id)
		  FROM activities a JOIN gear g ON g.user_id=a.user_id AND g.id=ANY($3::uuid[] || $4::uuid[]) AND g.`+known+`
		 WHERE a.user_id=$1 AND a.id=$2
		 ORDER BY array_position($3::uuid[] || $4::uuid[], g.id)`, userID, activityID, notNil(gear.Items), notNil(gear.Candidates))
	if err != nil {
		return nil, fmt.Errorf("load recorded gear: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordedItem, error) {
		var item recordedItem
		var stored []gearpkg.GearDefaultPredicate
		var modifiers map[string]any
		err := row.Scan(&item.ID, &item.Type, &stored, &modifiers, &item.candidate, &item.removed, &item.assigned, &item.elsewhere, &item.proposed)
		item.SportPredicates = gearpkg.EffectiveSportPredicates(stored, item.Type, modifiers)
		item.state = workshop.StatusActive
		if lifecycle != nil {
			item.state = lifecycle.AssignmentState(item.ID, started)
		}
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("load recorded gear: %w", err)
	}
	used, err := usedGearOf(ctx, tx, userID, activityID, !gear.WithLegs)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].elsewhere = items[i].elsewhere || slices.ContainsFunc(used, func(u usedGear) bool { return u.standsFor(items[i].Type) })
	}
	return items, nil
}

func notNil(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// linkPlannedGearTx links the best match first, which can displace primary gear
// that an earlier import or a rule chose, and then lists the other items. A
// best match that conflicts with recorded usage is left out.
func linkPlannedGearTx(ctx context.Context, tx pgx.Tx, userID, activityID, source string, plan recordedGearPlan) (changed bool, err error) {
	skip := ""
	if plan.primary != "" {
		if changed, err = setImportPrimaryGear(ctx, tx, userID, activityID, plan.primary, source); err != nil {
			return false, err
		}
		var hasPrimary bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM activity_gear_assignments
			WHERE user_id=$1 AND activity_id=$2 AND role_key='primary')`, userID, activityID).Scan(&hasPrimary); err != nil {
			return false, fmt.Errorf("check primary gear: %w", err)
		}
		if !hasPrimary {
			skip = plan.primary
		}
	}
	for _, p := range plan.secondary {
		if p.gearID == skip {
			continue
		}
		_, err := findGearAssignmentTx(ctx, tx, userID, activityID, p.gearID, "")
		if errors.Is(err, pgx.ErrNoRows) {
			_, err = insertGearAssignmentTx(ctx, tx, userID, activityID, p.gearID, p.role, source)
			changed = true
		}
		if err != nil {
			return false, fmt.Errorf("add recorded gear: %w", err)
		}
	}
	return changed, nil
}

// comparablePrimaryGear is the one rule for whether gear of two types competes
// for the same place at an activity, so that one item covers or replaces the
// other as primary gear. Both need the same usual role and the same family of
// types: any bike compares with a bike, but neither with skis nor with shoes.
func comparablePrimaryGear(a, b string) bool {
	return defaultActivityGearRole(a) == defaultActivityGearRole(b) && gearpkg.Schema.GearTypeRoot(a) == gearpkg.Schema.GearTypeRoot(b)
}

// BackfillActivityGear settles recorded gear for a known activity without any
// gear and refreshes usage without delivering rules. The activity is locked
// before the callback, whose own statement therefore sees assignments committed
// while waiting. Multisport recordings stay as they are; their gear is settled
// with their legs.
func (db *DB) BackfillActivityGear(ctx context.Context, userID, activityID string, gearIDs []string) (outcome model.GearOutcome, err error) {
	if len(gearIDs) == 0 {
		return outcome, nil
	}
	err = db.changeAndRefreshKnownUsage(ctx, userID, activityID, gearIDs, false, func(tx pgx.Tx) (bool, error) {
		var eligible bool
		err := tx.QueryRow(ctx, `
			SELECT sport_type IS DISTINCT FROM 'multisport'
			       AND NOT EXISTS (SELECT FROM activity_gear_assignments WHERE activity_id=a.id)
			  FROM activities a WHERE a.id=$1 AND a.user_id=$2`, activityID, userID).Scan(&eligible)
		if err != nil {
			return false, fmt.Errorf("check activity for gear backfill: %w", err)
		}
		if !eligible {
			return false, nil
		}
		// The assignment trigger clears the unavailable gear source with the
		// primary write. A failed usage refresh rolls that back as well.
		outcome, err = settleRecordedGearTx(ctx, tx, userID, activityID, RecordedGear{Items: gearIDs}, linkRecordedGear)
		return outcome.Linked, err
	})
	if err != nil {
		return model.GearOutcome{}, err
	}
	return outcome, nil
}

// OfferOpenGear proposes the candidates of an activity whose items are settled.
func (db *DB) OfferOpenGear(ctx context.Context, userID, activityID string, gear RecordedGear) (model.GearOutcome, error) {
	if len(gear.Candidates) == 0 {
		return model.GearOutcome{}, nil
	}
	return db.offerRecordedGear(ctx, userID, activityID, gear, offerOpenGear)
}

// OfferRecordedGear proposes all recorded gear of a known activity that has no
// primary gear.
func (db *DB) OfferRecordedGear(ctx context.Context, userID, activityID string, gear RecordedGear) (model.GearOutcome, error) {
	return db.offerRecordedGear(ctx, userID, activityID, gear, offerAllGear)
}

func (db *DB) offerRecordedGear(ctx context.Context, userID, activityID string, gear RecordedGear, step recordedGearStep) (outcome model.GearOutcome, err error) {
	if len(gear.Items)+len(gear.Candidates) == 0 {
		return outcome, nil
	}
	err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := lockWorkshop(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT FROM activities WHERE user_id=$1 AND id=$2 FOR UPDATE`, userID, activityID); err != nil {
			return fmt.Errorf("lock activity for recorded gear: %w", err)
		}
		outcome, err = settleRecordedGearTx(ctx, tx, userID, activityID, gear, step)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return model.GearOutcome{}, nil
	}
	return outcome, err
}
