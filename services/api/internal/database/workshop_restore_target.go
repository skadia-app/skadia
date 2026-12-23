package database

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// PrepareWorkshopRestore readies userID for an archive restore and reports
// whether the account keeps its workshop history. The caller's transaction
// holds the exclusive workshop lock until it ends, so no takeover or
// workshop request interleaves with the check.
//
// Accounts switch to the workshop history automatically, also before they
// hold any data. Such an account would refuse the equipment of an older
// archive and the history of a newer one. Its history carries nothing:
//
//   - exactly one request with exactly one operation, a takeover,
//   - the takeover recorded no evidence, inventory, balances, statuses,
//     rotations, conflicts or cost defaults, apart from suggestions still
//     waiting for review,
//   - the account owns no gear and no parts other than such suggestions.
//
// Only then the takeover is removed, which is the one exception to the
// append-only workshop journal: the account returns to the state of a fresh
// account, restores the archive like one and switches again afterwards,
// taking the suggestions along. The stored outcome of the automatic switch
// returns to pending. The account row is kept with a new revision, so that
// no part number is used twice and no earlier revision becomes current
// again.
func PrepareWorkshopRestore(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		return false, err
	}
	// Triggers raise the revision without the workshop lock; hold the row.
	if _, err := tx.Exec(ctx, `SELECT FROM workshop_accounts WHERE user_id=$1 FOR UPDATE`, userID); err != nil {
		return false, fmt.Errorf("lock workshop account for restore: %w", err)
	}
	if active, err := workshopActive(ctx, tx, userID); err != nil || !active {
		return false, err
	}
	var requests, equipment int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM workshop_requests WHERE user_id=$1),
 (SELECT count(*) FROM gear WHERE user_id=$1 AND NOT `+workshop.ProposedSQL+`)
 + (SELECT count(*) FROM gear_components WHERE user_id=$1 AND NOT `+workshop.ProposedSQL+`)`, userID).Scan(&requests, &equipment); err != nil {
		return false, fmt.Errorf("read workshop history for restore: %w", err)
	}
	if requests != 1 || equipment != 0 {
		return true, nil
	}
	ops, err := loadWorkshopOperations(ctx, tx, userID)
	if err != nil {
		return false, err
	}
	if len(ops) != 1 || ops[0].Kind != "takeover" {
		return true, nil
	}
	effects, err := workshop.DecodeEffects(ops[0])
	if err != nil {
		return false, fmt.Errorf("read workshop takeover for restore: %w", err)
	}
	if !emptyWorkshopTakeover(effects.Legacy) {
		return true, nil
	}
	for _, statement := range []string{
		`DELETE FROM workshop_operations WHERE user_id=$1`,
		`DELETE FROM workshop_requests WHERE user_id=$1`,
		`INSERT INTO workshop_takeover_checks AS c (user_id,outcome) VALUES($1,'pending')
 ON CONFLICT (user_id) DO UPDATE SET outcome='pending', checked_revision=NULL, zone='', zone_source='',
   reconciliation=NULL, admin_notified_at=NULL, ` + takeoverCheckClearedSQL,
		`UPDATE workshop_accounts SET taken_over_at=NULL, revision=revision+1 WHERE user_id=$1`,
	} {
		if _, err := tx.Exec(ctx, statement, userID); err != nil {
			return false, fmt.Errorf("reset empty workshop takeover: %w", err)
		}
	}
	return false, nil
}

// emptyWorkshopTakeover reports whether a takeover recorded nothing that a
// later takeover of the same account could not derive again. Suggestions
// waiting for review stay legacy records with their currency; the takeover
// only lists them as unconfirmed.
func emptyWorkshopTakeover(t *workshop.Takeover) bool {
	if t == nil {
		return false
	}
	e := t.Evidence
	suggestions := map[workshop.Target]bool{}
	for _, item := range e.Items {
		if item.Review != workshop.ReviewPending && item.Review != workshop.ReviewRejected {
			return false
		}
		suggestions[item.Target] = true
	}
	for _, c := range t.Conflicts {
		if c.Code != "unconfirmed_item" || !suggestions[c.Target] {
			return false
		}
	}
	return (t.Rotations == nil || len(t.Rotations.Groups) == 0) && len(t.Inventory) == 0 && len(t.Baseline) == 0 && len(t.Statuses) == 0 &&
		len(t.Openings) == 0 && len(t.CostDefaults) == 0 &&
		len(e.Services.Intervals) == 0 && len(e.Services.Events) == 0 &&
		len(e.Locations) == 0 && len(e.Swaps) == 0 && len(e.Rotations) == 0 && len(e.Members) == 0 &&
		len(e.Costs) == 0 && len(e.Fills) == 0 && (len(e.Currencies) == 0 || len(suggestions) > 0)
}

// WorkshopJournalConflicts reports whether an archived journal is anything
// but the beginning of the history userID keeps. The beginning is what an
// export of this history holds: the account went on after it, or not. Its
// history then stays as it is, and nothing of the journal is missing.
// journal holds the operations as archived, with the references of the
// source account, so it compares what a restore keeps unchanged: IDs,
// requests, order, times, kinds, versions, sources, target kinds and the
// links between operations.
func WorkshopJournalConflicts(ctx context.Context, tx pgx.Tx, userID string, journal []workshop.Operation) (bool, error) {
	existing, err := loadWorkshopOperations(ctx, tx, userID)
	if err != nil {
		return false, err
	}
	if len(journal) > len(existing) {
		return true, nil
	}
	archived := slices.SortedFunc(slices.Values(journal), func(a, b workshop.Operation) int { return cmp.Compare(a.Sequence, b.Sequence) })
	return !slices.EqualFunc(existing[:len(archived)], archived, func(a, b workshop.Operation) bool {
		return a.ID == b.ID && a.RequestID == b.RequestID && a.Sequence == b.Sequence && a.At.Equal(b.At) &&
			a.Kind == b.Kind && a.Version == b.Version && a.Source == b.Source && a.Target.Kind == b.Target.Kind &&
			a.Supersedes == b.Supersedes && a.BeforeID == b.BeforeID
	}), nil
}

// WorkshopRestoreHolds reports what userID already holds that an archive's
// workshop records must fit: workshop operations, and equipment or parts
// other than suggestions waiting for review.
func WorkshopRestoreHolds(ctx context.Context, tx pgx.Tx, userID string) (history, equipment bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_operations WHERE user_id=$1),
 EXISTS(SELECT FROM gear WHERE user_id=$1 AND NOT `+workshop.ProposedSQL+`)
 OR EXISTS(SELECT FROM gear_components WHERE user_id=$1 AND NOT `+workshop.ProposedSQL+`)`, userID).Scan(&history, &equipment)
	if err != nil {
		err = fmt.Errorf("read workshop records for restore: %w", err)
	}
	return history, equipment, err
}
