package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_WorkshopAssignmentReviews(t *testing.T) {
	ctx := t.Context()
	pool := testdb.OpenOwn(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner, other, act, item, foreign := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, other} {
		run("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", id, "review_"+id[:8], id+"@example.com")
	}
	run("SELECT set_config('app.current_user_id',$1,true)", owner)
	run("INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'cycling',now())", act, owner)
	run("INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Tour','bike','bike'),($3,$4,'Tour','bike','bike')", item, owner, foreign, other)
	run("SET CONSTRAINTS ALL IMMEDIATE")
	run("INSERT INTO workshop_accounts(user_id) VALUES($1)", owner)
	const insert = "INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source) VALUES($1,$2,$3,now(),'rule')"
	run(insert, owner, act, item)
	var rev int
	if err := tx.QueryRow(ctx, "SELECT revision FROM workshop_accounts WHERE user_id=$1", owner).Scan(&rev); err != nil || rev != 1 {
		t.Fatalf("revision %d: %v", rev, err)
	}
	run("SAVEPOINT invalid")
	if _, err := tx.Exec(ctx, insert, owner, act, foreign); err == nil {
		t.Fatal("accepted other owner's gear")
	}
	run("ROLLBACK TO invalid")
	// The owner foreign key holds even without the owner trigger.
	run("ALTER TABLE workshop_assignment_reviews DISABLE TRIGGER workshop_assignment_review_owner")
	if _, err := tx.Exec(ctx, insert, owner, act, foreign); err == nil {
		t.Fatal("owner key accepted other owner's gear")
	}
	run("ROLLBACK TO invalid")
	down := readMigrationSQL(t, "*_workshop_assignment_reviews.down.sql")
	if _, err := tx.Exec(ctx, down); err == nil {
		t.Fatal("lost outstanding review on downgrade")
	}
	run("ROLLBACK TO invalid")
	run("DELETE FROM users WHERE id=$1", owner)
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM workshop_assignment_reviews WHERE user_id=$1", owner).Scan(&n); err != nil || n != 0 {
		t.Fatalf("review count after deletion %d: %v", n, err)
	}
	run(down)
	run(readMigrationSQL(t, "*_workshop_assignment_reviews.up.sql"))
}
