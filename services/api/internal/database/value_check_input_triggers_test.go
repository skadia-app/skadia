package database

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// checkInputDBFunctions are the database functions whose body writes a
// value-check input (an activities column of checkInputActivityColumns or
// a row of checkInputTables), with the triggers that run them and why no
// Go-side re-check is missing. A trigger is no Go code, so
// TestEveryValueCheckInputWriterRechecks cannot see it: the Go statement
// that fires it must queue the re-check.
var checkInputDBFunctions = map[string]struct {
	triggers []string // "table:trigger", sorted; empty: called, not a trigger
	reason   string
}{
	"delete_rows_of_activities": {
		[]string{"activities:activity_rows_delete"},
		"deletes the stream rows of deleted activities; the activities are gone, and their delete queues the ones that depend on them",
	},
	"fn_fusion_source_removes_group_member": {
		[]string{"activity_fusion_memberships:trg_fusion_source_removes_group_member"},
		"a new fusion source leaves its recording group; the fusion merge queues the group peers of the sources before it inserts the memberships",
	},
	"classify_recording_group_sports": {
		nil, "marks existing memberships as compared during migration and archive restore without changing any activity or group membership",
	},
	"remember_legacy_recording_sport": {
		[]string{"recording_groups:trg_remember_legacy_recording_sport"}, "only remembers a manual group sport write, without changing membership",
	},
	"reopen_recording_group_sports": {
		[]string{"recording_group_members:trg_group_sports_reopen", "recording_group_members:trg_group_sports_reopen_on_move"}, "only marks existing memberships for sport comparison, the membership writer already queues the changed peers",
	},
	"fn_sync_group_secondary": {
		[]string{"recording_group_members:trg_group_members_sync", "recording_groups:trg_group_primary_sync"},
		"dissolves a group with fewer than two members after a member write; the member writes queue the group's (former) members",
	},
	"skadia_materialize_legacy_tag_memberships": {
		nil,
		"canonicalizes tag names under skadia.tag_rename_in_progress and only inserts modifier links consistent with existing flags, so no modifier flag changes",
	},
	"skadia_resync_system_modifier_tags": {
		nil,
		"rebuilds the modifier tags from the modifier flags; the flags, the check inputs, keep their values",
	},
	"sync_system_flags_and_tags": {
		[]string{"activities:trg_sync_system_flags_and_tags"},
		"derives the modifier flags from the tags column in the same row write; the guard counts the tags column as a check input, so that write queues",
	},
	"sync_system_modifier_junctions": {
		[]string{"activities:trg_sync_system_modifier_junctions"},
		"reconciles activity_tags junctions for all four system modifiers after activity insert/update; the activity write itself is the check-input write",
	},
	"sync_system_modifier_tags_on_junction_delete": {
		[]string{"activity_tags:trg_sync_system_modifier_tags_on_junction_delete"},
		"clears a modifier flag when its tag link goes; the guard counts DELETE activity_tags as a check-input write",
	},
	"sync_system_tag_rename_into_activities_tags": {
		[]string{"tags:trg_sync_system_tag_rename_into_activities_tags"},
		"swaps a renamed tag's literal in the tags column under skadia.tag_rename_in_progress, which short-circuits the flag triggers: no flag changes",
	},
}

// TestValueCheckInputTriggersAreKnown fails when a database function that
// writes a value-check input appears, disappears or is attached to other
// triggers without a matching checkInputDBFunctions entry.
func TestValueCheckInputTriggersAreKnown(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	cols := strings.Join(checkInputActivityColumns(), "|")
	var tables []string
	for tbl := range checkInputTables {
		tables = append(tables, regexp.QuoteMeta(tbl))
	}
	sort.Strings(tables)
	pattern := `(\m(update|insert\s+into)\s+(public\.)?activities\M[^;]*\m(` + cols + `)\M)` +
		`|(\mNEW\.(` + cols + `)\s*:?=)` +
		`|(\m(update|insert\s+into|delete\s+from)\s+(public\.)?(` + strings.Join(tables, "|") + `)\M)`
	rows, err := pool.Query(ctx, `
		SELECT p.proname,
		       COALESCE(array_agg(c.relname || ':' || t.tgname ORDER BY c.relname, t.tgname)
		                FILTER (WHERE t.oid IS NOT NULL), '{}')
		  FROM pg_proc p
		  JOIN pg_namespace n ON n.oid = p.pronamespace AND n.nspname = 'public'
		  LEFT JOIN pg_trigger t ON t.tgfoid = p.oid AND NOT t.tgisinternal
		  LEFT JOIN pg_class c ON c.oid = t.tgrelid
		 WHERE p.prosrc ~* $1
		 GROUP BY p.proname
		 ORDER BY p.proname`, pattern)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	var problems []string
	for rows.Next() {
		var name string
		var trig []string
		if err := rows.Scan(&name, &trig); err != nil {
			t.Fatalf("scan: %v", err)
		}
		seen[name] = true
		known, ok := checkInputDBFunctions[name]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s (triggers %v) writes a value-check input: make the Go statements that fire it queue a re-check, then add a reasoned checkInputDBFunctions entry", name, trig))
		case strings.Join(known.triggers, ",") != strings.Join(trig, ","):
			problems = append(problems, fmt.Sprintf("%s now runs from triggers %v, the entry names %v: re-check the reason and update it", name, trig, known.triggers))
		case strings.TrimSpace(known.reason) == "":
			problems = append(problems, name+": entry without a reason")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	for name := range checkInputDBFunctions {
		if !seen[name] {
			problems = append(problems, name+": stale checkInputDBFunctions entry (no longer writes a check input)")
		}
	}
	// Scanner sanity: the tags-to-flags trigger must be found.
	if !seen["sync_system_flags_and_tags"] {
		problems = append(problems, "the query does not see sync_system_flags_and_tags; update the pattern")
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("database functions writing value-check inputs:\n  %s", strings.Join(problems, "\n  "))
	}
}

// checkInputFKParentExceptions are referenced tables whose foreign-key
// actions change a check input although the Go guard does not watch the
// statement that fires them, keyed "<referenced table>"; each needs a
// reason.
var checkInputFKParentExceptions = map[string]string{
	"users": "a deleted user takes all of their activities along (activities.user_id cascades); no checked activity remains",
	"tags":  "a deleted tag drops its activity_tags links by cascade; the junction-delete trigger skips cascaded deletes (trigger depth > 1, the tag row is gone), so no modifier flag changes",
}

// TestValueCheckInputFKActionsAreKnown inventories the foreign-key actions
// (ON DELETE/UPDATE CASCADE, SET NULL, SET DEFAULT) that change a check
// input: a check-input column of activities, or a row of a checkInputTables
// table. A DELETE (UPDATE) of the referenced table then writes the input
// without any statement naming it, so the referenced table must be one the
// Go guard watches for that statement (activities, or a checkInputTables
// entry whose ops include it), or a reasoned exception.
func TestValueCheckInputFKActionsAreKnown(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	rows, err := pool.Query(ctx, `
		SELECT c.conname, src.relname, ref.relname, c.confdeltype::text, c.confupdtype::text,
		       ARRAY(SELECT a.attname::text FROM unnest(c.conkey) k
		             JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k)
		  FROM pg_constraint c
		  JOIN pg_class src ON src.oid = c.conrelid
		  JOIN pg_namespace n ON n.oid = src.relnamespace AND n.nspname = 'public'
		  JOIN pg_class ref ON ref.oid = c.confrelid
		 WHERE c.contype = 'f'
		   AND (c.confdeltype IN ('c', 'n', 'd') OR c.confupdtype IN ('c', 'n', 'd'))
		 ORDER BY src.relname, c.conname`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	inputCols := checkInputActivityColumns()
	watched := func(table, op string) bool {
		if table == "activities" {
			return op == "DELETE" // DELETE FROM activities is a check-input write
		}
		return checkInputTableOp(table, op)
	}
	var problems []string
	usedExceptions := map[string]bool{}
	sawDevices := false
	for rows.Next() {
		var name, src, ref, del, upd string
		var cols []string
		if err := rows.Scan(&name, &src, &ref, &del, &upd, &cols); err != nil {
			t.Fatalf("scan: %v", err)
		}
		input := false
		if src == "activities" {
			for _, c := range cols {
				input = input || slices.Contains(inputCols, c)
			}
		} else {
			_, input = checkInputTables[src]
		}
		if !input {
			continue
		}
		for _, a := range []struct{ action, op string }{{del, "DELETE"}, {upd, "UPDATE"}} {
			if !strings.ContainsAny(a.action, "cnd") || watched(ref, a.op) {
				continue
			}
			if reason, ok := checkInputFKParentExceptions[ref]; ok && strings.TrimSpace(reason) != "" {
				usedExceptions[ref] = true
				continue
			}
			problems = append(problems, fmt.Sprintf("%s.%v (%s) changes on %s of %s, which the Go guard does not watch: add %s %s to checkInputTables or a reasoned checkInputFKParentExceptions entry",
				src, cols, name, a.op, ref, a.op, ref))
		}
		if src == "activities" && ref == "devices" && slices.Contains(cols, "recording_device_id") {
			sawDevices = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	for ref := range checkInputFKParentExceptions {
		if !usedExceptions[ref] {
			problems = append(problems, ref+": stale checkInputFKParentExceptions entry")
		}
	}
	// Scanner sanity: the recording device reference must be found.
	if !sawDevices {
		problems = append(problems, "the query does not see activities.recording_device_id -> devices; update it")
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("foreign-key actions on value-check inputs:\n  %s", strings.Join(problems, "\n  "))
	}
}
