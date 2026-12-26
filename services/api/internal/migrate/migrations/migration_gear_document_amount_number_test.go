package migrations_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Without the constraint the column stores NaN; the migration clears only
// such amounts and rejects new ones.
func TestMigration_GearDocumentAmountNumber(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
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
	migrate := func(direction string) {
		t.Helper()
		files, err := filepath.Glob("*_gear_document_amount_number." + direction + ".sql")
		if err != nil || len(files) != 1 {
			t.Fatalf("migration files: %v, %v", files, err)
		}
		sql, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		run(string(sql))
	}
	user := uuid.NewString()
	run("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", user, "amount_"+user[:8], user+"@example.com")
	const insert = `INSERT INTO gear_documents(user_id,doc_type,title,original_filename,content_type,file_size_bytes,document_amount,document_currency)
 VALUES($1,'receipt',$2,'receipt.pdf','application/pdf',1,$3::text::numeric,'EUR')`

	migrate("down")
	run(insert, user, "not a number", "NaN")
	run(insert, user, "priced", "12.50")
	run(insert, user, "free", "0")
	run(insert, user, "unknown", nil)
	migrate("up")

	rows, err := tx.Query(ctx, `SELECT title, coalesce(document_amount::text,'') FROM gear_documents WHERE user_id=$1`, user)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var title, amount string
		if err := rows.Scan(&title, &amount); err != nil {
			t.Fatal(err)
		}
		got[title] = amount
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"not a number": "", "priced": "12.50", "free": "0.00", "unknown": ""}
	for title, amount := range want {
		if stored, ok := got[title]; !ok || stored != amount {
			t.Errorf("%s: amount %q, stored %t, want %q", title, stored, ok, amount)
		}
	}
	_, err = tx.Exec(ctx, insert, user, "rejected", "NaN")
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" || pgErr.ConstraintName != "gear_documents_amount_number" {
		t.Fatalf("insert of NaN: %v", err)
	}
}
