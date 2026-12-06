package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func readDevicesSerialFamilyMigration(t *testing.T, suffix string) string {
	t.Helper()
	matches, err := filepath.Glob("*_devices_serial_manufacturer_family." + suffix + ".sql")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected 1 devices_serial_manufacturer_family %s file, got %v", suffix, matches)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read %s: %v", matches[0], err)
	}
	return string(b)
}

// devicesSerialFamilySandbox opens a transaction with a private schema that
// holds a structural copy of devices in its pre-migration state (old serial
// index, no family function) and puts that schema first on the search_path.
// The up/down SQL then resolves devices, idx_devices_serial and the family
// function inside the sandbox, so the shared test database's devices table is
// neither locked nor modified. Everything is rolled back at cleanup.
func devicesSerialFamilySandbox(t *testing.T) (context.Context, pgx.Tx, string) {
	t.Helper()
	pool := migrationTestPool(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })

	schema := "mig_dev_family_" + uuid.NewString()[:8]
	for _, stmt := range []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
		`CREATE TABLE ` + schema + `.devices (LIKE public.devices INCLUDING DEFAULTS INCLUDING CONSTRAINTS)`,
		`CREATE UNIQUE INDEX idx_devices_serial ON ` + schema + `.devices (user_id, type, serial_number)
			WHERE serial_number IS NOT NULL`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("sandbox setup %q: %v", stmt, err)
		}
	}
	return ctx, tx, schema
}

func execSavepoint(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	if _, err := tx.Exec(ctx, `SAVEPOINT s`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT s`)
		return err
	}
	_, err := tx.Exec(ctx, `RELEASE SAVEPOINT s`)
	return err
}

func sandboxIndexDef(t *testing.T, ctx context.Context, tx pgx.Tx, schema string) string {
	t.Helper()
	var def string
	if err := tx.QueryRow(ctx,
		`SELECT pg_get_indexdef(($1 || '.idx_devices_serial')::regclass)`, schema).Scan(&def); err != nil {
		t.Fatalf("read sandbox index: %v", err)
	}
	return def
}

func TestMigration_DevicesSerialManufacturerFamily_FamilyMapping(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	ids := []*int{nil}
	for _, v := range []int{-2, -1, 0, 1, 2, 7, 13, 14, 15, 32, 89, 255, 65534, 65535} {
		ids = append(ids, new(v))
	}
	for _, in := range ids {
		var got int
		if err := pool.QueryRow(ctx, `SELECT public.skadia_device_manufacturer_family($1::integer)`, in).Scan(&got); err != nil {
			t.Fatalf("family(%v): %v", in, err)
		}
		// The Go mirror treats "absent" as 0, like the importer does.
		goIn := 0
		if in != nil {
			goIn = *in
		}
		if want := model.DeviceManufacturerFamily(goIn); got != want {
			t.Errorf("SQL family(%v) = %d, Go DeviceManufacturerFamily = %d", in, got, want)
		}
	}

	// The applied index in the real schema carries the family key.
	var def string
	if err := pool.QueryRow(ctx,
		`SELECT pg_get_indexdef('public.idx_devices_serial'::regclass)`).Scan(&def); err != nil {
		t.Fatalf("read index: %v", err)
	}
	if !strings.Contains(def, "skadia_device_manufacturer_family(manufacturer_id)") {
		t.Fatalf("idx_devices_serial = %s, want manufacturer family key", def)
	}
}

func TestMigration_DevicesSerialManufacturerFamily_IndexScopesSerial(t *testing.T) {
	ctx, tx, schema := devicesSerialFamilySandbox(t)
	if _, err := tx.Exec(ctx, readDevicesSerialFamilyMigration(t, "up")); err != nil {
		t.Fatalf("apply up in sandbox: %v", err)
	}

	userID := uuid.NewString()
	insert := func(mfrID int) error {
		return execSavepoint(ctx, tx,
			`INSERT INTO devices (user_id, type, manufacturer_id, serial_number) VALUES ($1, 'recorder', $2, 777)`,
			userID, mfrID)
	}

	if err := insert(1); err != nil {
		t.Fatalf("insert family device: %v", err)
	}
	if err := insert(32); err != nil {
		t.Fatalf("same serial in another family must be allowed: %v", err)
	}
	for _, mfr := range []int{14, -1, 65535} {
		if err := insert(mfr); err == nil || !strings.Contains(err.Error(), "idx_devices_serial") {
			t.Errorf("manufacturer_id %d: want idx_devices_serial violation, got %v", mfr, err)
		}
	}
	if err := insert(32); err == nil || !strings.Contains(err.Error(), "idx_devices_serial") {
		t.Errorf("duplicate in same non-family manufacturer: want idx_devices_serial violation, got %v", err)
	}

	// Down refuses to restore the coarser index while cross-family rows
	// exist, and reports how many and which.
	err := execSavepoint(ctx, tx, readDevicesSerialFamilyMigration(t, "down"))
	if err == nil {
		t.Fatal("down with cross-family rows: want refusal, got nil")
	}
	for _, want := range []string{"across manufacturer families", "1 serial number group", "example device ids: "} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("down error %q does not contain %q", err.Error(), want)
		}
	}
	if def := sandboxIndexDef(t, ctx, tx, schema); !strings.Contains(def, "skadia_device_manufacturer_family") {
		t.Fatalf("index changed after refused down: %s", def)
	}
}

func TestMigration_DevicesSerialManufacturerFamily_DownRestoresIndex(t *testing.T) {
	ctx, tx, schema := devicesSerialFamilySandbox(t)
	if _, err := tx.Exec(ctx, readDevicesSerialFamilyMigration(t, "up")); err != nil {
		t.Fatalf("apply up in sandbox: %v", err)
	}
	if def := sandboxIndexDef(t, ctx, tx, schema); !strings.Contains(def, "skadia_device_manufacturer_family(manufacturer_id)") {
		t.Fatalf("up index = %s, want manufacturer family key", def)
	}

	// One family device per serial: the old key can hold these rows.
	userID := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO devices (user_id, type, manufacturer_id, serial_number)
		 VALUES ($1, 'recorder', 1, 100), ($1, 'recorder', 32, 200), ($1, 'sensor', 1, 100)`,
		userID); err != nil {
		t.Fatalf("insert devices: %v", err)
	}

	if _, err := tx.Exec(ctx, readDevicesSerialFamilyMigration(t, "down")); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	def := sandboxIndexDef(t, ctx, tx, schema)
	if !strings.Contains(def, "(user_id, type, serial_number)") || strings.Contains(def, "manufacturer") {
		t.Fatalf("down index = %s, want (user_id, type, serial_number)", def)
	}
	var fn int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM pg_proc
		 WHERE proname = 'skadia_device_manufacturer_family' AND pronamespace = $1::regnamespace`,
		schema).Scan(&fn); err != nil {
		t.Fatalf("read function: %v", err)
	}
	if fn != 0 {
		t.Fatalf("family function still present in sandbox after down")
	}
	// The real schema is untouched by the sandboxed down.
	if def := sandboxIndexDef(t, ctx, tx, "public"); !strings.Contains(def, "skadia_device_manufacturer_family(manufacturer_id)") {
		t.Fatalf("public idx_devices_serial changed by sandboxed down: %s", def)
	}

	// Up applies cleanly again on top of the restored state.
	if _, err := tx.Exec(ctx, readDevicesSerialFamilyMigration(t, "up")); err != nil {
		t.Fatalf("re-apply up: %v", err)
	}
	if def := sandboxIndexDef(t, ctx, tx, schema); !strings.Contains(def, "skadia_device_manufacturer_family(manufacturer_id)") {
		t.Fatalf("re-applied up index = %s, want manufacturer family key", def)
	}
}
