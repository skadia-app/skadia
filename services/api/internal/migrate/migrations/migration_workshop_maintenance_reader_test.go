package migrations_test

import "testing"

func TestMigration_WorkshopMaintenanceReader_RoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, direction := range []string{"down", "up"} {
		if _, err = tx.Exec(ctx, readMigrationSQL(t, "*_workshop_maintenance_reader."+direction+".sql")); err != nil {
			t.Fatal(err)
		}
		var access, private bool
		err = tx.QueryRow(ctx, `SELECT has_table_privilege(r,'workshop_operations','SELECT')
 AND has_column_privilege(r,'workshop_accounts','taken_over_at','SELECT'),
 has_table_privilege(r,'workshop_requests','SELECT') OR has_column_privilege(r,'workshop_accounts','last_part_number','SELECT')
 OR has_table_privilege(public.skadia_db_role('skadia_sql_agent'),'workshop_operations','SELECT')
 FROM public.skadia_db_role('skadia_readonly') r`).Scan(&access, &private)
		if err != nil || access != (direction == "up") || private {
			t.Fatalf("%s: access=%v private=%v err=%v", direction, access, private, err)
		}
	}
}
