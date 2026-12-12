package migrations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_GeoAreaRequests_SchemaAndConstraints(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	var rls bool
	if err := pool.QueryRow(ctx, `SELECT relrowsecurity FROM pg_class WHERE oid = 'public.geo_area_requests'::regclass`).Scan(&rls); err != nil {
		t.Fatalf("read table: %v", err)
	}
	if !rls {
		t.Fatal("row level security is not enabled on geo_area_requests")
	}
	for _, role := range []string{"skadia_readonly", "skadia_sql_agent"} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = public.skadia_db_role($1))`, role).Scan(&exists); err != nil {
			t.Fatalf("read role %s: %v", role, err)
		}
		if !exists {
			continue
		}
		var sel bool
		if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role($1), 'public.geo_area_requests', 'SELECT')`, role).Scan(&sel); err != nil {
			t.Fatalf("read privilege of %s: %v", role, err)
		}
		if sel {
			t.Fatalf("%s must not read geo_area_requests", role)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	user := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, 'mig-req-user', 'mig-req-user@example.invalid', true, 'test')`, user); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features)
		VALUES ('mig-req-area', 'catalog', 'A', 0, 0, 1, 1, '{osm_data}')`); err != nil {
		t.Fatalf("insert area: %v", err)
	}

	check := func(name string, wantOK bool, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, "SAVEPOINT sp"); err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		_, err := tx.Exec(ctx, sql, args...)
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp"); rbErr != nil {
			t.Fatalf("rollback to savepoint: %v", rbErr)
		}
		if wantOK && err != nil {
			t.Fatalf("%s: rejected: %v", name, err)
		}
		if !wantOK && err == nil {
			t.Fatalf("%s: accepted, want violation", name)
		}
	}
	catalog := `INSERT INTO geo_area_requests (user_id, kind, region_id, features, status, decided_at, area_id)
		VALUES ($1, 'catalog', $2, $3, $4, $5, $6)`
	check("valid catalogue request", true, catalog, user, "testland", []string{"osm_data"}, "pending", nil, nil)
	check("no features", false, catalog, user, "testland", []string{}, "pending", nil, nil)
	check("catalogue without region", false, catalog, user, nil, []string{"osm_data"}, "pending", nil, nil)
	check("bad region id", false, catalog, user, "Test/Land", []string{"osm_data"}, "pending", nil, nil)
	check("unknown status", false, catalog, user, "testland", []string{"osm_data"}, "open", nil, nil)
	check("pending with decision time", false, catalog, user, "testland", []string{"osm_data"}, "pending", "2026-01-01", nil)
	check("approved without decision time", false, catalog, user, "testland", []string{"osm_data"}, "approved", nil, nil)
	check("approved with area", true, catalog, user, "testland", []string{"osm_data"}, "approved", "2026-01-01", "mig-req-area")
	check("declined with area", false, catalog, user, "testland", []string{"osm_data"}, "declined", "2026-01-01", "mig-req-area")
	check("withdrawn", true, catalog, user, "testland", []string{"osm_data"}, "withdrawn", nil, nil)

	bbox := `INSERT INTO geo_area_requests (user_id, kind, region_id, min_lon, min_lat, max_lon, max_lat, features)
		VALUES ($1, 'bbox', $2, $3, $4, $5, $6, '{osm_data}')`
	check("valid rectangle", true, bbox, user, nil, 7.0, 46.0, 7.5, 46.5)
	check("rectangle with region", false, bbox, user, "testland", 7.0, 46.0, 7.5, 46.5)
	check("empty rectangle", false, bbox, user, nil, 7.0, 46.0, 7.0, 46.5)
	check("rectangle beyond the poles' limit", false, bbox, user, nil, 7.0, 80.0, 7.5, 86.0)
	check("rectangle without corners", false, bbox, user, nil, nil, nil, nil, nil)
	check("note too long", false, `INSERT INTO geo_area_requests (user_id, kind, region_id, features, note)
		VALUES ($1, 'catalog', 'testland', '{osm_data}', repeat('x', 1001))`, user)

	// Deleting the area keeps the approved request without its link;
	// deleting the user removes the requests.
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO geo_area_requests (user_id, kind, region_id, features, status, decided_at, area_id)
		VALUES ($1, 'catalog', 'testland', '{osm_data}', 'approved', now(), 'mig-req-area') RETURNING id`, user).Scan(&id); err != nil {
		t.Fatalf("insert approved request: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas WHERE id = 'mig-req-area'`); err != nil {
		t.Fatalf("delete area: %v", err)
	}
	var areaID *string
	if err := tx.QueryRow(ctx, `SELECT area_id FROM geo_area_requests WHERE id = $1`, id).Scan(&areaID); err != nil {
		t.Fatalf("read request: %v", err)
	}
	if areaID != nil {
		t.Fatalf("area_id after the area's deletion = %q, want NULL", *areaID)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, user); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM geo_area_requests WHERE user_id = $1`, user).Scan(&n); err != nil {
		t.Fatalf("count requests: %v", err)
	}
	if n != 0 {
		t.Fatalf("requests after the user's deletion = %d, want 0", n)
	}
}

func TestMigration_GeoAreaRequests_DownUp(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "geo_area_requests")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.geo_area_requests') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("check table: %v", err)
	}
	if exists {
		t.Fatal("geo_area_requests still exists after down.sql")
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.geo_area_requests') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("check table: %v", err)
	}
	if !exists {
		t.Fatal("geo_area_requests missing after up.sql")
	}
}
