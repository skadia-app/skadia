package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestBootstrapRoleSQL(t *testing.T) {
	for file, role := range map[string]string{
		"000111_skadia_readonly.up.sql":  "skadia_readonly",
		"000395_tile_server_role.up.sql": "skadia_tiles",
		"000411_sql_agent_role.up.sql":   "skadia_sql_agent",
	} {
		t.Run(file, func(t *testing.T) {
			raw, err := migrationFS.ReadFile("migrations/" + file)
			if err != nil {
				t.Fatal(err)
			}
			got, err := bootstrapRoleSQL(file, string(raw))
			if err != nil {
				t.Fatal(err)
			}
			for _, unsafe := range []string{"GRANT CONNECT ON DATABASE", "ALTER ROLE ", " LOGIN PASSWORD", "GRANT skadia_sql_agent TO skadia_readonly;"} {
				if strings.Contains(got, unsafe) {
					t.Errorf("legacy provisioning still present: %s", unsafe)
				}
			}
			for _, want := range []string{"CREATE ROLE " + role + " NOLOGIN;", "GRANT USAGE ON SCHEMA public TO " + role + ";", "GRANT SELECT ON"} {
				if !strings.Contains(got, want) {
					t.Errorf("missing %s", want)
				}
			}
			if _, err := bootstrapRoleSQL(file, "SELECT 1;"); err == nil {
				t.Fatal("unexpected legacy SQL accepted")
			}
		})
	}
}

func TestBootstrapRollbackRestoresOriginalConnect(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	up, err := migrationFS.ReadFile("migrations/000437_installation_roles.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("migrations/000437_installation_roles.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	measurementDown, err := os.ReadFile("migrations/000452_activity_measurement_reads.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	// The older grant mover only transfers table privileges. Undo the newer
	// column grants, on accounts and recording groups, before simulating that
	// downgrade.
	paths, err := filepath.Glob("migrations/*_workshop_maintenance_reader.down.sql")
	if err != nil || len(paths) != 1 {
		t.Fatalf("maintenance downgrade: %v %v", paths, err)
	}
	readerDown, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	receiptDownPaths, err := filepath.Glob("migrations/*_workshop_receipt_times_reader.down.sql")
	if err != nil || len(receiptDownPaths) != 1 {
		t.Fatalf("find workshop receipt times reader down migration: %v, %v", receiptDownPaths, err)
	}
	receiptDown, err := os.ReadFile(receiptDownPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	zoneDownPaths, err := filepath.Glob("migrations/*_activity_zone_profile.down.sql")
	if err != nil || len(zoneDownPaths) != 1 {
		t.Fatalf("find activity zone profile down migration: %v, %v", zoneDownPaths, err)
	}
	zoneProfileDown, err := os.ReadFile(zoneDownPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	segmentDownPaths, err := filepath.Glob("migrations/*_segments_of_counting_activities.down.sql")
	if err != nil || len(segmentDownPaths) != 1 {
		t.Fatalf("find segments of counting activities down migration: %v, %v", segmentDownPaths, err)
	}
	segmentDown, err := os.ReadFile(segmentDownPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	outingDownPaths, err := filepath.Glob("migrations/*_contribution_outings.down.sql")
	if err != nil || len(outingDownPaths) != 1 {
		t.Fatalf("find contribution outings down migration: %v, %v", outingDownPaths, err)
	}
	outingDown, err := os.ReadFile(outingDownPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	seriesPaths, err := filepath.Glob("migrations/*_time_series_read_grants.down.sql")
	if err != nil || len(seriesPaths) != 1 {
		t.Fatalf("find time series grants down migration: %v, %v", seriesPaths, err)
	}
	seriesDown, err := os.ReadFile(seriesPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	areaDownPaths, err := filepath.Glob("migrations/*_sql_agent_data_areas.down.sql")
	if err != nil || len(areaDownPaths) != 1 {
		t.Fatalf("find SQL agent data areas down migration: %v, %v", areaDownPaths, err)
	}
	areaDown, err := os.ReadFile(areaDownPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	// Replay just the preamble of the last legacy role migration on an
	// existing schema. Earlier migrations may have performed the same step.
	bootstrap, err := bootstrapRoleSQL("000411_sql_agent_role.up.sql", "GRANT skadia_sql_agent TO skadia_readonly;")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		testdb.LockForRoleReplay(ctx, t, tx)
		// The historical transfer expects table grants.
		if _, err := tx.Exec(ctx, string(seriesDown)); err != nil {
			t.Fatalf("roll back time series grants: %v", err)
		}
		// The data area policies call the role naming function.
		if _, err := tx.Exec(ctx, string(areaDown)); err != nil {
			t.Fatalf("roll back SQL agent data areas: %v", err)
		}
		// The recording source view depends on the role naming function.
		// Unwind it once before replaying the installation roles migration.
		if _, err := tx.Exec(ctx, string(zoneProfileDown)); err != nil {
			t.Fatalf("roll back activity zone profile: %v", err)
		}
		if _, err := tx.Exec(ctx, string(measurementDown)); err != nil {
			t.Fatalf("roll back activity measurement reads: %v", err)
		}
		set := "REVOKE CONNECT ON DATABASE %I FROM PUBLIC"
		if want {
			set = "GRANT CONNECT ON DATABASE %I TO PUBLIC"
		}
		for _, sql := range []string{string(outingDown), string(segmentDown), string(receiptDown), string(readerDown), string(down), "DO $$ BEGIN EXECUTE format('" + set + "', current_database()); END $$;", bootstrap, bootstrap, string(up), string(down)} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		var got bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_database d, aclexplode(d.datacl) a
                WHERE d.datname=current_database() AND a.grantee=0 AND a.privilege_type='CONNECT')`).Scan(&got); err != nil || got != want {
			t.Fatalf("PUBLIC CONNECT after rollback = %v, want %v: %v", got, want, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
