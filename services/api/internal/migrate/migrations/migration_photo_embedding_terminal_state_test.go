package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func readPhotoEmbeddingTerminalMigration(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("*_photo_embedding_terminal_state." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMigration_PhotoEmbeddingTerminalState_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	schema := "photo_terminal_" + uuid.NewString()[:8]
	for _, sql := range []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
		`CREATE TABLE activity_photos (id uuid PRIMARY KEY, clip_embedding text)`,
		`CREATE TABLE enrichment_errors (error_message text)`,
		`INSERT INTO enrichment_errors VALUES ('legacy activity marker')`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	id, file := uuid.NewString(), uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO activity_photos(id) VALUES($1)`, id); err != nil {
		t.Fatal(err)
	}
	up, down := readPhotoEmbeddingTerminalMigration(t, "up"), readPhotoEmbeddingTerminalMigration(t, "down")
	for _, sql := range []string{up, down, up} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []string{
		`clip_embedding_error='embedding_failed'`,
		`clip_embedding_error_file_id='` + file + `'`,
		`clip_embedding_error_file_updated_at=now()`,
		`clip_embedding_error='free-form error', clip_embedding_error_file_id='` + file + `', clip_embedding_error_file_updated_at=now()`,
	} {
		if _, err := tx.Exec(ctx, `SAVEPOINT invalid_state`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE activity_photos SET `+invalid+` WHERE id=$1`, id); err == nil {
			t.Fatalf("accepted partial/unknown state: %s", invalid)
		}
		if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT invalid_state`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE activity_photos SET clip_embedding_error='embedding_failed',clip_embedding_error_file_id=$2,clip_embedding_error_file_updated_at='2026-01-01T00:00:00.123456Z' WHERE id=$1`, id, file); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT invalid_embedding`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE activity_photos SET clip_embedding='synthetic vector' WHERE id=$1`, id); err == nil {
		t.Fatal("failed photo accepted an embedding without clearing marker")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT invalid_embedding`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var photos, legacy int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM activity_photos`).Scan(&photos); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM enrichment_errors WHERE error_message='legacy activity marker'`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if photos != 1 || legacy != 1 {
		t.Fatalf("downgrade changed source records: photos=%d legacy=%d", photos, legacy)
	}
}
