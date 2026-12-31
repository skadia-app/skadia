package migrate

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// An account runs the functions for recording groups that its imports and
// merges call. They work with its rights: called with the account, group
// or recordings of somebody else, or without an account, they change nothing.
func TestMigration_RecordingFunctionRights_OwnRowsOnly(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	// Each account has a group of its first activity and a second recording
	// that is left out of something: totals for the owner, load for the other.
	second := map[string]string{owner: uuid.NewString(), other: uuid.NewString()}
	for account, recording := range second {
		execRuleSQL(t, tx, `UPDATE activities SET sport_type_is_manual=true WHERE id=$1`, account)
		execRuleSQL(t, tx, `INSERT INTO activities (id,user_id,sport_type,started_at,sport_type_is_manual,exclude_from_totals,exclude_from_load)
            VALUES ($1,$2,'cycling',now(),true,$3,NOT $3)`, recording, account, account == owner)
		execRuleSQL(t, tx, `INSERT INTO recording_groups (id,user_id,primary_activity_id,sport_type) VALUES ($1,$1,$1,'cycling')`, account)
		execRuleSQL(t, tx, `INSERT INTO recording_group_members (group_id,activity_id) VALUES ($1,$1),($1,$2)`, account, recording)
	}
	state := func(account string) (choice string, matched int, totals, load bool, noted int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT g.sport_choice,
                (SELECT count(*) FROM recording_group_members m WHERE m.group_id=g.id AND m.sport_sync='matched' AND m.sport_baseline IS NOT NULL),
                a.exclude_from_totals, a.exclude_from_load,
                (SELECT count(*) FROM counting_companion_changes c WHERE c.activity_id=a.id)
            FROM recording_groups g JOIN activities a ON a.id=g.primary_activity_id WHERE g.id=$1`, account).Scan(&choice, &matched, &totals, &load, &noted); err != nil {
			t.Fatal(err)
		}
		return
	}
	untouched := func(step, account string) {
		t.Helper()
		if choice, matched, totals, load, noted := state(account); choice != "auto" || matched != 0 || totals || load || noted != 0 {
			t.Fatalf("%s: %s has choice %s, %d compared recordings, exclusions %t %t, %d notes", step, account, choice, matched, totals, load, noted)
		}
	}
	call := func(step, account, sql string, args ...any) {
		t.Helper()
		if err := as("skadia_account", account, func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}

	call("classify for the other account", owner, `SELECT public.classify_recording_group_sports($1, ARRAY[$1]::uuid[])`, other)
	call("carry for the other account", owner, `SELECT public.counting_carry_exclusions($1, $1, ARRAY[$2]::uuid[])`, other, second[other])
	untouched("calls for the other account", owner)
	untouched("calls for the other account", other)

	call("classify without an account", "", `SELECT public.classify_recording_group_sports(NULL, NULL)`)
	call("carry without an account", "", `SELECT public.counting_carry_exclusions($1, $1, ARRAY[$2]::uuid[])`, owner, second[owner])
	untouched("calls without an account", owner)
	untouched("calls without an account", other)

	call("classify all groups", owner, `SELECT public.classify_recording_group_sports(NULL, NULL)`)
	call("carry from both accounts", owner, `SELECT public.counting_carry_exclusions($1, $1, $2::uuid[])`, owner, []string{second[owner], second[other]})
	if choice, matched, totals, load, noted := state(owner); choice != "chosen" || matched != 2 || !totals || load || noted != 1 {
		t.Fatalf("own account: choice %s, %d compared recordings, exclusions %t %t, %d notes", choice, matched, totals, load, noted)
	}
	untouched("calls for the own account", other)

	for _, account := range []string{owner, ""} {
		var snapshot string
		if err := as("skadia_account", account, func(sp pgx.Tx) error {
			return sp.QueryRow(ctx, `SELECT public.recording_sport_snapshot('cycling','',true,false)::text`).Scan(&snapshot)
		}); err != nil || snapshot != `["cycling", null, true, false]` {
			t.Fatalf("sport snapshot for account %q: %s, %v", account, snapshot, err)
		}
	}
}
