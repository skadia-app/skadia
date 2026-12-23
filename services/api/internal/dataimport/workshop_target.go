package dataimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// workshopLegacyTables are the archive tables of equipment, parts and their
// records. The workshop guard refuses them for an account that keeps the
// workshop history.
var workshopLegacyTables = []string{
	"gear", "gear_components", "gear_component_swap_events", "gear_service_intervals",
	"gear_service_events", "chain_rotation_groups", "chain_rotation_members", "component_assignments",
}

// workshopOwnTables are the archive tables an account with its own history
// or equipment never takes: its own definitions, part number allocator and
// journal stay.
var workshopOwnTables = []string{
	"gear_schema_definitions", "workshop_accounts", "workshop_requests", "workshop_operations", "workshop_takeover_checks",
}

// workshopRestore is how a restore treats the archive's workshop tables.
// A restore never stops because of them. An account that cannot take the
// archive's equipment keeps its own records and history. What the archive
// holds for equipment of the account (activities, documents, setups) still
// restores, and a notice in the workshop review says what stayed out.
type workshopRestore struct {
	// keep: the account keeps its equipment, and its history if it has one.
	keep bool
	// reason says why equipment or history of the archive stays out; "" when
	// the account's history already includes the archive's.
	reason string
	// skipped counts the rows left out per table.
	skipped map[string]int
	// known holds, per table, the archive records the account holds.
	known map[string]map[string]bool
	// archive identifies the archive for the notice.
	archive    string
	exportedAt *time.Time
	// adoptAccount: the account holds no workshop records, so the archive's
	// time zone and allocator replace its defaults.
	adoptAccount bool
	// duplicates counts archive equipment named like equipment of the same
	// type the account already holds. The restore keeps both; the
	// duplicate suggestions offer to merge them.
	duplicates int
}

// prepareWorkshopTarget runs before the restore writes anything. It resets
// an account that holds only an empty automatic switch to the state of a
// fresh account and decides whether the archive's workshop tables can
// enter the account:
//   - an account that keeps workshop history (or holds operations) keeps
//     it. An archive journal must be the beginning of that history, as in an
//     earlier export of the account, and an archive without a journal must
//     add no equipment;
//   - an account that has not switched but owns equipment takes no archive
//     journal: the archive's history cannot be combined with the account's
//     own records, which switch as usual;
//   - otherwise the account restores the archive like a fresh account.
//
// Records the account already restored from the same archive are skipped by
// the restore and do not count, so restoring the same archive again works.
func (e *Engine) prepareWorkshopTarget(ctx context.Context, input ImportInput, archive *workshopArchive) (*workshopRestore, error) {
	manifest := archive.manifest
	plan := &workshopRestore{archive: archiveIdentity(manifest), skipped: map[string]int{}, known: map[string]map[string]bool{}}
	if !manifest.ExportedAt.IsZero() {
		at := manifest.ExportedAt.UTC()
		plan.exportedAt = &at
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := setImportUserRLS(ctx, tx, input.TargetUserID); err != nil {
		return nil, err
	}
	takenOver, err := database.PrepareWorkshopRestore(ctx, tx, input.TargetUserID)
	if err != nil {
		return nil, err
	}
	journal, err := archive.journal()
	if err != nil {
		return nil, err
	}
	history, equipment, err := database.WorkshopRestoreHolds(ctx, tx, input.TargetUserID)
	if err != nil {
		return nil, err
	}
	history = history || takenOver
	plan.adoptAccount = !history && !equipment
	switch {
	case len(journal) > 0 && history:
		conflict, err := database.WorkshopJournalConflicts(ctx, tx, input.TargetUserID, journal)
		if err != nil {
			return nil, err
		}
		if conflict {
			plan.reason = database.WorkshopRestoreHistoryDiffers
		}
	case history:
		adds, err := archiveAddsLegacyWorkshopRows(ctx, tx, input.TargetUserID, archive)
		if err != nil {
			return nil, err
		}
		if adds {
			plan.reason = database.WorkshopRestoreLegacyIntoHistory
		}
	case len(journal) > 0 && equipment:
		covered, err := archiveCoversEquipment(ctx, tx, input.TargetUserID, archive)
		if err != nil {
			return nil, err
		}
		if !covered {
			plan.reason = database.WorkshopRestoreOwnEquipment
		}
	}
	plan.keep = history || plan.reason != ""
	if plan.reason != "" {
		if plan.skipped, err = archive.rowCounts(workshopOwnTables); err != nil {
			return nil, err
		}
	} else if equipment && !history {
		if plan.duplicates, err = archiveDuplicateGear(ctx, tx, input.TargetUserID, archive.gear); err != nil {
			return nil, err
		}
	}
	return plan, tx.Commit(ctx)
}

// archiveCoversEquipment reports whether every gear and part the account
// holds, apart from suggestions waiting for review, came from this archive
// in an earlier restore or is the same Garmin item, so that the archive's
// journal accounts for it.
func archiveCoversEquipment(ctx context.Context, tx pgx.Tx, userID string, archive *workshopArchive) (bool, error) {
	ids := NewIDMap(archive.manifest.UserID, userID)
	covered := map[string][]string{}
	for table, rows := range map[string][]archivedEquipment{"gear": archive.gear, "gear_components": archive.parts} {
		origins, err := loadWorkshopOrigins(ctx, tx, table, userID)
		if err != nil {
			return false, err
		}
		covered[table] = []string{}
		for _, row := range rows {
			restored, exists, err := origins.resolveHeld(ids, row.ID, row.GarminID)
			if err != nil {
				return false, fmt.Errorf("%s: %w", table, err)
			}
			if exists {
				covered[table] = append(covered[table], restored)
			}
		}
	}
	var own bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear WHERE user_id=$1 AND NOT `+workshop.ProposedSQL+` AND id::text <> ALL($2))
 OR EXISTS(SELECT FROM gear_components WHERE user_id=$1 AND NOT `+workshop.ProposedSQL+` AND id::text <> ALL($3))`,
		userID, covered["gear"], covered["gear_components"]).Scan(&own)
	if err != nil {
		return false, fmt.Errorf("compare restored equipment: %w", err)
	}
	return !own, nil
}

// archiveIdentity names the account an archive comes from. Restoring an
// archive of the same account again, also a newer export, finds the notice
// of the earlier restore instead of adding another one.
func archiveIdentity(manifest *Manifest) string {
	sum := sha256.Sum256([]byte("workshop-restore:" + normalizeIDKey(manifest.UserID)))
	return hex.EncodeToString(sum[:16])
}

// journal returns the archive's workshop operations as archived,
// with the references of the source account.
func (a *workshopArchive) journal() ([]workshop.Operation, error) {
	if !a.has("workshop_operations") {
		return nil, nil
	}
	if a.operationsErr != nil {
		return nil, a.operationsErr
	}
	journal := make([]workshop.Operation, 0, len(a.operations))
	for _, r := range a.operations {
		journal = append(journal, r.operation())
	}
	return journal, nil
}

// rowCounts counts the archive rows of tables, as the manifest
// states them or, without a count there, as the data file holds them.
func (a *workshopArchive) rowCounts(tables []string) (map[string]int, error) {
	counts := map[string]int{}
	for _, table := range tables {
		n, known := a.manifest.EntityCounts[table]
		if !known {
			rows, err := readTable[json.RawMessage](a, table)
			if err != nil {
				return nil, err
			}
			n = len(rows)
		}
		if n > 0 {
			counts[table] = n
		}
	}
	return counts, nil
}

// archiveDuplicateGear counts archive equipment whose name and type match
// equipment the account already holds. Identity never follows names, so
// both stay; the count only points the user to the duplicate suggestions.
// The restore merges an item with the same Garmin ID.
func archiveDuplicateGear(ctx context.Context, tx pgx.Tx, userID string, gear []archivedEquipment) (int, error) {
	names, types, garminIDs := make([]string, 0, len(gear)), make([]string, 0, len(gear)), make([]*string, 0, len(gear))
	for _, row := range gear {
		if row.Review != workshop.ReviewConverted {
			names, types, garminIDs = append(names, row.Name), append(types, row.Type), append(garminIDs, row.GarminID)
		}
	}
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM unnest($2::text[],$3::text[],$4::text[]) a(name,type,garmin_id)
 WHERE EXISTS(SELECT FROM gear g WHERE g.user_id=$1 AND g.`+workshop.NotConvertedSQL+`
   AND g.type=a.type AND lower(btrim(g.name))=lower(btrim(a.name)))
 AND NOT EXISTS(SELECT FROM gear g WHERE g.user_id=$1 AND g.garmin_gear_id=a.garmin_id)`, userID, names, types, garminIDs).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("compare restored equipment names: %w", err)
	}
	return n, nil
}

// finishWorkshopRestore records the notice of a restore that left the
// archive's workshop tables out, or whose journal could not be restored.
// A complete restore closes the notices of earlier attempts with the same
// archive instead.
func (e *Engine) finishWorkshopRestore(ctx context.Context, userID string, plan *workshopRestore, journalErr error, result *ImportResult) error {
	reason, details := plan.reason, map[string]any{}
	switch {
	case plan.reason != "":
		details["skipped"] = plan.skipped
	case journalErr != nil:
		reason = database.WorkshopRestoreIncomplete
		msg := journalErr.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		details["error"] = msg
		if result.EntitiesFailed > 0 {
			details["failed"] = result.EntitiesFailed
		}
	case plan.duplicates > 0:
		result.Warnings = append(result.Warnings, fmt.Sprintf("%d restored equipment item(s) share name and type with existing equipment; see the duplicate suggestions", plan.duplicates))
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return err
	}
	if reason == "" {
		_, err = tx.Exec(ctx, `UPDATE workshop_restore_notices SET dismissed_at=now()
 WHERE user_id=$1 AND archive=$2 AND dismissed_at IS NULL`, userID, plan.archive)
	} else {
		err = database.RecordWorkshopRestoreNotice(ctx, tx, userID, plan.archive, reason, plan.exportedAt, details)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if reason != "" {
		result.WorkshopNotice = reason
		result.Warnings = append(result.Warnings, "workshop records not restored: "+reason)
	}
	return nil
}

// archiveAddsLegacyWorkshopRows reports whether an archive without a
// workshop journal contains an equipment record the restore would insert.
// An archive with a journal restores its own history, which must match the
// account's history.
func archiveAddsLegacyWorkshopRows(ctx context.Context, tx pgx.Tx, userID string, archive *workshopArchive) (bool, error) {
	if len(archive.operations) > 0 {
		return false, nil
	}
	requests, err := readTable[json.RawMessage](archive, "workshop_requests")
	if err != nil || len(requests) > 0 {
		return false, err
	}
	ids := NewIDMap(archive.manifest.UserID, userID)
	for _, table := range workshopLegacyTables {
		rows, err := archive.equipment(table)
		if err != nil {
			return false, err
		}
		if len(rows) == 0 {
			continue
		}
		origins, err := loadWorkshopOrigins(ctx, tx, table, userID)
		if err != nil {
			return false, err
		}
		for _, row := range rows {
			// A pending suggestion stays outside the history until confirmed.
			if row.Review == workshop.ReviewPending && (table == "gear" || table == "gear_components") {
				continue
			}
			_, exists, err := origins.resolveHeld(ids, row.ID, row.GarminID)
			if err != nil {
				return false, fmt.Errorf("%s: %w", table, err)
			}
			if !exists {
				return true, nil
			}
		}
	}
	return false, nil
}
