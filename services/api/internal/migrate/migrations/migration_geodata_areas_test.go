package migrations_test

import (
	"context"
	"slices"
	"testing"
)

func TestMigration_GeodataAreas_SchemaAndConstraints(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	for _, table := range []string{"geo_areas", "geo_sources", "geo_artifacts"} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("expected table %s", table)
		}
		var roSelect bool
		if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'SELECT')`, table).Scan(&roSelect); err != nil {
			t.Fatalf("query readonly privilege for %s: %v", table, err)
		}
		if roSelect {
			t.Fatalf("skadia_readonly must NOT have SELECT privilege on %s", table)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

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
	area := `INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features, requested_ops, desired_rev, applied_rev)
	         VALUES ($1, $2, 'A', $3, 0, 1, 1, '{osm_data}', $4, $5, $6)`
	check("valid area", true, area, "mig-area-a", "catalog", 0.0, []string{"reimport", "remove_osm"}, 2, 1)
	check("id with upper case", false, area, "Mig-Area", "catalog", 0.0, []string{}, 1, 0)
	check("id with slash", false, area, "mig/area", "catalog", 0.0, []string{}, 1, 0)
	check("unknown kind", false, area, "mig-area-b", "polygon", 0.0, []string{}, 1, 0)
	check("empty bbox", false, area, "mig-area-c", "catalog", 1.0, []string{}, 1, 0)
	check("unknown op", false, area, "mig-area-d", "catalog", 0.0, []string{"refresh"}, 1, 0)
	check("applied after desired", false, area, "mig-area-e", "catalog", 0.0, []string{}, 1, 2)

	source := `INSERT INTO geo_sources (id, pbf_url, state) VALUES ($1, 'https://example.invalid/x.osm.pbf', $2)`
	check("valid source", true, source, "mig-src", "present")
	check("unknown source state", false, source, "mig-src-b", "missing")

	artifact := `INSERT INTO geo_artifacts (kind, cell, state, origin) VALUES ($1, 'N47E011', $2, $3)`
	check("valid artifact", true, artifact, "dem_cell", "empty", "download")
	check("unknown artifact kind", false, artifact, "hgt", "present", "download")
	check("unknown artifact state", false, artifact, "dem_cell", "missing", "download")
	check("unknown origin", false, artifact, "dem_cell", "present", "copy")
}

func TestMigration_GeodataAreas_DownUpSchedules(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "geodata_areas")
	// Later migrations that reference geo_areas are rolled back first, in
	// the order a real rollback takes.
	_, requestsDownSQL := migrationSQLFilesByTopic(t, "geo_area_requests")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `INSERT INTO server_settings (key, value) VALUES ('geodata.adopted', '1'), ('geodata.version', '7')
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatalf("insert markers: %v", err)
	}
	if _, err := tx.Exec(ctx, requestsDownSQL); err != nil {
		t.Fatalf("down.sql of geo_area_requests failed: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	for _, table := range []string{"geo_areas", "geo_sources", "geo_artifacts"} {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", table, err)
		}
		if exists {
			t.Fatalf("%s still exists after down.sql", table)
		}
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key IN ('geodata.refresh', 'geodata.reconcile')`).Scan(&n); err != nil {
		t.Fatalf("count geodata schedules: %v", err)
	}
	if n != 0 {
		t.Fatalf("geodata schedules after down = %d, want 0", n)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = 'geodata.osm_update' AND retired`).Scan(&n); err != nil {
		t.Fatalf("count retired: %v", err)
	}
	if n != 0 {
		t.Fatalf("retired OSM update schedules after down = %d, want 0", n)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM server_settings WHERE key IN ('geodata.adopted', 'geodata.version')`).Scan(&n); err != nil {
		t.Fatalf("count markers: %v", err)
	}
	if n != 0 {
		t.Fatalf("geodata markers after down = %d, want 0", n)
	}

	// The built-in OSM update as an admin may have left it: monthly every
	// second month, enabled, with a regular due time. Plus two admin-made
	// schedules, one enabled, one disabled.
	if _, err := tx.Exec(ctx, `
		UPDATE task_schedules
		   SET kind = 'calendar', cal_frequency = 'monthly', cal_every = 2, cal_anchor = '2026-01-01',
		       cal_day = 15, cal_weekday = 1, cal_time = '04:30', timezone = 'Europe/Vienna',
		       enabled = true, next_run_at = '2027-01-15 03:30:00+00', next_trigger = NULL
		 WHERE builtin_key = 'geodata.osm_update'`); err != nil {
		t.Fatalf("shape built-in: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_schedules (task_key, scope, label, kind, interval_seconds, enabled, next_run_at, next_trigger)
		VALUES ('geodata.osm_update', 'system', 'mig-extra-on', 'interval', 86400, true, now(), 'manual'),
		       ('geodata.osm_update', 'system', 'mig-extra-off', 'interval', 86400, false, NULL, NULL)`); err != nil {
		t.Fatalf("insert admin schedules: %v", err)
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed: %v", err)
	}

	var (
		params, freq, calTime, zone, anchor string
		every, day                          int
		enabled, retired                    bool
		nextRun                             *string
	)
	if err := tx.QueryRow(ctx, `
		SELECT params::text, cal_frequency, cal_every, cal_anchor::text, cal_day, cal_time::text, timezone,
		       enabled, retired, to_char(next_run_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI')
		  FROM task_schedules WHERE builtin_key = 'geodata.refresh' AND task_key = 'geodata.refresh'`).
		Scan(&params, &freq, &every, &anchor, &day, &calTime, &zone, &enabled, &retired, &nextRun); err != nil {
		t.Fatalf("read refresh built-in: %v", err)
	}
	if params != `{"redownload": "never"}` || freq != "monthly" || every != 2 || anchor != "2026-01-01" ||
		day != 15 || calTime != "04:30:00" || zone != "Europe/Vienna" || !enabled || retired ||
		nextRun == nil || *nextRun != "2027-01-15 03:30" {
		t.Fatalf("refresh built-in = params %s freq %s every %d anchor %s day %d time %s zone %s enabled %v retired %v next %v",
			params, freq, every, anchor, day, calTime, zone, enabled, retired, nextRun)
	}

	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = 'geodata.osm_update' AND NOT retired`).Scan(&n); err != nil {
		t.Fatalf("count active OSM update schedules: %v", err)
	}
	if n != 0 {
		t.Fatalf("OSM update schedules not retired: %d", n)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = 'geodata.osm_update' AND (next_run_at IS NOT NULL OR next_trigger IS NOT NULL)`).Scan(&n); err != nil {
		t.Fatalf("count pending OSM update schedules: %v", err)
	}
	if n != 0 {
		t.Fatalf("retired OSM update schedules still due: %d", n)
	}

	rows, err := tx.Query(ctx, `
		SELECT label, params::text, interval_seconds, enabled, next_run_at IS NULL
		  FROM task_schedules WHERE task_key = 'geodata.refresh' AND builtin_key IS NULL`)
	if err != nil {
		t.Fatalf("list copies: %v", err)
	}
	var copies []string
	for rows.Next() {
		var label, p string
		var interval int
		var on, noNext bool
		if err := rows.Scan(&label, &p, &interval, &on, &noNext); err != nil {
			t.Fatalf("scan copy: %v", err)
		}
		if p != `{"redownload": "never"}` || interval != 86400 || on != (label == "mig-extra-on") || !noNext {
			t.Fatalf("copy %s = params %s interval %d enabled %v next-run-null %v", label, p, interval, on, noNext)
		}
		copies = append(copies, label)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate copies: %v", err)
	}
	slices.Sort(copies)
	if !slices.Equal(copies, []string{"mig-extra-off", "mig-extra-on"}) {
		t.Fatalf("copied admin schedules = %v, want the enabled and the paused one", copies)
	}

	// A disabled built-in OSM update: on an installation without imported
	// regions it was only the old default, and the refresh starts enabled
	// (the engine computes its due time); with regions it was the admin's
	// choice and is kept.
	refreshAfterRerun := func(regions bool) (enabled, noNext bool) {
		t.Helper()
		if _, err := tx.Exec(ctx, downSQL); err != nil {
			t.Fatalf("down.sql failed: %v", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM osm_import_regions`); err != nil {
			t.Fatalf("clear regions: %v", err)
		}
		if regions {
			if _, err := tx.Exec(ctx, `INSERT INTO osm_import_regions (region_id, label, continent)
				VALUES ('mig-region', 'Mig', 'Europa')`); err != nil {
				t.Fatalf("insert region: %v", err)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE task_schedules SET enabled = false, next_run_at = NULL
			WHERE builtin_key = 'geodata.osm_update'`); err != nil {
			t.Fatalf("disable built-in: %v", err)
		}
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("up.sql failed: %v", err)
		}
		if err := tx.QueryRow(ctx, `SELECT enabled, next_run_at IS NULL FROM task_schedules
			WHERE builtin_key = 'geodata.refresh'`).Scan(&enabled, &noNext); err != nil {
			t.Fatalf("read refresh built-in: %v", err)
		}
		return enabled, noNext
	}
	if on, noNext := refreshAfterRerun(false); !on || !noNext {
		t.Fatalf("fresh installation: refresh enabled %v, next-run-null %v; want enabled without a due time", on, noNext)
	}
	if on, _ := refreshAfterRerun(true); on {
		t.Fatal("installation with regions: a disabled OSM update must stay disabled")
	}
}
