package database

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type WorkshopProposal struct {
	ActivityID string `json:"activityId"`
	GearID     string `json:"gearId"`
	// Role is the role the gear gets when it is confirmed.
	Role          string    `json:"role"`
	Title         string    `json:"title"`
	Source        string    `json:"source"`
	ProposedStart time.Time `json:"proposedStart"`
	StartedAt     time.Time `json:"startedAt"`
	State         string    `json:"state"`
	// Reason says why the assignment was not made on its own.
	Reason string `json:"reason"`
	// Usage is what confirming adds to the gear, Parts how many mounted
	// parts count the same activity.
	Usage map[workshop.Metric]float64 `json:"usage"`
	Parts int                         `json:"parts"`
	fact  workshop.Assignment
	// gearType decides the role next to another primary gear.
	gearType string
}

// Reasons of a WorkshopProposal, the first that applies.
const (
	// ProposalAmbiguous: several pieces of gear are proposed as its primary gear.
	ProposalAmbiguous = "ambiguous"
	// ProposalTimeChanged: the activity starts at another time than when the
	// gear was proposed.
	ProposalTimeChanged = "timeChanged"
	// ProposalStatusUnknown: nothing says that the gear was in use then.
	ProposalStatusUnknown = "statusUnknown"
	// ProposalInactive: the gear is recorded as stored or retired then.
	ProposalInactive = "inactive"
	// ProposalUnconfirmed: nothing speaks against it, but an import or a rule
	// found it before the gear's status was known.
	ProposalUnconfirmed = "unconfirmed"
)

type assignmentDecision struct {
	gearID, role string
	workshop.ReviewDecision
}

// undecidedProposalSQL is the condition that nothing has answered a row r of
// workshop_assignment_reviews for the activity a: the activity has the gear in
// no role, neither does its recording or a leg, and for the primary role it has
// no other gear.
var undecidedProposalSQL = `NOT EXISTS (SELECT FROM activity_gear_assignments aga WHERE aga.user_id=r.user_id AND aga.activity_id=r.activity_id
  AND (aga.gear_id=r.gear_id OR (r.role_key='primary' AND aga.role_key='primary')))
 AND NOT ` + gearUsedElsewhereSQL("a", "r.gear_id")

// openProposalSQL is the condition that an undecided proposal needs a decision
// now. A merge carries the proposals of its sources over, so of the sources and
// the result only the recordings that count are asked about. The others ask
// again once they count, for example after the merge is undone.
var openProposalSQL = undecidedProposalSQL + `
 AND ((` + visibleActivityFilter + `) OR NOT EXISTS (SELECT FROM activity_fusion_memberships merge
  WHERE merge.user_id=a.user_id AND (merge.source_id IN (a.id,a.parent_id) OR merge.merged_id=a.id)))`

// loadAssignmentProposals lists the open proposals with today's evidence.
func loadAssignmentProposals(ctx context.Context, q Querier, owner string, p workshop.Projection) ([]WorkshopProposal, error) {
	rows, err := q.Query(ctx, `SELECT r.activity_id,r.gear_id,r.role_key,g.type,COALESCE(a.title,''),r.source,r.started_at, `+workshopActivityColumns+`
 FROM workshop_assignment_reviews r JOIN activities a ON a.user_id=r.user_id AND a.id=r.activity_id
 JOIN gear g ON g.user_id=r.user_id AND g.id=r.gear_id AND g.`+workshop.NotConvertedSQL+`
 LEFT JOIN activities p ON p.user_id=a.user_id AND p.id=a.parent_id
 WHERE r.user_id=$1 AND `+openProposalSQL+`
 ORDER BY a.started_at DESC,r.activity_id,(r.role_key='primary') DESC,r.gear_id`, owner)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkshopProposal, error) {
		var r WorkshopProposal
		cols := []any{&r.ActivityID, &r.GearID, &r.Role, &r.gearType, &r.Title, &r.Source, &r.ProposedStart}
		if err := row.Scan(append(cols, workshopActivityValues(&r.fact)...)...); err != nil {
			return r, err
		}
		r.fact = r.fact.PossibleReadings()
		r.StartedAt = r.fact.StartedAt.UTC()
		r.State = p.Lifecycle.AssignmentState(r.GearID, r.StartedAt)
		r.fact.GearID, r.fact.ActivityID, r.fact.RoleKey = r.GearID, r.ActivityID, r.Role
		return r, nil
	})
	if err != nil || len(list) == 0 {
		return list, err
	}
	return list, explainProposals(list, p)
}

func explainProposals(list []WorkshopProposal, p workshop.Projection) error {
	candidates := map[string]int{}
	facts := make([]workshop.Assignment, 0, len(list))
	index := make(map[[2]string]int, len(list))
	for i, r := range list {
		if r.Role == "primary" {
			candidates[r.ActivityID]++
		}
		facts = append(facts, r.fact)
		index[[2]string{r.ActivityID, r.GearID}] = i
	}
	uses, err := workshop.ResolveUsage(facts, p.Timeline.Effective)
	if err != nil {
		return err
	}
	for _, u := range uses {
		r := &list[index[[2]string{u.ActivityID, u.GearID}]]
		if u.Target.Kind == workshop.PartTarget {
			r.Parts++
			continue
		}
		r.Usage = map[workshop.Metric]float64{}
		for _, m := range []workshop.Metric{workshop.DistanceM, workshop.MovingTimeS, workshop.ElevationGainM} {
			if reading := u.Reading(m); reading.Source != workshop.Missing {
				r.Usage[m] = reading.Value
			}
		}
	}
	for i := range list {
		r := &list[i]
		switch {
		case r.Role == "primary" && candidates[r.ActivityID] > 1:
			r.Reason = ProposalAmbiguous
		case !r.ProposedStart.Equal(r.StartedAt):
			r.Reason = ProposalTimeChanged
		case r.State == workshop.StatusUnknown:
			r.Reason = ProposalStatusUnknown
		case r.State != workshop.StatusActive:
			r.Reason = ProposalInactive
		default:
			r.Reason = ProposalUnconfirmed
		}
	}
	return nil
}

// A lifecycle correction and a decision may be confirmed together. Evaluate
// the proposed facts against the final history, including any moved parts. The
// first confirmed primary gear of an activity keeps that role; further ones
// become additional gear, as recorded gear does next to a primary item.
func (s *workshopSnapshot) planAssignmentDecisions(preview *WorkshopPreview, p workshop.Projection) error {
	pending := map[[2]string]WorkshopProposal{}
	for _, r := range s.proposals {
		pending[[2]string{r.ActivityID, r.GearID}] = r
	}
	seen := map[[2]string]bool{}
	hasPrimary := map[string]bool{}
	for _, a := range s.assignments {
		if a.RoleKey == "primary" {
			hasPrimary[a.ActivityID] = true
		}
	}
	for _, op := range preview.Operations {
		if op.Kind != "assignmentReview" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return invalidWorkshop(WorkshopInvalidData, err)
		}
		d := *e.Review
		key := [2]string{d.ActivityID, op.Target.ID}
		r, found := pending[key]
		if !found || seen[key] {
			return invalidWorkshop(WorkshopInvalidDecided, nil)
		}
		seen[key] = true
		if d.Decision == "reject" {
			s.decisions = append(s.decisions, assignmentDecision{op.Target.ID, "", d})
			continue
		}
		state := p.Lifecycle.AssignmentState(r.GearID, r.StartedAt)
		if state != workshop.StatusActive {
			preview.Issues = append(preview.Issues, WorkshopIssue{Key: "proposal:" + r.ActivityID + ":" + r.GearID, Code: "activity_status_conflict", Target: op.Target, Severity: WorkshopBlocking, Parameters: map[string]any{"activityId": r.ActivityID, "at": r.StartedAt, "state": state}})
			continue
		}
		if r.Role == "primary" {
			if hasPrimary[r.ActivityID] {
				r.fact.RoleKey = secondaryActivityGearRole(r.gearType)
			}
			hasPrimary[r.ActivityID] = true
		}
		s.decisions = append(s.decisions, assignmentDecision{op.Target.ID, r.fact.RoleKey, d})
		r.fact.AssignmentID = op.ID
		s.assignments = append(s.assignments, r.fact)
	}
	return nil
}

// applyAssignmentDecisions writes all decisions with a few statements: a
// takeover can settle thousands while it holds the account lock. A decision
// about one item leaves the proposals of others open.
func (s *workshopSnapshot) applyAssignmentDecisions(ctx context.Context, tx pgx.Tx) error {
	if len(s.decisions) == 0 {
		return nil
	}
	primary := map[string][]string{}
	var all, rejected, secondary gearPairs
	var chosen, roles []string
	for _, d := range s.decisions {
		all.add(d.ActivityID, d.gearID)
		switch {
		case d.Decision != "approve":
			rejected.add(d.ActivityID, d.gearID)
		case d.role == "primary":
			chosen = append(chosen, d.ActivityID)
			primary[d.gearID] = append(primary[d.gearID], d.ActivityID)
		default:
			secondary.add(d.ActivityID, d.gearID)
			roles = append(roles, d.role)
		}
	}
	_, pending, err := lockActivitiesForGearChange(ctx, tx, s.owner, all.activities)
	if err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `DELETE FROM workshop_assignment_reviews r USING unnest($2::uuid[],$3::uuid[]) d(activity_id,gear_id)
 WHERE r.user_id=$1 AND r.activity_id=d.activity_id AND r.gear_id=d.gear_id`, s.owner, all.activities, all.gear)
	if err != nil {
		return err
	}
	if result.RowsAffected() != int64(len(all.gear)) {
		return ErrWorkshopStale
	}
	for _, gearID := range slices.Sorted(maps.Keys(primary)) {
		if _, err := setLockedUserPrimaryGear(ctx, tx, s.owner, gearID, primary[gearID], pending); err != nil {
			return err
		}
	}
	if len(secondary.gear) > 0 {
		if _, err := lockGear(ctx, tx, s.owner, secondary.gear, pending...); err != nil {
			return fmt.Errorf("lock confirmed gear: %w", err)
		}
		if err := forgetGearRemovalsTx(ctx, tx, s.owner, secondary.activities, secondary.gear); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)
 SELECT $1,d.activity_id,d.gear_id,d.role_key,'user' FROM unnest($2::uuid[],$3::uuid[],$4::text[]) d(activity_id,gear_id,role_key)`,
			s.owner, secondary.activities, secondary.gear, roles); err != nil {
			return fmt.Errorf("assign confirmed gear: %w", err)
		}
	}
	if err := yieldPrimaryProposalsTx(ctx, tx, s.owner, chosen); err != nil {
		return err
	}
	// Imports leave out rejected gear like gear taken off the activity.
	return recordGearRemovalsTx(ctx, tx, s.owner, rejected.activities, rejected.gear)
}

// gearPairs lists activities and gear for a statement over their pairs.
type gearPairs struct{ activities, gear []string }

func (p *gearPairs) add(activityID, gearID string) {
	p.activities, p.gear = append(p.activities, activityID), append(p.gear, gearID)
}

// yieldPrimaryProposalsTx settles what is still proposed as primary gear of
// activities whose primary gear the account has just confirmed. Recorded gear
// was there all the same and stays proposed as additional gear. Gear that a
// rule or a default would have chosen has no evidence of its own.
func yieldPrimaryProposalsTx(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) error {
	if len(activityIDs) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workshop_assignment_reviews
 WHERE user_id=$1 AND activity_id=ANY($2::uuid[]) AND role_key='primary' AND source IN ('rule','default')`, userID, activityIDs); err != nil {
		return fmt.Errorf("drop answered gear proposals: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT g.type FROM workshop_assignment_reviews r JOIN gear g ON g.id=r.gear_id AND g.user_id=r.user_id
 WHERE r.user_id=$1 AND r.activity_id=ANY($2::uuid[]) AND r.role_key='primary'`, userID, activityIDs)
	if err != nil {
		return fmt.Errorf("load remaining gear proposals: %w", err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("load remaining gear proposals: %w", err)
	}
	for _, gearType := range types {
		if _, err := tx.Exec(ctx, `UPDATE workshop_assignment_reviews r SET role_key=$3 FROM gear g
 WHERE g.id=r.gear_id AND g.user_id=r.user_id AND g.type=$4
   AND r.user_id=$1 AND r.activity_id=ANY($2::uuid[]) AND r.role_key='primary'`, userID, activityIDs, secondaryActivityGearRole(gearType), gearType); err != nil {
			return fmt.Errorf("keep remaining gear proposals: %w", err)
		}
	}
	return nil
}
