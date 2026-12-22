package handler

// fusion_merge_schema_parity_test.go — CI guard for relatedTableHasOwnUUIDPK switch.
//
// relatedTableHasOwnUUIDPK hard-codes a set of related tables whose
// own UUID "id" column must be re-rolled when a row is copied — to avoid duplicate-key
// violations on the UNIQUE or PRIMARY-KEY constraint covering "id". Tables whose PK
// is only the foreign-key activity_id (no own id column at all, or an "id" that
// is neither PK nor UNIQUE) do not need re-rolling.
//
// Note: the detection is UNIQUE-or-PK, not PK-only. activity_developer_apps has
// compound PK (activity_id, application_id) plus a separate UNIQUE index on id —
// copied rows would collide on id without a re-roll.
//
// If a schema change adds a new related table, or changes the uniqueness of id
// on an existing one, without updating the switch, the copy logic silently does
// the wrong thing (either skipping a re-roll or re-rolling when it should not).
//
// Requires TEST_DATABASE_URL; skipped when the env var is unset.

import (
	"context"
	"slices"
	"testing"
)

func TestFusionRelatedTablesRespectMetadataSource(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	other := insertMinimalActivity(t, h.DB, user)
	meta := insertMinimalActivity(t, h.DB, user)
	merged := insertMinimalActivity(t, h.DB, user)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_developer_apps (activity_id, application_id, app_name)
		VALUES ($1, $3, 'other'), ($2, $3, 'primary'), ($1, $4, 'additional')`,
		other, meta, []byte{1}, []byte{2}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO best_effort_exclusions (user_id, activity_id, category)
		VALUES ($1, $2, 'other'), ($1, $3, 'primary')`, user, other, meta); err != nil {
		t.Fatal(err)
	}

	if err := copyRelatedTablesUnion(ctx, tx, merged, []string{other, meta}, meta, user); err != nil {
		t.Fatal(err)
	}
	var apps, excluded []string
	if err := tx.QueryRow(ctx, `
		SELECT ARRAY(SELECT app_name FROM activity_developer_apps WHERE activity_id = $1 ORDER BY application_id),
		       ARRAY(SELECT category FROM best_effort_exclusions WHERE activity_id = $1)`,
		merged).Scan(&apps, &excluded); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(apps, []string{"primary", "additional"}) || !slices.Equal(excluded, []string{"primary"}) {
		t.Fatalf("copied apps %v and exclusions %v", apps, excluded)
	}
}

// A merged activity takes over the gear removed from its sources, except for
// items it has itself.
func TestFusionKeepsRemovedGearOfSources(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	first := insertMinimalActivity(t, h.DB, user)
	second := insertMinimalActivity(t, h.DB, user)
	merged := insertMinimalActivity(t, h.DB, user)
	other := insertMinimalActivity(t, h.DB, user)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `
		WITH items AS (INSERT INTO gear (user_id, name, type, scope)
			VALUES ($1, 'assigned', 'bike', 'bike'), ($1, 'removed', 'bike', 'bike') RETURNING id, name),
		assigned AS (INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
			SELECT $1, activity, id, 'primary', 'fusion' FROM items, unnest(ARRAY[$4, $5]::uuid[]) activity WHERE name = 'assigned')
		INSERT INTO activity_gear_removals (activity_id, gear_id)
		SELECT $2::uuid, id FROM items UNION ALL SELECT $3::uuid, id FROM items WHERE name = 'removed'
		UNION ALL SELECT $5::uuid, id FROM items WHERE name = 'assigned'`,
		user, first, second, merged, other); err != nil {
		t.Fatal(err)
	}
	if err := copyRelatedTablesUnion(ctx, tx, merged, []string{first, second}, first, user); err != nil {
		t.Fatal(err)
	}
	var kept []string
	var sources int
	if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT g.name FROM activity_gear_removals r JOIN gear g ON g.id = r.gear_id WHERE r.activity_id = $1),
		(SELECT count(*) FROM activity_gear_removals WHERE activity_id = ANY($2::uuid[]))`, merged, []string{first, second, other}).Scan(&kept, &sources); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, []string{"removed"}) || sources != 4 {
		t.Fatalf("merged removals %v, other removals %d", kept, sources)
	}
}

// TestHasOwnUUIDPK_MatchesRealSchema verifies that the relatedTableHasOwnUUIDPK switch
// agrees with the live database schema for every Phase 4b related table.
func TestHasOwnUUIDPK_MatchesRealSchema(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()

	// All six related tables handled by copyRelatedTablesUnion.
	tables := []string{
		"activity_photos",
		"activity_geo_tags",
		"activity_privacy_sections",
		"activity_tag_removals",
		"activity_gear_removals",
		"activity_developer_apps",
		"best_effort_exclusions",
	}

	for _, table := range tables {
		t.Run(table, func(t *testing.T) {
			// Query whether the table has an "id" column that participates in
			// ANY unique index (PK index, UNIQUE constraint, or standalone UNIQUE INDEX) —
			// all three cases require re-rolling on copy to avoid duplicate-key
			// violations. pg_index catches UNIQUE-INDEX-without-constraint which
			// information_schema.table_constraints misses (e.g. activity_developer_apps
			// has a CREATE UNIQUE INDEX on id alongside a compound PK).
			var idNeedsReroll bool
			err := pool.QueryRow(ctx, `
				SELECT EXISTS(
				  SELECT 1
				  FROM pg_index i
				  JOIN pg_attribute a
				    ON a.attrelid = i.indrelid
				   AND a.attnum   = ANY(i.indkey)
				  WHERE i.indrelid = ($1 || '')::regclass
				    AND i.indisunique = TRUE
				    AND a.attname = 'id'
				)
			`, table).Scan(&idNeedsReroll)
			if err != nil {
				t.Fatalf("schema query for %s: %v", table, err)
			}

			expected := relatedTableHasOwnUUIDPK(table)
			if idNeedsReroll != expected {
				t.Errorf(
					"%s: relatedTableHasOwnUUIDPK=%v but schema says id-needs-reroll=%v "+
						"(id participates in PK or UNIQUE) — switch out of sync; update relatedTableHasOwnUUIDPK",
					table, expected, idNeedsReroll,
				)
			} else {
				t.Logf("%s: relatedTableHasOwnUUIDPK=%v — matches schema", table, expected)
			}
		})
	}
}
