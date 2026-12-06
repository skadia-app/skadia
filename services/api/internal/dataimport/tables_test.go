package dataimport

import (
	"context"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestFKMapCompleteness(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)

	// Query all FK columns from the public schema.
	rows, err := pool.Query(ctx, `
		SELECT tc.table_name, kcu.column_name
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
			ON tc.constraint_name = kcu.constraint_name
			AND tc.table_schema = kcu.table_schema
		WHERE tc.constraint_type = 'FOREIGN KEY'
			AND tc.table_schema = 'public'
		ORDER BY tc.table_name, kcu.column_name
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	// Build lookup from ExportedTableSpecs.
	exportedSet := make(map[string]bool)
	fkMap := make(map[string]map[string]bool)
	// Columns that are handled implicitly (re-keyed via the user column path).
	skipColumns := map[string]bool{
		"user_id":    true,
		"created_by": true,
	}
	for _, spec := range ExportedTableSpecs() {
		exportedSet[spec.Name] = true
		fkSet := make(map[string]bool)
		for _, fk := range spec.FKFields {
			fkSet[fk] = true
		}
		// Deferred FKs are also covered (set NULL then updated in Phase 5b).
		for _, d := range spec.Deferred {
			fkSet[d] = true
		}
		// file_attachments.entity_id is resolved dynamically (polymorphic FK).
		if spec.Name == "file_attachments" {
			fkSet["entity_id"] = true
		}
		fkMap[spec.Name] = fkSet
		if userCol := getUserCol(spec); userCol != "" {
			skipColumns[userCol] = true
		}
	}

	// Tables that are explicitly skipped or handled outside the engine.
	skipTables := map[string]bool{
		"best_efforts": true,
		"import_log":   true,
		"users":        true,
		"user_files":   true, // handled via ShadowFS.Put()
	}

	var missing []string
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		if !exportedSet[table] || skipTables[table] || skipColumns[col] {
			continue
		}
		fkSet := fkMap[table]
		if fkSet == nil || !fkSet[col] {
			missing = append(missing, table+"."+col)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if len(missing) > 0 {
		t.Errorf("FK columns missing from fkFields/Deferred map (these IDs won't be remapped, causing data corruption):")
		for _, m := range missing {
			t.Errorf("  - %s", m)
		}
	}
}

// TestFileRefColumnsCompleteness verifies that every FK column pointing to
// user_files is listed in fileRefColumns. Missing entries would cause
// phantom UUID generation for files that weren't in the export.
// TestJSONBRemapKeysCompleteness verifies that jsonbRemapKeys contains all
// known UUID-referencing keys used in JSONB columns (automation_rules actions,
// conditions, condition_groups). When adding new UUID-referencing fields to
// automation rules, add them here AND to jsonbRemapKeys.
func TestJSONBRemapKeysCompleteness(t *testing.T) {
	// Known UUID-referencing keys in automation_rules JSONB columns.
	// Derived from rules/engine.go:
	//   actionParams: gear_id (set_gear), tag_id (add_tag / remove_tag)
	//   conditionValue: segment_id (has_segment_effort, segment_effort_rank, segment_effort_time_s)
	knownUUIDKeys := []string{"gear_id", "tag_id", "segment_id"}

	for _, key := range knownUUIDKeys {
		if !jsonbRemapKeys[key] {
			t.Errorf("jsonbRemapKeys missing %q — JSONB UUID references will not be remapped during import", key)
		}
	}

	// Reverse check: no stale entries.
	for key := range jsonbRemapKeys {
		found := false
		for _, k := range knownUUIDKeys {
			if k == key {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("jsonbRemapKeys has %q but it's not in the known UUID key list — remove if no longer used", key)
		}
	}
}

func TestFileRefColumnsCompleteness(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)

	// Find all FK columns that reference user_files.
	rows, err := pool.Query(ctx, `
		SELECT tc.table_name, kcu.column_name
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
			ON tc.constraint_name = kcu.constraint_name
			AND tc.table_schema = kcu.table_schema
		JOIN information_schema.constraint_column_usage ccu
			ON tc.constraint_name = ccu.constraint_name
			AND tc.table_schema = ccu.table_schema
		WHERE tc.constraint_type = 'FOREIGN KEY'
			AND tc.table_schema = 'public'
			AND ccu.table_name = 'user_files'
		ORDER BY tc.table_name, kcu.column_name
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	// Build set of exported tables.
	exportedSet := make(map[string]bool)
	for _, spec := range ExportedTableSpecs() {
		exportedSet[spec.Name] = true
	}

	skipTables := map[string]bool{
		"user_files": true, // Self-reference or handled by ShadowFS
	}

	var missing []string
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		if !exportedSet[table] || skipTables[table] {
			continue
		}
		if !isFileRefColumn(table, col) {
			missing = append(missing, table+"."+col)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if len(missing) > 0 {
		t.Errorf("FK columns referencing user_files missing from fileRefColumns (would generate phantom UUIDs):")
		for _, m := range missing {
			t.Errorf("  - %s", m)
		}
	}
}

// TestOptionalRefColumnsRules guards the invariants prepareRow relies on when
// it resolves optionalRefColumns with IDMap.GetIfExists: the target must
// already be imported when the referencing row is prepared, otherwise a valid
// reference would be cleared silently.
func TestOptionalRefColumnsRules(t *testing.T) {
	tables := append(allTables(), healthTables()...)
	position := make(map[string]int, len(tables))
	for i, spec := range tables {
		position[spec.Name] = i
	}

	for table, cols := range optionalRefColumns {
		pos, ok := position[table]
		if !ok {
			t.Errorf("optionalRefColumns: table %q is not an import table", table)
			continue
		}
		spec := tables[pos]
		if spec.Skip {
			t.Errorf("optionalRefColumns: table %q is skipped on import", table)
		}
		for col, target := range cols {
			name := table + "." + col
			if !slices.Contains(spec.FKFields, col) {
				t.Errorf("%s: not listed in FKFields, prepareRow never resolves it", name)
			}
			if isDeferred(spec, col) {
				t.Errorf("%s: also listed in Deferred", name)
			}
			if isFileRefColumn(table, col) {
				t.Errorf("%s: also listed in fileRefColumns", name)
			}
			if target == table {
				t.Errorf("%s: same-table reference needs Deferred", name)
				continue
			}
			targetPos, ok := position[target]
			if !ok {
				t.Errorf("%s: target table %q is not an import table", name, target)
				continue
			}
			targetSpec := tables[targetPos]
			if targetSpec.Skip {
				t.Errorf("%s: target table %q is skipped on import", name, target)
			}
			if targetSpec.Phase > spec.Phase ||
				(targetSpec.Phase == spec.Phase && targetPos > pos) {
				t.Errorf("%s: target %q (phase %d) is imported after %q (phase %d)",
					name, target, targetSpec.Phase, table, spec.Phase)
			}
		}
	}
}
