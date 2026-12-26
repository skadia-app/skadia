package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Most stored samples are compressed when the column goes.
func TestMigration_DropBodyBatteryDelta_KeepsCompressedSamples(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	read := func(direction string) string {
		files, err := filepath.Glob("*_drop_body_battery_delta." + direction + ".sql")
		if err != nil || len(files) != 1 {
			t.Fatalf("migration files %v, %v", files, err)
		}
		content, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	up, down := read("up"), read("down")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user := uuid.NewString()
	exec(down)
	exec(`INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1, $2, $3, true, 'test')`,
		user, "delta_"+user[:8], "delta_"+user[:8]+"@example.com")
	exec(`INSERT INTO health_monitoring_samples (user_id, ts, stress, body_battery, body_battery_delta) VALUES ($1, '1999-05-01T12:00:00Z', 20, 50, 7)`, user)
	var compressed int
	if err := tx.QueryRow(ctx, `SELECT count(compress_chunk(c)) FROM show_chunks('health_monitoring_samples',
		older_than => '1999-05-03T00:00:00Z'::timestamptz, newer_than => '1999-04-30T00:00:00Z'::timestamptz) c`).Scan(&compressed); err != nil || compressed != 1 {
		t.Fatalf("%d compressed chunks, %v", compressed, err)
	}
	exec(up)
	exec(up)

	var stress, battery int
	var columns int
	if err := tx.QueryRow(ctx, `SELECT stress, body_battery, (SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'health_monitoring_samples' AND column_name = 'body_battery_delta')
		FROM health_monitoring_samples WHERE user_id = $1`, user).Scan(&stress, &battery, &columns); err != nil {
		t.Fatal(err)
	}
	if stress != 20 || battery != 50 || columns != 0 {
		t.Errorf("stress %d, Body Battery %d, %d columns left", stress, battery, columns)
	}
	exec(down)
	var delta *int
	if err := tx.QueryRow(ctx, `SELECT body_battery_delta FROM health_monitoring_samples WHERE user_id = $1`, user).Scan(&delta); err != nil || delta != nil {
		t.Errorf("after down: %v, %v", delta, err)
	}
}
