package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Deleting equipment, a part or a service keeps the account's documents and
// only clears the link. The old schema (down migration) deleted them with
// their subject; the same steps there serve as the negative control.
func TestMigration_GearDocumentsAccountOwned(t *testing.T) {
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
	id := func(sql string, args ...any) string {
		t.Helper()
		var out string
		if err := tx.QueryRow(ctx, sql, args...).Scan(&out); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return out
	}
	user := uuid.NewString()
	run("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", user, "docs_"+user[:8], user+"@example.com")
	document := func(column, subject string) string {
		t.Helper()
		return id(`INSERT INTO gear_documents(user_id,`+column+`,doc_type,original_filename,content_type,file_size_bytes)
 VALUES($1,$2,'receipt','receipt.pdf','application/pdf',1) RETURNING id`, user, subject)
	}
	// subjects creates equipment with a part and a service and attaches one
	// receipt to each of them.
	subjects := func() (gear, part, service string, docs []string) {
		t.Helper()
		gear = id(`INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Touring','bike','bike') RETURNING id`, user)
		part = id(`INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Chain','chain') RETURNING id`, gear)
		service = id(`INSERT INTO gear_service_events(component_id) VALUES($1) RETURNING id`, part)
		return gear, part, service, []string{document("gear_id", gear), document("component_id", part), document("service_event_id", service)}
	}
	remaining := func(docs []string) int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM gear_documents WHERE id=ANY($1::uuid[])`, docs).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	remove := func(gear, part, service string) {
		t.Helper()
		run(`DELETE FROM gear_service_events WHERE id=$1`, service)
		run(`DELETE FROM gear_components WHERE id=$1`, part)
		run(`DELETE FROM gear WHERE id=$1`, gear)
	}

	gear, part, service, docs := subjects()
	remove(gear, part, service)
	if n := remaining(docs); n != len(docs) {
		t.Fatalf("documents after deleting their subjects: %d of %d", n, len(docs))
	}
	var linked int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM gear_documents WHERE id=ANY($1::uuid[])
 AND (gear_id IS NOT NULL OR component_id IS NOT NULL OR service_event_id IS NOT NULL)`, docs).Scan(&linked); err != nil || linked != 0 {
		t.Fatalf("documents still linked: %d %v", linked, err)
	}
	// A document can belong to the account alone.
	run(`INSERT INTO gear_documents(user_id,doc_type,original_filename,content_type,file_size_bytes) VALUES($1,'invoice','a.pdf','application/pdf',1)`, user)

	// Negative control: the old schema deletes documents with their subject
	// and refuses a document without one.
	run(readMigrationSQL(t, "*_gear_documents_account_owned.down.sql"))
	if n := remaining(docs); n != len(docs) {
		t.Fatalf("down migration dropped documents: %d of %d", n, len(docs))
	}
	gear, part, service, old := subjects()
	remove(gear, part, service)
	if n := remaining(old); n != 0 {
		t.Fatalf("old schema kept %d documents of deleted subjects", n)
	}
	run("SAVEPOINT orphan")
	if _, err := tx.Exec(ctx, `INSERT INTO gear_documents(user_id,doc_type,original_filename,content_type,file_size_bytes) VALUES($1,'invoice','b.pdf','application/pdf',1)`, user); err == nil {
		t.Fatal("old schema accepted a document without subject")
	}
	run("ROLLBACK TO orphan")

	run(readMigrationSQL(t, "*_gear_documents_account_owned.up.sql"))
	gear, part, service, docs = subjects()
	remove(gear, part, service)
	if n := remaining(docs); n != len(docs) {
		t.Fatalf("documents after up again: %d of %d", n, len(docs))
	}
}
