package migrations_test

import (
	"testing"

	"github.com/google/uuid"
)

func TestMigration_RecordingGroupSports_DownUp(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "recording_group_sports")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, down)
	checkCountingSQL(t, tx, `SELECT NOT EXISTS(SELECT FROM information_schema.columns WHERE table_schema='public'
   AND (table_name='recording_groups' AND column_name LIKE 'sport_%' AND column_name<>'sport_type'
     OR table_name='recording_group_members' AND column_name LIKE 'sport_%'))`)
	user := recordingsViewUser(t, tx)
	type group struct{ id, first, second string }
	seed := func() group {
		g := group{uuid.NewString(), recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)}
		recordingsViewExec(t, tx, `UPDATE activities SET sport_type_is_manual=true WHERE id IN ($1,$2)`, g.first, g.second)
		recordingsViewExec(t, tx, `INSERT INTO recording_groups(id,user_id,sport_type) VALUES($1,$2,'cycling')`, g.id, user)
		recordingsViewExec(t, tx, `INSERT INTO recording_group_members(group_id,activity_id) VALUES($1,$2),($1,$3)`, g.id, g.first, g.second)
		return g
	}
	chosen, legacy, pending, other, containers := seed(), seed(), seed(), seed(), seed()
	recordingsViewExec(t, tx, `UPDATE activities SET sport_type_is_manual=NULL WHERE id=$1`, legacy.first)
	recordingsViewExec(t, tx, `UPDATE activities SET sport_conflict_pending=true WHERE id=$1`, pending.second)
	recordingsViewExec(t, tx, `UPDATE activities SET sub_type='road' WHERE id=$1`, other.second)
	recordingsViewExec(t, tx, `UPDATE activities SET sport_type='multisport' WHERE id IN ($1,$2)`, containers.first, containers.second)
	// An older fusion also linked its sources through parent_id. A
	// conflicting source is comparable, unlike a multisport leg.
	fused := seed()
	recordingsViewExec(t, tx, "SET LOCAL skadia.skip_rgm_cleanup = 'true'")
	recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships(merged_id,source_id,field_key,user_id)
		VALUES($1,$2,'gps',$3)`, fused.first, fused.second, user)
	recordingsViewExec(t, tx, `UPDATE activities SET parent_id=$1, sport_type='running' WHERE id=$2`, fused.first, fused.second)
	recordingsViewExec(t, tx, "SET CONSTRAINTS ALL IMMEDIATE")
	recordingsViewExec(t, tx, up)
	checkCountingSQL(t, tx, `SELECT sport_choice='chosen' AND sport_type='cycling' FROM recording_groups WHERE id=$1`, chosen.id)
	checkCountingSQL(t, tx, `SELECT bool_and(sport_sync='matched' AND NOT sport_from_rule
   AND sport_baseline IS NOT DISTINCT FROM '["cycling",null,false,false]'::jsonb) FROM recording_group_members WHERE group_id=$1`, chosen.id)
	checkCountingSQL(t, tx, `SELECT count(*)=10 AND bool_and(g.sport_type IS NULL AND g.sport_choice='auto' AND m.sport_sync='new' AND m.sport_baseline IS NULL)
   FROM recording_groups g JOIN recording_group_members m ON m.group_id=g.id WHERE g.user_id=$1 AND g.id<>$2`, user, chosen.id)
	checkCountingSQL(t, tx, `SELECT sub_type='road' FROM activities WHERE id=$1`, other.second)
	checkCountingSQL(t, tx, `SELECT sport_conflict_pending FROM activities WHERE id=$1`, pending.second)
	checkCountingSQL(t, tx, `SELECT has_column_privilege(skadia_db_role('skadia_readonly'),'recording_group_members','activity_id','SELECT')
   AND NOT has_column_privilege(skadia_db_role('skadia_readonly'),'recording_group_members','sport_sync','SELECT')
   AND NOT has_column_privilege(skadia_db_role('skadia_readonly'),'recording_group_members','sport_baseline','SELECT')`)
	for _, role := range []string{"skadia_request", "skadia_readonly", "skadia_sql_agent", "skadia_tiles"} {
		checkCountingSQL(t, tx, `SELECT NOT has_column_privilege(skadia_db_role($1),'recording_groups','sport_choice','SELECT,UPDATE')
      AND NOT has_function_privilege(skadia_db_role($1),'public.classify_recording_group_sports(uuid,uuid[])','EXECUTE')`, role)
	}
}

func TestMigration_RecordingGroupSports_Membership(t *testing.T) {
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	a, b, c := recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)
	group := uuid.NewString()
	recordingsViewExec(t, tx, `INSERT INTO recording_groups(id,user_id) VALUES($1,$2)`, group, user)
	recordingsViewExec(t, tx, `INSERT INTO recording_group_members(group_id,activity_id) VALUES($1,$2),($1,$3)`, group, a, b)
	recordingsViewExec(t, tx, "SET CONSTRAINTS ALL IMMEDIATE")
	reopen := func() {
		recordingsViewExec(t, tx, `UPDATE recording_group_members SET sport_sync='open' WHERE activity_id=$1`, a)
	}
	checkNew := func() {
		checkCountingSQL(t, tx, `SELECT sport_sync='new' FROM recording_group_members WHERE activity_id=$1`, a)
	}
	reopen()
	recordingsViewExec(t, tx, `INSERT INTO recording_group_members(group_id,activity_id) VALUES($1,$2)`, group, c)
	checkNew()
	reopen()
	countingRole(t, tx, "skadia_request", user)
	recordingsViewExec(t, tx, `DELETE FROM recording_group_members WHERE activity_id=$1`, c)
	recordingsViewExec(t, tx, "RESET ROLE")
	checkNew()
}

func TestMigration_RecordingGroupSports_LegacyWrite(t *testing.T) {
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	edited := recordingsViewActivity(t, tx, user, nil)
	other := recordingsViewActivity(t, tx, user, nil)
	foreign := recordingsViewActivity(t, tx, recordingsViewUser(t, tx), nil)
	group := uuid.NewString()
	recordingsViewExec(t, tx, `INSERT INTO recording_groups(id,user_id) VALUES($1,$2)`, group, user)
	recordingsViewExec(t, tx, `INSERT INTO recording_group_members(group_id,activity_id,sport_from_rule,sport_baseline)
		VALUES ($1,$2,true,'["cycling",null,true,false]'),($1,$3,true,NULL),($1,$4,true,NULL)`, group, edited, other, foreign)
	// A repeated confirmation must preserve the marker. Never use an activity
	// from a different account to decide whether a recording has changed.
	for range 2 {
		recordingsViewExec(t, tx, `UPDATE recording_groups SET sport_type='cycling' WHERE id=$1`, group)
		checkCountingSQL(t, tx, `SELECT NOT sport_from_rule AND sport_baseline='[]'::jsonb
			FROM recording_group_members WHERE activity_id=$1`, edited)
		checkCountingSQL(t, tx, `SELECT NOT sport_from_rule AND sport_baseline='["cycling",null,false,false]'::jsonb
			FROM recording_group_members WHERE activity_id=$1`, other)
		checkCountingSQL(t, tx, `SELECT sport_from_rule AND sport_baseline IS NULL
			FROM recording_group_members WHERE activity_id=$1`, foreign)
	}
}
