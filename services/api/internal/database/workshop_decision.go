package database

import (
	"context"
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
