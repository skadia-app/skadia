package auth

import (
	"context"
	"fmt"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// testPool returns a pgxpool.Pool connected to the database specified by
// TEST_DATABASE_URL. If the env var is unset the test is skipped.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestAllUserTablesInGDPRRegistry discovers all user-related tables in the live
// database schema and verifies each one is registered in GDPRRegistry.
//
// Two heuristics are combined:
//
//	A) Column-name: tables with a user_id, created_by or activity_id column.
//	   Triggers instead of foreign keys tie the hypertables to activities.
//	B) FK-chain: tables reachable from users(id) via foreign keys (up to 4 levels).
//
// LIMITATION: Tables that reference users through non-standard column names
// (e.g. owner_id, assigned_to) WITHOUT a foreign key to users will NOT be
// detected by either heuristic. Such tables must be added to GDPRRegistry
// manually.
func TestAllUserTablesInGDPRRegistry(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	// Heuristic A: tables with user_id, created_by or activity_id column.
	// JOIN with pg_class to restrict to base tables only (relkind='r'),
	// excluding views ('v'), materialized views ('m'), sequences etc.
	// This prevents false positives from views like gear_cost_summary that
	// expose user_id in their output column list but have no direct storage.
	columnRows, err := pool.Query(ctx, `
		SELECT DISTINCT c.relname AS table_name
		FROM information_schema.columns col
		JOIN pg_class c
		  ON c.relname = col.table_name
		 AND c.relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = 'public')
		WHERE col.table_schema = 'public'
		  AND col.column_name IN ('user_id', 'created_by', 'activity_id')
		  AND col.table_name NOT LIKE 'pg_%'
		  AND c.relkind = 'r'
	`)
	if err != nil {
		t.Fatalf("column query: %v", err)
	}
	defer columnRows.Close()

	found := make(map[string]bool)
	for columnRows.Next() {
		var name string
		if err := columnRows.Scan(&name); err != nil {
			t.Fatalf("scan column row: %v", err)
		}
		found[name] = true
	}
	columnRows.Close()

	// Heuristic B: FK-chain from users up to 4 levels deep.
	fkRows, err := pool.Query(ctx, `
		WITH RECURSIVE user_chain AS (
			-- Base: tables with direct FK to users
			SELECT DISTINCT tc.table_name, 1 AS depth
			FROM information_schema.table_constraints tc
			JOIN information_schema.constraint_column_usage ccu
			  ON ccu.constraint_name = tc.constraint_name
			WHERE tc.constraint_type = 'FOREIGN KEY'
			  AND tc.table_schema = 'public'
			  AND ccu.table_schema = 'public'
			  AND ccu.table_name = 'users'
			UNION
			-- Recursive: tables with FK to already-found tables
			SELECT DISTINCT tc.table_name, uc.depth + 1
			FROM information_schema.table_constraints tc
			JOIN information_schema.constraint_column_usage ccu
			  ON ccu.constraint_name = tc.constraint_name
			JOIN user_chain uc ON ccu.table_name = uc.table_name
			WHERE tc.constraint_type = 'FOREIGN KEY'
			  AND tc.table_schema = 'public'
			  AND ccu.table_schema = 'public'
			  AND uc.depth < 4
		)
		SELECT DISTINCT table_name FROM user_chain
	`)
	if err != nil {
		t.Fatalf("FK chain query: %v", err)
	}
	defer fkRows.Close()

	for fkRows.Next() {
		var name string
		if err := fkRows.Scan(&name); err != nil {
			t.Fatalf("scan FK row: %v", err)
		}
		found[name] = true
	}
	fkRows.Close()

	// Compare with GDPRRegistry.
	var missing []string
	for table := range found {
		if _, ok := GDPRRegistry[table]; !ok {
			missing = append(missing, table)
		}
	}
	sort.Strings(missing)

	for _, table := range missing {
		t.Errorf("table %q has user relation but is not in GDPRRegistry", table)
	}
}

// TestExportDenyColumnsExist verifies that every column listed in ExportDenyColumns
// actually exists in the database. This catches stale deny-list entries after
// column renames or drops.
func TestExportDenyColumnsExist(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	for table, columns := range ExportDenyColumns {
		for _, col := range columns {
			var exists bool
			err := pool.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM information_schema.columns
					WHERE table_schema = 'public'
					  AND table_name = $1
					  AND column_name = $2
				)
			`, table, col).Scan(&exists)
			if err != nil {
				t.Fatalf("query column existence %s.%s: %v", table, col, err)
			}
			if !exists {
				t.Errorf("ExportDenyColumns references %s.%s but column does not exist in schema", table, col)
			}
		}
	}
}

// TestExportedTablesMatchRegistry verifies that every table with category Export
// or External in GDPRRegistry is covered by ExportedTables
// (the exportTable() calls in export_tables.go).
func TestExportedTablesMatchRegistry(t *testing.T) {
	exported := make(map[string]bool)
	for _, table := range ExportedTables {
		exported[table] = true
	}

	var uncovered []string
	for table, cat := range GDPRRegistry {
		if cat != Export && cat != External {
			continue
		}
		if exported[table] {
			continue
		}
		uncovered = append(uncovered, table)
	}
	sort.Strings(uncovered)

	for _, table := range uncovered {
		t.Errorf("table %q (Export/External) is not in ExportedTables", table)
	}

	// Reverse check: every entry in ExportedTables must be in GDPRRegistry
	for _, table := range ExportedTables {
		cat, ok := GDPRRegistry[table]
		if !ok {
			t.Errorf("ExportedTables contains %q but it is not in GDPRRegistry", table)
		} else if cat != Export && cat != External {
			t.Errorf("ExportedTables contains %q but its category is %v (expected Export or External)", table, cat)
		}
	}
}

// TestGdprExportTablesMatchExportedTables verifies that the static table
// list returned by gdprExportTables() (the actual call sites in
// export_tables.go that drive the export) matches the ExportedTables
// slice in gdpr_registry.go (which the registry-coverage tests rely on).
//
// Without this test the two lists could drift: a new table added to one but
// not the other would either be silently absent from the export (drift in
// gdprExportTables) or incorrectly flagged as missing by
// TestExportedTablesMatchRegistry (drift in ExportedTables). The two are
// supposed to be the same set, just expressed for two different purposes.
//
// Health tables are exported separately (via database.AllHealthTables in the
// handler) and are listed only in ExportedTables, so we exclude them from
// the diff.
func TestGdprExportTablesMatchExportedTables(t *testing.T) {
	// Build the set of tables actually exported by the handler.
	specs := gdprExportTables()
	handlerSet := make(map[string]bool, len(specs))
	for _, s := range specs {
		handlerSet[s.table] = true
	}

	// Build the set of registry-listed exported tables, minus health tables
	// (which are added dynamically from database.AllHealthTables in the
	// handler, not via gdprExportTables).
	healthSet := make(map[string]bool)
	for _, table := range database.AllHealthTables() {
		healthSet[table] = true
	}
	registrySet := make(map[string]bool, len(ExportedTables))
	for _, table := range ExportedTables {
		if healthSet[table] {
			continue
		}
		registrySet[table] = true
	}

	// Tables in the handler but not in the registry list.
	for table := range handlerSet {
		if !registrySet[table] {
			t.Errorf("gdprExportTables contains %q but ExportedTables does not — registry drift", table)
		}
	}
	// Tables in the registry but not in the handler.
	for table := range registrySet {
		if !handlerSet[table] {
			t.Errorf("ExportedTables contains %q but gdprExportTables does not — handler drift", table)
		}
	}
}

// TestSystemCacheTablesExplicitlyRegistered verifies that specific system-level
// cache tables — which contain user-sourced data but are correctly categorized
// as System — are explicitly registered. These tables would not be caught by
// the user_id heuristic in TestAllUserTablesInGDPRRegistry (they have no
// user_id column or FK chain), so a manual registry entry is required.
//
// The list doubles as documentation of WHICH caches are knowingly tracked as
// System: adding a new user-sourced cache without appending it here will not
// break any other test, so this dedicated assertion is the tripwire.
func TestSystemCacheTablesExplicitlyRegistered(t *testing.T) {
	expectSystem := []string{
		// reverse_geocode_cache: generic coord→name cache. PK is (lat*1000,
		// lng*1000, provider), ~100 m grid, 30 d TTL. No user_id column, no
		// tracking correlation possible. See gdpr_registry.go comment for
		// full rationale.
		"reverse_geocode_cache",
	}
	for _, table := range expectSystem {
		cat, ok := GDPRRegistry[table]
		if !ok {
			t.Errorf("system cache table %q is missing from GDPRRegistry — must be registered as System", table)
			continue
		}
		if cat != System {
			t.Errorf("system cache table %q has category %v, want System", table, cat)
		}
	}
}

func TestCheckpointCourseTablesHaveGDPRContract(t *testing.T) {
	expected := map[string]TableCategory{
		"course_version_controls":           Export,
		"checkpoint_course_effort_controls": Derived,
		"checkpoint_course_projection":      Derived,
	}
	for table, want := range expected {
		got, ok := GDPRRegistry[table]
		if !ok {
			t.Fatalf("%s missing from GDPRRegistry", table)
		}
		if got != want {
			t.Fatalf("%s category = %v, want %v", table, got, want)
		}
	}

	exported := false
	for _, spec := range gdprExportTables() {
		if spec.table == "course_version_controls" {
			exported = true
			if spec.where != "segment_id IN (SELECT id FROM segments WHERE created_by = $1) ORDER BY segment_version_id, sequence_index" {
				t.Fatalf("course_version_controls export where = %q", spec.where)
			}
		}
		if spec.table == "checkpoint_course_projection" {
			t.Fatal("derived checkpoint projection must not be exported as user-authored content")
		}
	}
	if !exported {
		t.Fatal("course_version_controls missing from gdprExportTables")
	}
}

func TestTargetOverlayExportsDoNotIncludeRowsOnlyBecauseUserOwnsSubject(t *testing.T) {
	specs := map[string]string{}
	for _, spec := range gdprExportTables() {
		specs[spec.table] = spec.where
	}

	for _, table := range []string{"target_activity_observations", "target_reports", "target_user_content"} {
		where := specs[table]
		if where == "" {
			t.Fatalf("%s missing from gdprExportTables", table)
		}
		for _, forbidden := range []string{"target_places", "target_regions", "target_collections", "route_course_publications"} {
			if strings.Contains(where, forbidden) {
				t.Fatalf("%s export where leaks subject-owner rows via %s: %s", table, forbidden, where)
			}
		}
	}
	if where := specs["target_report_status_events"]; strings.Contains(where, "target_places") || strings.Contains(where, "target_regions") || strings.Contains(where, "target_collections") {
		t.Fatalf("target_report_status_events export where leaks subject-owner rows: %s", where)
	}
}

func TestCourseEligibilityProjectionGDPRClassification(t *testing.T) {
	if got := GDPRRegistry["target_course_eligibility_projection"]; got != Derived {
		t.Fatalf("target_course_eligibility_projection category = %v, want Derived", got)
	}
	if got := GDPRRegistry["activity_trait_projection"]; got != Global {
		t.Fatalf("activity_trait_projection category = %v, want Global", got)
	}
}

// TestRegistryCategoryMatchesSchema verifies that each table's GDPRRegistry
// category is consistent with the actual columns/foreign keys in the live
// schema. This catches *misclassification on schema drift* — the failure mode
// where a table is registered (so TestAllUserTablesInGDPRRegistry passes) but
// its category no longer matches reality. Concretely:
//
//  1. Global tables MUST NOT have a user_id column and MUST NOT have any FK
//     pointing at users(id). Adding such a column to a table classified as
//     Global silently turns it into user-owned data without GDPR coverage.
//
//  2. Export / External / Derived tables MUST have a user linkage — either a
//     user_id / created_by / activity_id column, or a transitive FK chain to users(id) (up
//     to 4 levels deep, matching TestAllUserTablesInGDPRRegistry's heuristic).
//     A category-flagged table without any user link cannot be exported or
//     purged correctly.
//
// System tables intentionally include both shapes (auth_audit_log, refresh_tokens
// etc. have user_id; reverse_geocode_cache does not), so this test does not
// constrain them — they remain a manual category.
func TestRegistryCategoryMatchesSchema(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	// Tables with a user_id, created_by or activity_id column (base relations only).
	colRows, err := pool.Query(ctx, `
		SELECT DISTINCT c.relname
		FROM information_schema.columns col
		JOIN pg_class c
		  ON c.relname = col.table_name
		 AND c.relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = 'public')
		WHERE col.table_schema = 'public'
		  AND col.column_name IN ('user_id', 'created_by', 'activity_id')
		  AND c.relkind = 'r'
	`)
	if err != nil {
		t.Fatalf("user-column query: %v", err)
	}
	hasUserColumn := make(map[string]bool)
	for colRows.Next() {
		var name string
		if err := colRows.Scan(&name); err != nil {
			colRows.Close()
			t.Fatalf("scan user-column row: %v", err)
		}
		hasUserColumn[name] = true
	}
	colRows.Close()

	// Tables with any FK referencing users(id), regardless of column name
	// (covers e.g. updated_by, owner_id where a real FK exists).
	fkDirectRows, err := pool.Query(ctx, `
		SELECT DISTINCT tc.table_name
		FROM information_schema.table_constraints tc
		JOIN information_schema.constraint_column_usage ccu
		  ON ccu.constraint_name = tc.constraint_name
		WHERE tc.constraint_type = 'FOREIGN KEY'
		  AND tc.table_schema = 'public'
		  AND ccu.table_schema = 'public'
		  AND ccu.table_name = 'users'
	`)
	if err != nil {
		t.Fatalf("direct-FK query: %v", err)
	}
	hasDirectUserFK := make(map[string]bool)
	for fkDirectRows.Next() {
		var name string
		if err := fkDirectRows.Scan(&name); err != nil {
			fkDirectRows.Close()
			t.Fatalf("scan direct-FK row: %v", err)
		}
		hasDirectUserFK[name] = true
	}
	fkDirectRows.Close()

	// Transitive FK chain to users (depth <= 4, mirrors TestAllUserTablesInGDPRRegistry).
	chainRows, err := pool.Query(ctx, `
		WITH RECURSIVE user_chain AS (
			SELECT DISTINCT tc.table_name, 1 AS depth
			FROM information_schema.table_constraints tc
			JOIN information_schema.constraint_column_usage ccu
			  ON ccu.constraint_name = tc.constraint_name
			WHERE tc.constraint_type = 'FOREIGN KEY'
			  AND tc.table_schema = 'public'
			  AND ccu.table_schema = 'public'
			  AND ccu.table_name = 'users'
			UNION
			SELECT DISTINCT tc.table_name, uc.depth + 1
			FROM information_schema.table_constraints tc
			JOIN information_schema.constraint_column_usage ccu
			  ON ccu.constraint_name = tc.constraint_name
			JOIN user_chain uc ON ccu.table_name = uc.table_name
			WHERE tc.constraint_type = 'FOREIGN KEY'
			  AND tc.table_schema = 'public'
			  AND ccu.table_schema = 'public'
			  AND uc.depth < 4
		)
		SELECT DISTINCT table_name FROM user_chain
	`)
	if err != nil {
		t.Fatalf("chain-FK query: %v", err)
	}
	hasChainToUsers := make(map[string]bool)
	for chainRows.Next() {
		var name string
		if err := chainRows.Scan(&name); err != nil {
			chainRows.Close()
			t.Fatalf("scan chain row: %v", err)
		}
		hasChainToUsers[name] = true
	}
	chainRows.Close()

	// Skip tables that don't physically exist (e.g. some Global lookup entries).
	tableExists := func(name string) bool {
		var exists bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_class c
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = 'public'
				  AND c.relname = $1
				  AND c.relkind IN ('r', 'm', 'p')
			)
		`, name).Scan(&exists); err != nil {
			t.Fatalf("pg_class lookup for %q: %v", name, err)
		}
		return exists
	}

	// users itself is special — it's the deletion target, not user-owned data
	// in the FK-chain sense. Skip both directions.
	for table, cat := range GDPRRegistry {
		if table == "users" {
			continue
		}
		if !tableExists(table) {
			// TestRegistryEntriesExistInSchema reports stale entries; don't
			// double-fail here.
			continue
		}

		hasUserLink := hasUserColumn[table] || hasDirectUserFK[table] || hasChainToUsers[table]

		switch cat {
		case Global:
			if hasUserLink {
				reasons := []string{}
				if hasUserColumn[table] {
					reasons = append(reasons, "user_id/created_by column")
				}
				if hasDirectUserFK[table] {
					reasons = append(reasons, "direct FK to users(id)")
				}
				if hasChainToUsers[table] && !hasDirectUserFK[table] {
					reasons = append(reasons, "transitive FK chain to users")
				}
				t.Errorf(
					"table %q is classified Global but the schema shows %s — "+
						"reclassify to Export, External, or Derived (or System if it is "+
						"transient/security data), and add export + purge coverage",
					table, strings.Join(reasons, ", "),
				)
			}
		case Export, External, Derived:
			if !hasUserLink {
				t.Errorf(
					"table %q is classified %s but has no user_id/created_by column "+
						"and no FK chain to users(id) — either add the user link, or "+
						"reclassify to Global / System",
					table, categoryName(cat),
				)
			}
		case System:
			// System is intentionally heterogeneous (auth_audit_log has user_id;
			// reverse_geocode_cache does not). No schema-shape constraint.
		}
	}
}

// categoryName renders a TableCategory for human-readable test output.
// Kept local to the test file so production code stays free of String().
func categoryName(c TableCategory) string {
	switch c {
	case Export:
		return "Export"
	case External:
		return "External"
	case Derived:
		return "Derived"
	case System:
		return "System"
	case Global:
		return "Global"
	default:
		return fmt.Sprintf("TableCategory(%d)", int(c))
	}
}

// TestRegistryEntriesExistInSchema verifies that every non-Global entry in
// GDPRRegistry corresponds to an actual table (or partition/materialized view)
// in the database schema. This catches stale registry entries after a migration
// drops a table without cleaning the registry.
func TestRegistryEntriesExistInSchema(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	for table, cat := range GDPRRegistry {
		// Global entries are documented reference points; they may not exist
		// as real tables (e.g. lookup tables managed by migrations differently).
		if cat == Global {
			continue
		}

		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_class c
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = 'public'
				  AND c.relname = $1
				  AND c.relkind IN ('r', 'm', 'p')
			)
		`, table).Scan(&exists)
		if err != nil {
			t.Fatalf("query pg_class for %q: %v", table, err)
		}
		if !exists {
			t.Errorf("registry contains %q (category %v) but no such table exists in DB schema — stale entry?", table, cat)
		}
	}
}

// TestDeleteCoversAllUserTables verifies that every table in GDPRRegistry is
// cleaned up when a user is deleted — either via ON DELETE CASCADE on its FK
// to users, or via explicit deletion in DeleteUserData.
func TestDeleteCoversAllUserTables(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	// Tables explicitly deleted in DeleteUserData (database/gdpr.go).
	// Keep in sync with DeleteUserData implementation.
	//
	// NOTE: Health hypertables are kept here even though they have CASCADE FKs,
	// because TimescaleDB hypertable CASCADE behaviour is unreliable — explicit
	// deletes are required. Do NOT remove health_* entries based solely on
	// the INFO log from the reverse-check below.
	//
	// best_efforts / best_effort_exclusions / activity_edits were REMOVED as
	// part of the Option H Phase 2 cleanup — they cascade transitively via
	// users → activities and the redundant explicit deletes have been removed
	// from gdpr.go (L2 cleanup, 2026-04-06).
	explicitlyDeletedInPurge := map[string]bool{
		"health_daily_summary":      true,
		"health_sleep":              true,
		"health_snapshots":          true,
		"health_hrv_night_values":   true,
		"health_monitoring_samples": true,
		"health_weight_entries":     true,
		"health_blood_pressure":     true,
		"health_fitness_age":        true,
		"health_stress_snapshots":   true,
		"health_spo2_snapshots":     true,
		"health_training_load":      true,
		"health_readiness_scores":   true,
		// user_daily_features: no FK at all (TEXT user_id) — explicit delete required.
		"user_daily_features":                            true,
		"llm_user_config":                                true, // no FK at all
		"segment_efforts":                                true, // user_id NO ACTION
		"activity_streams":                               true, // phase 1; a trigger on activities deletes later rows
		"segment_versions":                               true, // created_by NO ACTION
		"segments":                                       true, // created_by NO ACTION
		"course_version_controls":                        true, // segment-owned rows cascade through explicit segment purge
		"checkpoint_course_effort_controls":              true, // derived effort evidence cascades through explicit effort/segment purge
		"checkpoint_course_projection":                   true, // derived segment projection cascades through explicit segment purge
		"segment_leaderboard_equivalence_groups":         true, // segment-owned rows cascade through explicit segment purge; created_by SET NULL otherwise
		"segment_leaderboard_equivalence_group_versions": true, // cascades through segment/version/equivalence purge
		"segment_version_revisions":                      true, // segment-owned rows cascade through explicit segment purge; actor_user_id SET NULL otherwise
		"target_course_eligibility_projection":           true, // derived segment projection; explicit delete before segment purge
		"segments_legacy_sub_type_hints":                 true, // segment_id handoff table; explicit delete before segment purge
		"route_photos":                                   true, // user_id NO ACTION
		"planned_routes":                                 true, // user_id NO ACTION
		"heatmap_trail_matches":                          true, // user_id NO ACTION
		"terra_incognita_cache":                          true, // user_id TEXT, no FK
		"background_jobs":                                true, // user_id TEXT, no FK; finished gdpr_purge rows kept until retention
		"counting_companion_changes":                     true, // same write and purge rules as counting_changes
		"counting_changes":                               true, // no FK by design: recording a change must not wait for the users row
		// auth_audit_log: user_id is SET NULL on user deletion by design (audit trail preserved).
		// The FK ON DELETE SET NULL handles the purge-link; no explicit row deletion needed.
		"auth_audit_log": true,
		// agent_audit_log: preserved as system audit trail, but user_id and sensitive payloads
		// are explicitly anonymized in DeleteUserData before deleting users.
		"agent_audit_log": true,
		// reverse_geocode_cache: System-wide grid-level cache (no user_id, no user FK).
		// Migration 000300 rationale: PK is (lat*1000, lng*1000, provider) = ~100m-grid,
		// shared across users, 30d TTL. Deleting on user-delete would harm other users.
		"reverse_geocode_cache": true,
		// server_settings: System-wide admin config. Has updated_by FK to users with
		// ON DELETE SET NULL — audit-trail is preserved by design. No explicit row
		// deletion needed (the single user's audit reference is nulled by the FK rule).
		"server_settings": true,
		// email_templates: System-wide admin config. updated_by is nulled by the FK
		// so the instance template remains while the deleted user's identifier is removed.
		"email_templates": true,
		// Segment recalculation rows are segment-owned operational state:
		// own-segment rows cascade through explicit segment purge; actor
		// references on other segments are nulled by ON DELETE SET NULL.
		"segment_recalculation_runs":           true,
		"segment_recalculation_segment_state":  true,
		"object_access_grants":                 true,
		"object_access_scopes":                 true,
		"planned_route_snapshots":              true,
		"route_course_profile_projection":      true,
		"route_course_publications":            true,
		"route_course_relationships":           true,
		"route_profile_snapshots":              true,
		"route_publication_events":             true,
		"route_publication_privacy_reviews":    true,
		"route_relationships":                  true,
		"target_places":                        true,
		"target_regions":                       true,
		"target_collections":                   true,
		"target_collection_members":            true,
		"target_object_search_projection":      true,
		"target_collection_summary_projection": true,
		"governance_scopes":                    true,
		"governance_scope_target_bindings":     true,
		"governance_actor_target_projection":   true,
		"target_activity_observations":         true,
		"target_reports":                       true,
		"target_report_status_events":          true,
		"target_user_content":                  true,
		"target_overlay_summary_projection":    true,
		"target_change_events":                 true,
		"target_revision_snapshots":            true,
	}

	// Query: which tables are reachable via ON DELETE CASCADE from users?
	// Uses a recursive CTE so transitive chains are included, e.g.:
	//   bike_setups → gear → users
	//   chat_messages → chat_sessions → users
	//   workout_steps → workouts → users
	// depth < 6 is sufficient for Skadia (deepest observed chain is depth 3).
	cascadeRows, err := pool.Query(ctx, `
		WITH RECURSIVE cascade_chain AS (
			-- Base: tables with direct ON DELETE CASCADE FK to users
			SELECT DISTINCT tc.table_name, 1 AS depth
			FROM information_schema.table_constraints tc
			JOIN information_schema.constraint_column_usage ccu
			  ON ccu.constraint_name = tc.constraint_name
			JOIN information_schema.referential_constraints rc
			  ON rc.constraint_name = tc.constraint_name
			WHERE tc.constraint_type = 'FOREIGN KEY'
			  AND tc.table_schema = 'public'
			  AND ccu.table_schema = 'public'
			  AND ccu.table_name = 'users'
			  AND rc.delete_rule = 'CASCADE'
			UNION
			-- Recursive: tables with ON DELETE CASCADE FK to already-found tables
			SELECT DISTINCT tc.table_name, cc.depth + 1
			FROM information_schema.table_constraints tc
			JOIN information_schema.constraint_column_usage ccu
			  ON ccu.constraint_name = tc.constraint_name
			JOIN information_schema.referential_constraints rc
			  ON rc.constraint_name = tc.constraint_name
			JOIN cascade_chain cc ON ccu.table_name = cc.table_name
			WHERE tc.constraint_type = 'FOREIGN KEY'
			  AND tc.table_schema = 'public'
			  AND ccu.table_schema = 'public'
			  AND rc.delete_rule = 'CASCADE'
			  AND cc.depth < 6
		)
		SELECT DISTINCT table_name FROM cascade_chain
	`)
	if err != nil {
		t.Fatalf("cascade query: %v", err)
	}
	defer cascadeRows.Close()

	cascadeTables := make(map[string]bool)
	for cascadeRows.Next() {
		var name string
		if err := cascadeRows.Scan(&name); err != nil {
			t.Fatalf("scan cascade row: %v", err)
		}
		cascadeTables[name] = true
	}
	cascadeRows.Close()

	// Global tables and users itself don't need deletion coverage.
	skipCategories := map[TableCategory]bool{
		Global: true,
	}

	var uncovered []string
	for table, cat := range GDPRRegistry {
		if skipCategories[cat] {
			continue
		}
		if table == "users" {
			continue // users row is the deletion target itself
		}
		if cascadeTables[table] {
			continue
		}
		if explicitlyDeletedInPurge[table] {
			continue
		}
		uncovered = append(uncovered, table)
	}
	sort.Strings(uncovered)

	for _, table := range uncovered {
		detail := fmt.Sprintf("table %q (category %d) has no ON DELETE CASCADE from users and is not in explicitlyDeletedInPurge", table, GDPRRegistry[table])
		// Provide actionable hint.
		hint := " — add CASCADE to the FK, or add to explicitlyDeletedInPurge + DeleteUserData"
		t.Errorf("%s%s", detail, hint)
	}

	// Reverse check: warn about explicitlyDeletedInPurge entries that are not in the registry.
	for table := range explicitlyDeletedInPurge {
		if _, ok := GDPRRegistry[table]; !ok {
			t.Errorf("explicitlyDeletedInPurge contains %q but it is not in GDPRRegistry — stale entry?", table)
		}
	}

	// Reverse check: warn about explicitlyDeletedInPurge entries that actually have CASCADE.
	for table := range explicitlyDeletedInPurge {
		if cascadeTables[table] {
			lines := []string{
				fmt.Sprintf("table %q is in explicitlyDeletedInPurge but also has ON DELETE CASCADE", table),
				" — the explicit delete is redundant (unless it's a TimescaleDB hypertable)",
			}
			t.Logf("INFO: %s", strings.Join(lines, ""))
		}
	}
}
