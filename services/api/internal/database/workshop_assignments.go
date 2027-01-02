package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// TryLockWorkshopAssignmentsTx avoids waiting on a workshop writer while
// fusion holds source activity locks that the writer might need.
func TryLockWorkshopAssignmentsTx(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	return tryLockWorkshop(ctx, tx, userID)
}

// Use the same key as CommitWorkshop even when the account does not exist
// yet. A concurrent takeover must see the assignment or precede its check.
func LockWorkshopAssignmentsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	return lockWorkshop(ctx, tx, userID)
}

// Existing entry points also accept a pool. Keep the lock, validation and
// write on one connection and in the caller's transaction when supplied.
func withAssignmentTx(ctx context.Context, q Querier, fn func(pgx.Tx) error) error {
	switch v := q.(type) {
	case pgx.Tx:
		return fn(v)
	case *pgxpool.Pool:
		return pgx.BeginFunc(ctx, v, fn)
	default:
		return errors.New("gear assignment requires a transaction or pool")
	}
}

// assignmentLifecycle takes the workshop lock, so the history holds until tx
// ends, and reads the lifecycle of the account.
func assignmentLifecycle(ctx context.Context, tx pgx.Tx, userID string) (*workshop.Lifecycle, error) {
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		return nil, err
	}
	return readLifecycle(ctx, tx, userID)
}

// readLifecycle returns the lifecycle of an account kept in the workshop.
// Other accounts have none.
func readLifecycle(ctx context.Context, tx pgx.Tx, userID string) (*workshop.Lifecycle, error) {
	if active, err := workshopActive(ctx, tx, userID); err != nil || !active {
		return nil, err
	}
	ops, err := loadWorkshopOperations(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	p, err := workshop.Replay(ops)
	if err != nil {
		return nil, err
	}
	return &p.Lifecycle, nil
}

type WorkshopAssignmentConflict struct {
	State string
}

func (c *WorkshopAssignmentConflict) Error() string {
	if c.State == workshop.StatusUnknown {
		return "Gear status is unknown at activity start. Check its history in the workshop."
	}
	return fmt.Sprintf("Gear was %s at activity start. Correct its history in the workshop or choose other gear.", c.State)
}

// CheckWorkshopAssignmentsTx checks a whole manual selection before any
// writes. Re-saving an existing role preserves historical evidence. Only a
// recorded stored or retired state rejects an assignment: an unknown state,
// as before the takeover, is no contradiction, and the explicit assignment
// is itself evidence of use.
func CheckWorkshopAssignmentsTx(ctx context.Context, tx pgx.Tx, userID, gearID string, activityIDs []string, roleKey string) error {
	l, err := assignmentLifecycle(ctx, tx, userID)
	if err != nil {
		return err
	}
	if l != nil {
		return checkAssignmentHistory(ctx, tx, userID, gearID, activityIDs, roleKey, l)
	}
	ok, err := legacyAssignmentAvailable(ctx, tx, userID, gearID)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return err
}

// Preserve the importer's existing handling of missing legacy references.
func legacyAssignmentAvailable(ctx context.Context, tx pgx.Tx, userID, gearID string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM gear
 WHERE user_id=$1 AND id=NULLIF($2,'')::uuid AND review_status='converted')`, userID, gearID).Scan(&ok)
	return ok, err
}

func checkAssignmentHistory(ctx context.Context, tx pgx.Tx, userID, gearID string, activityIDs []string, roleKey string, l *workshop.Lifecycle) error {
	rows, err := tx.Query(ctx, `SELECT g.id,a.started_at,EXISTS(
 SELECT FROM activity_gear_assignments aga WHERE aga.user_id=a.user_id AND aga.activity_id=a.id AND aga.gear_id=g.id AND aga.role_key=$4)
 FROM activities a JOIN gear g ON a.user_id=g.user_id AND g.id=$2 AND g.`+workshop.NotConvertedSQL+`
 WHERE a.user_id=$1 AND a.id=ANY($3::uuid[]) ORDER BY a.id FOR UPDATE OF a`, userID, gearID, activityIDs, roleKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	var count int
	var conflict *WorkshopAssignmentConflict
	for rows.Next() {
		var id string
		var started time.Time
		var existing bool
		if err := rows.Scan(&id, &started, &existing); err != nil {
			return err
		}
		count++
		if !existing && conflict == nil {
			if state := l.AssignmentState(id, started); state != workshop.StatusActive && state != workshop.StatusUnknown {
				conflict = &WorkshopAssignmentConflict{State: state}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count == 0 || count != len(activityIDs) {
		return ErrNotFound
	}
	if conflict != nil {
		return conflict
	}
	return nil
}

// settleChosenGearTx drops the proposals that a choice of primary gear answers:
// that of the chosen item and those for the primary role. Items proposed next
// to the primary gear stay open.
func settleChosenGearTx(ctx context.Context, tx pgx.Tx, userID, gearID string, activityIDs []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM workshop_assignment_reviews
		WHERE user_id=$1 AND activity_id=ANY($2::uuid[]) AND (gear_id=$3 OR role_key='primary')`, userID, activityIDs, gearID); err != nil {
		return fmt.Errorf("settle gear proposals: %w", err)
	}
	return nil
}

// moveGearProposalsTx carries the open proposals of a merged item over to the
// item that stays. Both names stand for one item, so one proposal is left per
// activity, for the primary role if either had it. Nothing is left to decide
// where the activity has the item that stays or the user took it off. Callers
// move assignments and removals first. activityIDs is the set of source
// activities, locked by the caller.
func moveGearProposalsTx(ctx context.Context, tx pgx.Tx, userID, fromID, toID string, activityIDs []string) error {
	if _, err := tx.Exec(ctx, `WITH moved AS (
  DELETE FROM workshop_assignment_reviews WHERE user_id=$1 AND gear_id=$2 AND activity_id=ANY($4::uuid[]) RETURNING *)
 INSERT INTO workshop_assignment_reviews AS kept(user_id,activity_id,gear_id,started_at,source,role_key)
 SELECT r.user_id,r.activity_id,$3::uuid,r.started_at,r.source,r.role_key FROM moved r
  WHERE NOT EXISTS (SELECT FROM activity_gear_assignments s WHERE s.user_id=r.user_id AND s.activity_id=r.activity_id AND s.gear_id=$3)
   AND NOT EXISTS (SELECT FROM activity_gear_removals t WHERE t.activity_id=r.activity_id AND t.gear_id=$3)
 ON CONFLICT (user_id,activity_id,gear_id) DO UPDATE SET role_key='primary' WHERE excluded.role_key='primary' AND kept.role_key<>'primary'`,
		userID, fromID, toID, activityIDs); err != nil {
		return fmt.Errorf("move proposed gear: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workshop_assignment_reviews r WHERE r.user_id=$1 AND r.gear_id=$2 AND r.activity_id=ANY($3::uuid[])
   AND (EXISTS (SELECT FROM activity_gear_assignments s WHERE s.user_id=r.user_id AND s.activity_id=r.activity_id AND s.gear_id=r.gear_id)
     OR EXISTS (SELECT FROM activity_gear_removals t WHERE t.activity_id=r.activity_id AND t.gear_id=r.gear_id))`, userID, toID, activityIDs); err != nil {
		return fmt.Errorf("drop settled proposals of merged gear: %w", err)
	}
	return nil
}

// GearBlock is the reason why gear cannot be assigned to an activity
// automatically; it is empty if nothing speaks against it.
type GearBlock string

const (
	GearMissing    GearBlock = "missing_target"
	GearRetired    GearBlock = "gear_retired"
	GearStored     GearBlock = "gear_stored"
	GearUnresolved GearBlock = "gear_unresolved" // unknown status, or a proposal the account has not decided
)

// Message explains the block in the rule's warnings.
func (b GearBlock) Message() string {
	switch b {
	case GearMissing:
		return "gear no longer exists or belongs to another user"
	case GearRetired:
		return "gear is retired for this activity date"
	case GearStored:
		return (&WorkshopAssignmentConflict{State: workshop.StatusStored}).Error()
	case GearUnresolved:
		return "gear status or a proposed assignment needs a decision in the workshop"
	default:
		return string(b)
	}
}

type automaticGearCandidate struct {
	id, activityID string
	started        time.Time
	legacyValid    bool
	review         bool
	protected      bool
}

// automaticCandidatesSQL reads each pair of the activities $2 and gear $3.
// review is the condition for an undecided proposal.
func automaticCandidatesSQL(review string) string {
	return `SELECT g.id, a.id, a.started_at, g.is_retired IS FALSE, g.retired_at,
        CASE WHEN g.is_retired IS NOT FALSE AND g.retired_at IS NOT NULL THEN ` + recordingZonesSQL() + ` END,
        ` + review + `,
        EXISTS(SELECT FROM activity_gear_assignments aga
               WHERE aga.user_id=a.user_id AND aga.activity_id=a.id AND ((aga.role_key='primary' AND ($4 OR aga.gear_id=g.id))
                      OR (aga.source=ANY($5::text[]) AND (aga.role_key='primary' OR aga.gear_id=g.id))))
 FROM activities a JOIN gear g ON a.user_id=g.user_id AND g.id=ANY($3::uuid[]) AND g.` + workshop.NotConvertedSQL + `
 ` + outingParentJoinSQL + ` WHERE a.user_id=$1 AND a.id=ANY($2::uuid[])`
}

func scanAutomaticCandidate(row pgx.CollectableRow) (c automaticGearCandidate, err error) {
	var retired *time.Time
	var zones []*string
	err = row.Scan(&c.id, &c.activityID, &c.started, &c.legacyValid, &retired, &zones, &c.review, &c.protected)
	if err == nil && !c.legacyValid && retired != nil {
		c.legacyValid = outingDay(c.started, zones...) <= retired.Format(time.DateOnly)
	}
	return c, err
}

func readAutomaticCandidate(ctx context.Context, tx pgx.Tx, userID, activityID, gearID string, onlyIfUnset bool) (automaticGearCandidate, error) {
	rows, err := tx.Query(ctx, automaticCandidatesSQL(`EXISTS(SELECT FROM workshop_assignment_reviews r
               WHERE r.user_id=a.user_id AND r.activity_id=a.id AND r.gear_id=g.id)`)+` FOR UPDATE OF a`, userID, []string{activityID}, []string{gearID}, onlyIfUnset, protectedPrimaryGearSources)
	if err != nil {
		return automaticGearCandidate{}, err
	}
	return pgx.CollectOneRow(rows, scanAutomaticCandidate)
}

// block judges the candidate by the lifecycle, or by its own record on an
// account without one.
func (c automaticGearCandidate) block(l *workshop.Lifecycle) GearBlock {
	if l == nil {
		if !c.legacyValid {
			return GearRetired
		}
		return ""
	}
	if c.review {
		return GearUnresolved
	}
	switch l.AssignmentState(c.id, c.started) {
	case workshop.StatusActive:
		return ""
	case workshop.StatusStored:
		return GearStored
	case workshop.StatusRetired:
		return GearRetired
	default:
		return GearUnresolved
	}
}

// GearProposal names gear proposed for an activity.
type GearProposal struct{ ActivityID, GearID string }

// OpenGearProposals returns the proposals the account has not decided. The
// role of rule previews cannot read them, so a preview loads them beforehand.
func (db *DB) OpenGearProposals(ctx context.Context, userID string) (map[GearProposal]bool, error) {
	open := map[GearProposal]bool{}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT activity_id,gear_id FROM workshop_assignment_reviews WHERE user_id=$1`, userID)
		if err != nil {
			return err
		}
		var p GearProposal
		_, err = pgx.ForEachRow(rows, []any{&p.ActivityID, &p.GearID}, func() error {
			open[p] = true
			return nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read gear proposals: %w", err)
	}
	return open, nil
}

// RuleGearBlocks tells a preview by activity and gear what an execution of
// PrepareRuleGearAssignment would decide. Pairs that do not exist for the
// account are missing. It neither waits for writers nor records a proposal.
func RuleGearBlocks(ctx context.Context, tx pgx.Tx, userID string, activityIDs, gearIDs []string, open map[GearProposal]bool) (map[string]map[string]GearBlock, error) {
	if len(activityIDs) == 0 || len(gearIDs) == 0 {
		return nil, nil
	}
	l, err := readLifecycle(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, automaticCandidatesSQL("false"), userID, activityIDs, gearIDs, false, protectedPrimaryGearSources)
	if err != nil {
		return nil, fmt.Errorf("read rule gear: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, scanAutomaticCandidate)
	if err != nil {
		return nil, fmt.Errorf("read rule gear: %w", err)
	}
	blocks := make(map[string]map[string]GearBlock, len(activityIDs))
	for _, c := range candidates {
		if blocks[c.activityID] == nil {
			blocks[c.activityID] = make(map[string]GearBlock, len(gearIDs))
		}
		c.review = open[GearProposal{c.activityID, c.id}]
		blocks[c.activityID][c.id] = c.block(l)
	}
	return blocks, nil
}

// assess is block for a write from source, which also records a proposal for
// gear of unknown status. A later status correction alone cannot approve a
// previous proposal.
func (c automaticGearCandidate) assess(ctx context.Context, tx pgx.Tx, l *workshop.Lifecycle, userID, source string) (GearBlock, error) {
	block := c.block(l)
	if block == GearUnresolved && !c.review && !c.protected {
		if _, err := tx.Exec(ctx, `INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, userID, c.activityID, c.id, c.started, source); err != nil {
			return "", err
		}
	}
	return block, nil
}

// automaticAssignmentAllowed judges against the lifecycle l, which the
// caller read under the workshop lock.
func automaticAssignmentAllowed(ctx context.Context, tx pgx.Tx, l *workshop.Lifecycle, userID, activityID, gearID, source string, onlyIfUnset bool) (bool, error) {
	if l == nil {
		return legacyAssignmentAvailable(ctx, tx, userID, gearID)
	}
	c, err := readAutomaticCandidate(ctx, tx, userID, activityID, gearID, onlyIfUnset)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || c.protected {
		return false, err
	}
	block, err := c.assess(ctx, tx, l, userID, source)
	return block == "" && err == nil, err
}
