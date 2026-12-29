package dataimport

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Origins of a recording group's primary (recording_groups.primary_choice).
const (
	importPrimaryChoiceAuto   = "auto"
	importPrimaryChoiceUser   = "user"
	importPrimaryChoiceLegacy = "legacy"
)

// normalizeRecordingGroupImportRow sets primary_choice of an imported
// recording_groups row to a value the target accepts:
//   - a group exported without a primary gets "auto": the membership trigger
//     chooses its primary with the automatic rule;
//   - a known origin is trimmed and lower-cased;
//   - an empty, missing or unknown origin becomes "legacy". Exports that
//     predate the column carry none; who chose their primary is unknown, so
//     the automatic rule must not replace it. Without this the column default
//     ("auto") would apply, and an unknown value would fail the CHECK
//     constraint and drop the group with its members.
//
// The value is normalized for exports of every version, so this is not a
// version-keyed schema transformer (applyTransformers).
func normalizeRecordingGroupImportRow(row map[string]any, targetCols []targetColumn) {
	if !targetHasColumn(targetCols, "primary_choice") {
		return
	}
	if ref, ok := stringValue(row["primary_activity_id"]); !ok || strings.TrimSpace(ref) == "" {
		row["primary_choice"] = importPrimaryChoiceAuto
		return
	}
	choice, _ := stringValue(row["primary_choice"])
	switch normalized := strings.ToLower(strings.TrimSpace(choice)); normalized {
	case importPrimaryChoiceAuto, importPrimaryChoiceUser, importPrimaryChoiceLegacy:
		row["primary_choice"] = normalized
	default:
		row["primary_choice"] = importPrimaryChoiceLegacy
	}
}

// Temporary primaries during group and member restore must not transfer
// their own exclusions to other imported recordings.
func setRestoringCountingTx(ctx context.Context, tx pgx.Tx, restoring bool) error {
	if err := dbaccount.SetLocal(ctx, tx, "skadia.restore_counting", strconv.FormatBool(restoring)); err != nil {
		return fmt.Errorf("set recording group counting restore mode: %w", err)
	}
	return nil
}

// settleImportedRecordingGroupPrimariesTx runs after the deferred
// primary_activity_id references of imported recording groups are resolved
// (phase 8). The membership trigger already chose a primary with the
// automatic rule when the members were committed, while the group still had
// no primary.
//
//   - unresolvedGroupIDs: the exported primary was not imported, so the group
//     keeps the rule's choice; its origin becomes "auto", otherwise an
//     imported "user" or "legacy" origin would protect the rule's choice like
//     a user's.
//   - groupIDs: every imported group with an exported primary. Those whose
//     origin is "auto" get the rule's choice for the target's members, so an
//     automatic primary is always the rule's result (ties may break
//     differently on the target, e.g. by created_at). The primary-sync
//     trigger updates is_group_secondary.
func settleImportedRecordingGroupPrimariesTx(ctx context.Context, tx pgx.Tx, groupIDs, unresolvedGroupIDs []string) error {
	if len(unresolvedGroupIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE recording_groups SET primary_choice = $2
			 WHERE id = ANY($1::uuid[]) AND primary_choice <> $2`,
			unresolvedGroupIDs, importPrimaryChoiceAuto,
		); err != nil {
			return fmt.Errorf("mark unresolved group primaries automatic: %w", err)
		}
	}
	if len(groupIDs) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE recording_groups g
		   SET primary_activity_id = p.pick
		  FROM (SELECT group_id, fn_recording_group_pick_primary(array_agg(activity_id)) AS pick
		          FROM recording_group_members
		         WHERE group_id = ANY($1::uuid[])
		         GROUP BY group_id) p
		 WHERE g.id = p.group_id
		   AND g.primary_choice = $2
		   AND g.primary_activity_id IS DISTINCT FROM p.pick`,
		groupIDs, importPrimaryChoiceAuto,
	); err != nil {
		return fmt.Errorf("apply automatic primary rule to imported groups: %w", err)
	}
	return nil
}
