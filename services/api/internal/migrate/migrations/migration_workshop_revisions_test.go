package migrations_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const workshopRevisionUserSQL = `INSERT INTO users (id,username,email,email_verified,registration_source)
 VALUES ($1,$2,$3,true,'test')`

func TestMigration_WorkshopRevisions_Sources(t *testing.T) {
	ctx := t.Context()
	pool := migrationTestPool(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, other} {
		exec(workshopRevisionUserSQL, id, "rev_"+id[:8], id+"@example.com")
	}
	exec(`SELECT set_config('app.current_user_id',$1,true)`, owner)
	exec(`SET CONSTRAINTS workshop_flush_revisions IMMEDIATE`)
	exec(`INSERT INTO activities(user_id,sport_type,started_at) VALUES($1,'cycling',now())`, owner)
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&count); err != nil || count != 0 {
		t.Fatalf("activity created workshop account: %d, %v", count, err)
	}
	exec(`INSERT INTO workshop_accounts(user_id) VALUES($1),($2)`, owner, other)
	var revision int64
	check := func(change bool, sql string, args ...any) {
		t.Helper()
		exec(sql, args...)
		if change {
			revision++
		}
		var actual, unaffected int64
		if err := tx.QueryRow(ctx, `SELECT a.revision,b.revision FROM workshop_accounts a, workshop_accounts b
 WHERE a.user_id=$1 AND b.user_id=$2`, owner, other).Scan(&actual, &unaffected); err != nil {
			t.Fatal(err)
		}
		if actual != revision || unaffected != 0 {
			t.Fatalf("%s: revisions %d/%d, want %d/0", sql, actual, unaffected, revision)
		}
	}
	gear, part, activity, rule, rotation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	check(true, `INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Road','bike','bike')`, gear, owner)
	check(true, `INSERT INTO gear_components(id,gear_id,name,type) VALUES($1,$2,'Wheel','wheel')`, part, gear)
	check(true, `INSERT INTO component_assignments(component_id,gear_id) VALUES($1,$2)`, part, gear)
	check(true, `INSERT INTO gear_component_swap_events(user_id,gear_id,slot_key,new_component_id,swap_date)
 VALUES($1,$2,'rear',$3,now())`, owner, gear, part)
	check(true, `INSERT INTO gear_service_intervals(component_id,name,interval_type,metric_key,interval_value)
 VALUES($1,'Inspect','distance_m','distance_m',500)`, part)
	check(true, `INSERT INTO gear_service_events(component_id,cost) VALUES($1,9)`, part)
	check(true, `UPDATE gear_service_events SET cost=NULL WHERE component_id=$1`, part)
	check(true, `INSERT INTO gear_documents(user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes)
 VALUES($1,$2,'receipt','receipt.pdf','application/pdf',42)`, owner, gear)
	check(true, `INSERT INTO bike_setups(gear_id,name) VALUES($1,'Tour')`, gear)
	check(true, `INSERT INTO chain_rotation_groups(id,user_id,gear_id,name) VALUES($1,$2,$3,'Road')`, rotation, owner, gear)
	check(true, `INSERT INTO chain_rotation_members(group_id,component_id,position) VALUES($1,$2,1)`, rotation, part)
	check(true, `INSERT INTO gear_schema_definitions(user_id,type_key,definition) VALUES($1,'custom.tour','{}')`, owner)
	check(true, `INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'cycling',now())`, activity, owner)
	check(true, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id) VALUES($1,$2,$3)`, owner, activity, gear)
	check(true, `UPDATE activity_gear_assignments SET distance_m_override=42 WHERE activity_id=$1`, activity)
	check(false, `UPDATE activities SET distance_m=distance_m WHERE id=$1`, activity)
	// Previews show the activity title.
	check(true, `UPDATE activities SET title='Ride' WHERE id=$1`, activity)
	check(true, `UPDATE activities SET lift_ascent_m=12 WHERE id=$1`, activity)
	check(true, `UPDATE activities SET moving_time_s=30 WHERE id=$1`, activity)
	check(true, `UPDATE activities SET elapsed_time_s=60 WHERE id=$1`, activity)
	check(true, `UPDATE activities SET timer_time_s=45 WHERE id=$1`, activity)
	check(true, `UPDATE activities SET exclude_from_gear=true WHERE id=$1`, activity)
	check(false, `UPDATE activities SET exclude_from_load=true WHERE id=$1`, activity)
	check(true, `UPDATE activities SET is_group_secondary=true WHERE id=$1`, activity)
	check(true, `UPDATE activities SET parent_id=(SELECT id FROM activities WHERE user_id=$2 AND id<>$1) WHERE id=$1`, activity, owner)
	check(true, `UPDATE activities SET rule_pending_gear_ids=ARRAY[$1::uuid] WHERE id=$2`, gear, activity)
	check(true, `UPDATE activities SET rule_pending_gear_ids='{}' WHERE id=$1`, activity)
	check(true, `UPDATE activities SET rule_unavailable_sources='{processing}' WHERE id=$1`, activity)
	check(true, `INSERT INTO automation_rules(id,user_id,name,conditions,actions) VALUES($1,$2,'Assign','[]',$3)`,
		rule, owner, `[{"action":"set_gear","params":{"gear_id":"`+gear+`"}}]`)
	check(true, `UPDATE automation_rules SET is_active=false WHERE id=$1`, rule)
	check(true, `INSERT INTO gear_rule_action_state(user_id,rule_id,gear_id,last_signature) VALUES($1,$2,$3,'initial')`, owner, rule, gear)
	check(true, `INSERT INTO background_jobs(user_id,job_type) VALUES($1,'rule_apply')`, owner)
	check(false, `UPDATE background_jobs SET progress_current=2 WHERE user_id=$1`, owner)
	check(true, `UPDATE background_jobs SET status='failed' WHERE user_id=$1`, owner)
	check(true, `DELETE FROM gear_service_events WHERE component_id=$1`, part)
	check(true, `DELETE FROM gear_schema_definitions WHERE user_id=$1`, owner)
	check(false, `UPDATE workshop_accounts SET taken_over_at=now() WHERE user_id=$1`, owner)
	exec(`SELECT set_config('skadia.workshop_projection_owner',$1,true)`, owner)
	check(true, `UPDATE gear SET name='Tour' WHERE id=$1`, gear)

	exec(`SET CONSTRAINTS workshop_flush_revisions DEFERRED`)
	exec(`SAVEPOINT edit`)
	exec(`DELETE FROM gear WHERE id=$1`, gear)
	exec(`ROLLBACK TO SAVEPOINT edit`)
	check(false, `SET CONSTRAINTS workshop_flush_revisions IMMEDIATE`)
	exec(`SET CONSTRAINTS workshop_flush_revisions DEFERRED`)
	exec(`DELETE FROM gear WHERE id=$1`, gear)
	check(true, `SET CONSTRAINTS workshop_flush_revisions IMMEDIATE`)
	exec(`SET CONSTRAINTS workshop_flush_revisions DEFERRED`)
	exec(`DELETE FROM users WHERE id=$1`, owner)
	exec(`SET CONSTRAINTS workshop_flush_revisions IMMEDIATE`)
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM workshop_accounts WHERE user_id=$1)
 + (SELECT count(*) FROM workshop_invalidations WHERE user_id=$1)`, owner).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rows after account deletion: %d, %v", count, err)
	}
}

func TestMigration_WorkshopRevisions_ConcurrentWriters(t *testing.T) {
	ctx := t.Context()
	pool := migrationTestPool(t)
	owner := uuid.NewString()
	if _, err := pool.Exec(ctx, workshopRevisionUserSQL, owner, "rev_"+owner[:8], owner+"@example.com"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, owner); err != nil {
			t.Error(err)
		}
	}()
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='2s'`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	activityWriter := begin()
	defer activityWriter.Rollback(ctx)
	if _, err := activityWriter.Exec(ctx, `INSERT INTO activities(user_id,sport_type,started_at)
 SELECT $1,'cycling',now() + n * interval '1 minute' FROM generate_series(1,100) n`, owner); err != nil {
		t.Fatal(err)
	}
	// A preview starts while the source change is still uncommitted.
	if _, err := pool.Exec(ctx, `INSERT INTO workshop_accounts(user_id) VALUES($1)`, owner); err != nil {
		t.Fatal(err)
	}
	ruleWriter := begin()
	defer ruleWriter.Rollback(ctx)
	if _, err := ruleWriter.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := ruleWriter.Exec(ctx, `INSERT INTO automation_rules(user_id,name,conditions,actions)
 VALUES($1,'New assignment','[]','[]')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := activityWriter.Exec(ctx, `UPDATE activities SET distance_m=123 WHERE user_id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	if err := activityWriter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ruleWriter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var revision int64
	var pending int
	if err := pool.QueryRow(ctx, `SELECT revision,(SELECT count(*) FROM workshop_invalidations WHERE user_id=$1)
 FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&revision, &pending); err != nil || revision != 2 || pending != 0 {
		t.Fatalf("two commits: revision=%d, pending=%d, err=%v", revision, pending, err)
	}

	var gear string
	if err := pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Tour','bike','bike') RETURNING id`, owner).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	confirmation, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		t.Fatal(err)
	}
	defer confirmation.Rollback(ctx)
	if err := confirmation.QueryRow(ctx, `SELECT revision FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,gear_id,activity_id)
 SELECT $1,$2,id FROM activities WHERE user_id=$1`, owner, gear); err != nil {
		t.Fatal(err)
	}
	_, err = confirmation.Exec(ctx, `SELECT revision FROM workshop_accounts WHERE user_id=$1 FOR UPDATE`, owner)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "40001" {
		t.Fatalf("stale confirmation lock: %v", err)
	}
}

// Requests write activities under a role without access to accounts or the
// queue. The revision still advances, for the own account only.
func TestMigration_WorkshopRevisions_RequestRole(t *testing.T) {
	ctx := t.Context()
	pool := migrationTestPool(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, other} {
		exec(workshopRevisionUserSQL, id, "rev_"+id[:8], id+"@example.com")
	}
	exec(`INSERT INTO workshop_accounts(user_id) VALUES($1),($2)`, owner, other)
	activity := uuid.NewString()
	exec(`SAVEPOINT request`)
	for i, write := range []string{
		`INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'cycling',now())`,
		`UPDATE activities SET moving_time_s=30 WHERE id=$1 AND user_id=$2`,
		`DELETE FROM activities WHERE id=$1 AND user_id=$2`,
	} {
		testdb.SetRequestAccount(t, tx, owner)
		exec(write, activity, owner)
		exec(`SET CONSTRAINTS workshop_flush_revisions IMMEDIATE`)
		exec(`SET CONSTRAINTS workshop_flush_revisions DEFERRED`)
		exec(`RESET ROLE`)
		var own, foreign int
		if err := tx.QueryRow(ctx, `SELECT a.revision,b.revision FROM workshop_accounts a, workshop_accounts b
 WHERE a.user_id=$1 AND b.user_id=$2`, owner, other).Scan(&own, &foreign); err != nil || own != i+1 || foreign != 0 {
			t.Fatalf("%s: revisions %d/%d, want %d/0, err=%v", write, own, foreign, i+1, err)
		}
	}
	for _, sql := range []string{
		`SELECT workshop_invalidate(ARRAY[$1::uuid])`,
		`INSERT INTO workshop_invalidations(user_id) VALUES($1)`,
		`UPDATE workshop_accounts SET revision=revision+1 WHERE user_id=$1`,
	} {
		testdb.SetRequestAccount(t, tx, owner)
		_, err := tx.Exec(ctx, sql, other)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
			t.Fatalf("%s as request role: %v", sql, err)
		}
		exec(`ROLLBACK TO SAVEPOINT request`)
	}
}

func TestMigration_WorkshopRevisions_Downgrade(t *testing.T) {
	ctx := t.Context()
	pool := migrationTestPool(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner := uuid.NewString()
	if _, err := tx.Exec(ctx, workshopRevisionUserSQL, owner, "rev_"+owner[:8], owner+"@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workshop_accounts(user_id) VALUES($1)`, owner); err != nil {
		t.Fatal(err)
	}
	for i, direction := range []string{"down", "up"} {
		if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_revisions."+direction+".sql")); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Tour','bike','bike')`, owner); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
			t.Fatal(err)
		}
		var got int
		if err := tx.QueryRow(ctx, `SELECT revision FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&got); err != nil || got != i {
			t.Fatalf("%s: revision=%d, want %d, err=%v", direction, got, i, err)
		}
	}
}
