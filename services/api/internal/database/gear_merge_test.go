package database

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func gearMergeCreateGear(t *testing.T, db *DB, userID, name string) string {
	t.Helper()
	g, err := db.CreateGear(t.Context(), userID, &model.GearCreate{Name: name, Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear %s: %v", name, err)
	}
	return g.ID
}

func gearMergeInsert(t *testing.T, db *DB, query string, args ...any) string {
	t.Helper()
	var id string
	if err := db.Pool.QueryRow(t.Context(), query, args...).Scan(&id); err != nil {
		t.Fatalf("insert fixture: %v\n%s", err, query)
	}
	return id
}

// mergeGearNow merges without a confirmed preview.
func mergeGearNow(ctx context.Context, db *DB, userID, primaryID, secondaryID string) error {
	_, err := db.runGearMerge(ctx, userID, primaryID, secondaryID, acceptGearMerge)
	return err
}

func acceptGearMerge(GearMergePreview) error { return nil }

// gearMergeDocument stores a receipt with a registered file for gearID.
func gearMergeDocument(t *testing.T, db *DB, userID, gearID string) (docID, fileID string) {
	t.Helper()
	fileID = gearMergeInsert(t, db, `
		INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type,
		                        file_name, size_bytes, parent_type, parent_id)
		VALUES ($1, 'document', 'local', $2, 'application/pdf', 'receipt.pdf', 128, 'gear', $3)
		RETURNING id`, userID, userID+"/documents/"+uuid.NewString()+".pdf", gearID)
	docID = gearMergeInsert(t, db, `
		INSERT INTO gear_documents (user_id, gear_id, doc_type, original_filename, content_type,
		                            file_size_bytes, document_amount, file_id)
		VALUES ($1, $2, 'receipt', 'receipt.pdf', 'application/pdf', 128, 49.90, $3)
		RETURNING id`, userID, gearID, fileID)
	return docID, fileID
}

func gearMergeComponent(t *testing.T, db *DB, gearID, name string) string {
	t.Helper()
	return gearMergeInsert(t, db, `
		INSERT INTO gear_components (gear_id, name, type, slot_key, installed_at)
		VALUES ($1, $2, 'chain', 'chain', now())
		RETURNING id`, gearID, name)
}

func gearMergeGearOf(t *testing.T, db *DB, table, idColumn, id string) string {
	t.Helper()
	var gearID *string
	err := db.Pool.QueryRow(t.Context(),
		`SELECT gear_id::text FROM `+table+` WHERE `+idColumn+` = $1`, id).Scan(&gearID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "<row missing>"
	}
	if err != nil {
		t.Fatalf("%s row %s: %v", table, id, err)
	}
	if gearID == nil {
		return ""
	}
	return *gearID
}

func gearMergeRowExists(t *testing.T, db *DB, query string, args ...any) bool {
	t.Helper()
	var ok bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT EXISTS(`+query+`)`, args...).Scan(&ok); err != nil {
		t.Fatalf("exists query: %v", err)
	}
	return ok
}

// TestMergeGearKeepsDependentRecords merges a duplicate that owns rows in every
// table referencing gear and checks that all of them now belong to the
// surviving item instead of being removed with the duplicate.
func TestMergeGearKeepsDependentRecords(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()

	primary := gearMergeCreateGear(t, db, userID, "Trail bike")
	secondary := gearMergeCreateGear(t, db, userID, "Trail bike (copy)")

	// Receipt with a stored file, also recorded as the duplicate's source.
	docID, _ := gearMergeDocument(t, db, userID, secondary)
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET source_document_id = $2 WHERE id = $1`, secondary, docID); err != nil {
		t.Fatalf("set source document: %v", err)
	}

	// Chain rotation: a group on the duplicate with one member chain.
	chain := gearMergeComponent(t, db, secondary, "Chain A")
	groupID := gearMergeInsert(t, db, `
		INSERT INTO chain_rotation_groups (user_id, gear_id, name, swap_interval_km)
		VALUES ($1, $2, 'Chains', 500) RETURNING id`, userID, secondary)
	memberID := gearMergeInsert(t, db, `
		INSERT INTO chain_rotation_members (group_id, component_id, position, is_active)
		VALUES ($1, $2, 1, true) RETURNING id`, groupID, chain)

	// Installation history and a swap event of that chain on the duplicate.
	installID := gearMergeInsert(t, db, `
		INSERT INTO component_assignments (component_id, gear_id, installed_at)
		VALUES ($1, $2, now() - interval '30 days') RETURNING id`, chain, secondary)
	swapID := gearMergeInsert(t, db, `
		INSERT INTO gear_component_swap_events (user_id, gear_id, slot_key, new_component_id, swap_date)
		VALUES ($1, $2, 'chain', $3, now() - interval '30 days') RETURNING id`, userID, secondary, chain)

	// Setups: both items have an active one; the surviving item keeps its own
	// active setup and receives the duplicate's as an inactive one.
	primarySetup := gearMergeInsert(t, db, `
		INSERT INTO bike_setups (gear_id, name, is_active) VALUES ($1, 'Primary setup', true) RETURNING id`, primary)
	secondarySetup := gearMergeInsert(t, db, `
		INSERT INTO bike_setups (gear_id, name, is_active) VALUES ($1, 'Copy setup', true) RETURNING id`, secondary)

	// Rule delivery state: one rule only fired for the duplicate, another
	// fired for both items.
	ruleOnly := gearMergeInsert(t, db, `
		INSERT INTO automation_rules (user_id, name, trigger_event, conditions, actions)
		VALUES ($1, 'Chain wear', 'on_gear_usage_update',
		        '[{"field":"gear_total_distance_m","op":"gte","value":1000}]'::jsonb, '[]'::jsonb)
		RETURNING id`, userID)
	ruleBoth := gearMergeInsert(t, db, `
		INSERT INTO automation_rules (user_id, name, trigger_event, conditions, actions)
		VALUES ($1, 'Service', 'on_gear_usage_update',
		        '[{"field":"gear_total_distance_m","op":"gte","value":2000}]'::jsonb, '[]'::jsonb)
		RETURNING id`, userID)
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO gear_rule_action_state (user_id, rule_id, gear_id, last_signature) VALUES
			($1, $2, $4, 'v2:only-copy'),
			($1, $3, $4, 'v2:both-copy'),
			($1, $3, $5, 'v2:both-primary')`,
		userID, ruleOnly, ruleBoth, secondary, primary); err != nil {
		t.Fatalf("insert rule action state: %v", err)
	}

	// Segment effort recorded with the duplicate.
	actID := gearMergeInsert(t, db, `
		INSERT INTO activities (id, user_id, sport_type, title, started_at, file_hash, visibility,
		                        enrichment_status, moving_time_s)
		VALUES (gen_random_uuid(), $1, 'cycling', 'merge effort', now(), $2, 'private', 'complete', 600)
		RETURNING id`, userID, "hash-merge-"+uuid.NewString()[:8])
	segID := gearMergeInsert(t, db, `
		INSERT INTO segments (created_by, name, sport_group, segment_type)
		VALUES ($1, 'merge segment', 'bike', 'standard') RETURNING id`, userID)
	segVersionID := gearMergeInsert(t, db, `
		INSERT INTO segment_versions (segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326), CURRENT_DATE, $2)
		RETURNING id`, segID, userID)
	effortStart := time.Now().UTC().Truncate(time.Microsecond)
	effortID := gearMergeInsert(t, db, `
		INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at,
		                             elapsed_time_s, sport_type, sub_type, in_leaderboard, gear_id)
		VALUES ($1, $2, $3, $4, $5, 120, 'cycling', 'generic', true, $6)
		RETURNING id`, segID, segVersionID, actID, userID, effortStart, secondary)
	// segment_efforts and segments do not cascade with the user: clean up
	// before the user row is removed.
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = db.Pool.Exec(bg, `DELETE FROM segment_efforts WHERE activity_id = $1`, actID)
		_, _ = db.Pool.Exec(bg, `DELETE FROM segment_versions WHERE segment_id = $1`, segID)
		_, _ = db.Pool.Exec(bg, `DELETE FROM segments WHERE id = $1`, segID)
		_, _ = db.Pool.Exec(bg, `DELETE FROM activities WHERE id = $1`, actID)
	})

	// The activity was recorded with the duplicate.
	assignmentID := gearMergeInsert(t, db, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES ($1, $2, $3, 'primary', 'user', 1) RETURNING id`, userID, actID, secondary)

	// Fields only the duplicate knows fill the surviving item's gaps.
	if _, err := db.Pool.Exec(ctx, `
		UPDATE gear SET purchase_price = 1200, currency = 'USD', purchase_date = DATE '2025-04-01',
		       garmin_gear_id = $2, attributes = '{"merge.size": "M"}'::jsonb,
		       modifiers = '{"merge.flag": true}'::jsonb
		 WHERE id = $1`, secondary, "provider-"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("set duplicate fields: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		UPDATE gear SET attributes = '{"merge.color": "red"}'::jsonb, applicable_sport_predicates = '[]'::jsonb,
		       purchase_date = DATE '2024-01-01'
		 WHERE id = $1`, primary); err != nil {
		t.Fatalf("set primary fields: %v", err)
	}
	var wantPredicates, wantExternal string
	if err := db.Pool.QueryRow(ctx, `SELECT applicable_sport_predicates::text, garmin_gear_id FROM gear WHERE id = $1`,
		secondary).Scan(&wantPredicates, &wantExternal); err != nil {
		t.Fatalf("read duplicate fields: %v", err)
	}

	if err := mergeGearNow(ctx, db, userID, primary, secondary); err != nil {
		t.Fatalf("MergeGear: %v", err)
	}

	if gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1`, secondary) {
		t.Fatal("duplicate gear still exists after merge")
	}
	for _, c := range []struct{ table, id string }{
		{"gear_documents", docID},
		{"gear_components", chain},
		{"chain_rotation_groups", groupID},
		{"component_assignments", installID},
		{"gear_component_swap_events", swapID},
		{"bike_setups", secondarySetup},
		{"bike_setups", primarySetup},
		{"activity_gear_assignments", assignmentID},
	} {
		if got := gearMergeGearOf(t, db, c.table, "id", c.id); got != primary {
			t.Errorf("%s %s gear_id = %q, want surviving gear %s", c.table, c.id, got, primary)
		}
	}
	if got := gearMergeGearOf(t, db, "segment_efforts", "id", effortID); got != primary {
		t.Errorf("segment effort gear_id = %q, want surviving gear %s", got, primary)
	}

	if !gearMergeRowExists(t, db, `SELECT FROM chain_rotation_members WHERE id = $1 AND group_id = $2 AND component_id = $3`,
		memberID, groupID, chain) {
		t.Error("chain rotation member was lost")
	}

	var fileStatus, fileParent string
	if err := db.Pool.QueryRow(ctx, `
		SELECT f.status, f.parent_id::text FROM gear_documents d JOIN user_files f ON f.id = d.file_id
		WHERE d.id = $1`, docID).Scan(&fileStatus, &fileParent); err != nil {
		t.Errorf("document file after merge: %v", err)
	} else if fileStatus != "active" || fileParent != primary {
		t.Errorf("document file = (%s, parent %s), want (active, parent %s)", fileStatus, fileParent, primary)
	}

	var (
		price, currency, purchaseDate, external, predicates string
		attributes, modifiers                               map[string]any
	)
	if err := db.Pool.QueryRow(ctx, `
		SELECT purchase_price::text, currency, purchase_date::text, garmin_gear_id,
		       applicable_sport_predicates::text, attributes, modifiers
		  FROM gear WHERE id = $1`, primary).Scan(&price, &currency, &purchaseDate, &external,
		&predicates, &attributes, &modifiers); err != nil {
		t.Fatalf("read surviving gear fields: %v", err)
	}
	// The purchase moves as a whole, so its date replaces the kept item's
	// date that had no price.
	if price != "1200.00" || currency != "USD" || purchaseDate != "2025-04-01" {
		t.Errorf("purchase = (%s %s, %s), want (1200.00 USD, 2025-04-01)", price, currency, purchaseDate)
	}
	if external != wantExternal {
		t.Errorf("provider id = %q, want %q", external, wantExternal)
	}
	if predicates != wantPredicates {
		t.Errorf("applicable sports = %s, want %s", predicates, wantPredicates)
	}
	if attributes["merge.size"] != "M" || attributes["merge.color"] != "red" {
		t.Errorf("attributes = %v, want both items' attributes", attributes)
	}
	if modifiers["merge.flag"] != true {
		t.Errorf("modifiers = %v, want the duplicate's modifier", modifiers)
	}

	var sourceDoc *string
	if err := db.Pool.QueryRow(ctx, `SELECT source_document_id::text FROM gear WHERE id = $1`, primary).Scan(&sourceDoc); err != nil {
		t.Fatalf("read primary source document: %v", err)
	}
	if sourceDoc == nil || *sourceDoc != docID {
		t.Errorf("primary source_document_id = %v, want %s", sourceDoc, docID)
	}

	var activeSetups []string
	rows, err := db.Pool.Query(ctx, `SELECT id::text FROM bike_setups WHERE gear_id = $1 AND is_active ORDER BY id`, primary)
	if err != nil {
		t.Fatalf("read active setups: %v", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan setup: %v", err)
		}
		activeSetups = append(activeSetups, id)
	}
	rows.Close()
	if len(activeSetups) != 1 || activeSetups[0] != primarySetup {
		t.Errorf("active setups on surviving gear = %v, want only %s", activeSetups, primarySetup)
	}

	for _, c := range []struct{ rule, want string }{
		{ruleOnly, "v2:only-copy"},
		{ruleBoth, "v2:both-primary"},
	} {
		var sig string
		if err := db.Pool.QueryRow(ctx,
			`SELECT last_signature FROM gear_rule_action_state WHERE rule_id = $1 AND gear_id = $2`,
			c.rule, primary).Scan(&sig); err != nil {
			t.Errorf("rule %s delivery state on surviving gear: %v", c.rule, err)
			continue
		}
		if sig != c.want {
			t.Errorf("rule %s signature = %q, want %q", c.rule, sig, c.want)
		}
	}
}

// TestMergeGearRejectsMergeIntoItself guards against deleting an item (and
// everything attached to it) when it is named as both sides of a merge.
func TestMergeGearRejectsMergeIntoItself(t *testing.T) {
	db, userID := gearTestDB(t)
	gearID := gearMergeCreateGear(t, db, userID, "Gravel bike")
	docID, _ := gearMergeDocument(t, db, userID, gearID)

	if err := mergeGearNow(t.Context(), db, userID, gearID, gearID); !errors.Is(err, ErrGearMergeSelf) {
		t.Errorf("MergeGear(item, item) = %v, want ErrGearMergeSelf", err)
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1`, gearID) {
		t.Fatal("gear was deleted by a merge into itself")
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear_documents WHERE id = $1 AND gear_id = $2`, docID, gearID) {
		t.Error("document was lost by a merge into itself")
	}
}

// TestMergeGearHandlesEveryGearReference fails when a column gains a foreign
// key to gear(id) without a matching move in gearMergeMoves; its rows would
// otherwise be deleted or detached together with the merged duplicate.
func TestMergeGearHandlesEveryGearReference(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	// Hypertable chunks copy their parent's foreign keys; they live in the
	// extension's internal schemas and follow the parent table.
	rows, err := db.Pool.Query(t.Context(), `
		SELECT DISTINCT n.nspname::text, c.relname::text, a.attname::text
		  FROM pg_constraint k
		  JOIN pg_class c ON c.oid = k.conrelid
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		  JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = ANY (k.conkey)
          JOIN pg_attribute target ON target.attrelid=k.confrelid AND target.attname='id'
           AND target.attnum=k.confkey[array_position(k.conkey,a.attnum)]
		 WHERE k.contype = 'f' AND k.confrelid = 'gear'::regclass
		   AND n.nspname NOT LIKE '\_timescaledb%'
		 ORDER BY 1, 2, 3`)
	if err != nil {
		t.Fatalf("list gear references: %v", err)
	}
	type ref struct{ Schema, Table, Column string }
	referencing, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ref])
	if err != nil {
		t.Fatalf("scan gear references: %v", err)
	}
	if len(referencing) == 0 {
		t.Fatal("found no foreign keys to gear(id)")
	}
	var schema string
	if err := db.Pool.QueryRow(t.Context(), `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("current schema: %v", err)
	}

	handled := map[string]bool{}
	for _, m := range gearMergeMoves {
		handled[m.table+"."+m.column] = true
	}
	for _, r := range referencing {
		key := r.Table + "." + r.Column
		if r.Schema != schema {
			t.Errorf("%s.%s references gear(id) from another schema; MergeGear only moves %s tables", r.Schema, key, schema)
			continue
		}
		if !handled[key] {
			t.Errorf("%s references gear(id) but MergeGear does not move its rows (add it to gearMergeMoves)", key)
		}
		delete(handled, key)
	}
	for key := range handled {
		t.Errorf("gearMergeMoves lists %s, which does not reference gear(id)", key)
	}
}

// TestMergeGearRequiresBothItemsInAccount checks that a merge only accepts
// items of the account it runs for and leaves every row unchanged otherwise.
func TestMergeGearRequiresBothItemsInAccount(t *testing.T) {
	db, owner := gearTestDB(t)
	_, other := gearTestDB(t)
	ctx := t.Context()

	ownGear := gearMergeCreateGear(t, db, owner, "Road bike")
	ownDuplicate := gearMergeCreateGear(t, db, owner, "Road bike (copy)")
	ownChain := gearMergeComponent(t, db, ownDuplicate, "Chain A")
	ownDoc, _ := gearMergeDocument(t, db, owner, ownDuplicate)

	otherGear := gearMergeCreateGear(t, db, other, "Commuter")
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET brand = 'Brand B', notes = 'notes B' WHERE id = $1`, otherGear); err != nil {
		t.Fatalf("set fields: %v", err)
	}
	otherChain := gearMergeComponent(t, db, otherGear, "Chain B")
	otherDoc, _ := gearMergeDocument(t, db, other, otherGear)

	for _, c := range []struct {
		name               string
		primary, secondary string
	}{
		{"duplicate outside the account", ownGear, otherGear},
		{"surviving item outside the account", otherGear, ownDuplicate},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := mergeGearNow(ctx, db, owner, c.primary, c.secondary); !errors.Is(err, ErrGearNotFound) {
				t.Fatalf("MergeGear = %v, want ErrGearNotFound", err)
			}
		})
	}

	for _, c := range []struct{ table, id, want string }{
		{"gear_components", otherChain, otherGear},
		{"gear_documents", otherDoc, otherGear},
		{"gear_components", ownChain, ownDuplicate},
		{"gear_documents", ownDoc, ownDuplicate},
	} {
		if got := gearMergeGearOf(t, db, c.table, "id", c.id); got != c.want {
			t.Errorf("%s %s gear_id = %q, want unchanged %s", c.table, c.id, got, c.want)
		}
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1 AND user_id = $2`, ownDuplicate, owner) {
		t.Error("item was deleted by a rejected merge")
	}
	if gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1 AND (brand IS NOT NULL OR notes IS NOT NULL)`, ownGear) {
		t.Error("fields were filled by a rejected merge")
	}
}

func gearMergeActivity(t *testing.T, db *DB, userID string) string {
	t.Helper()
	actID := gearMergeInsert(t, db, `
		INSERT INTO activities (id, user_id, sport_type, title, started_at, file_hash, visibility,
		                        enrichment_status, moving_time_s)
		VALUES (gen_random_uuid(), $1, 'cycling', 'merge ride', now(), $2, 'private', 'complete', 600)
		RETURNING id`, userID, "hash-merge-"+uuid.NewString()[:12])
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
	})
	return actID
}

func gearMergeAssign(t *testing.T, db *DB, userID, actID, gearID, role string, age time.Duration) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source, quantity, created_at)
		VALUES ($1, $2, $3, $4, 'user', 1, now() - $5::interval)`,
		userID, actID, gearID, role, fmt.Sprintf("%d seconds", int(age.Seconds()))); err != nil {
		t.Fatalf("assign gear: %v", err)
	}
}

// TestMergeGearRejectsConflicts covers merges that would need a decision:
// each is rejected with its reason and leaves both items untouched.
func TestMergeGearRejectsConflicts(t *testing.T) {
	exec := func(t *testing.T, db *DB, query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatalf("setup: %v\n%s", err, query)
		}
	}
	cases := []struct {
		name   string
		reason string
		setup  func(t *testing.T, db *DB, userID, primary, secondary string)
	}{
		{"different type", GearMergeConflictType, func(t *testing.T, db *DB, _, _, secondary string) {
			exec(t, db, `UPDATE gear SET type = 'shoes' WHERE id = $1`, secondary)
		}},
		{"different scope", GearMergeConflictScope, func(t *testing.T, db *DB, _, _, secondary string) {
			exec(t, db, `UPDATE gear SET scope = scope || '-other' WHERE id = $1`, secondary)
		}},
		{"two purchases", GearMergeConflictPurchase, func(t *testing.T, db *DB, _, primary, secondary string) {
			exec(t, db, `UPDATE gear SET purchase_price = 900 WHERE id = $1`, primary)
			exec(t, db, `UPDATE gear SET purchase_price = 950 WHERE id = $1`, secondary)
		}},
		{"same price, other purchase date", GearMergeConflictPurchase, func(t *testing.T, db *DB, _, primary, secondary string) {
			exec(t, db, `UPDATE gear SET purchase_price = 900, purchase_date = DATE '2025-01-01' WHERE id = $1`, primary)
			exec(t, db, `UPDATE gear SET purchase_price = 900, purchase_date = DATE '2025-02-01' WHERE id = $1`, secondary)
		}},
		{"two provider ids", GearMergeConflictExternalID, func(t *testing.T, db *DB, _, primary, secondary string) {
			exec(t, db, `UPDATE gear SET garmin_gear_id = 'provider-' || id::text WHERE id IN ($1, $2)`, primary, secondary)
		}},
		{"attribute values differ", GearMergeConflictAttributes, func(t *testing.T, db *DB, _, primary, secondary string) {
			exec(t, db, `UPDATE gear SET attributes = '{"merge.size": "M"}'::jsonb WHERE id = $1`, primary)
			exec(t, db, `UPDATE gear SET attributes = '{"merge.size": "L"}'::jsonb WHERE id = $1`, secondary)
		}},
		{"modifier values differ", GearMergeConflictModifiers, func(t *testing.T, db *DB, _, primary, secondary string) {
			exec(t, db, `UPDATE gear SET modifiers = '{"merge.flag": true}'::jsonb WHERE id = $1`, primary)
			exec(t, db, `UPDATE gear SET modifiers = '{"merge.flag": false}'::jsonb WHERE id = $1`, secondary)
		}},
		{"different sports", GearMergeConflictSportPredicates, func(t *testing.T, db *DB, _, primary, secondary string) {
			exec(t, db, `UPDATE gear SET applicable_sport_predicates = '[{"sport_type": "cycling"}]'::jsonb WHERE id = $1`, primary)
			exec(t, db, `UPDATE gear SET applicable_sport_predicates = '[{"sport_type": "running"}]'::jsonb WHERE id = $1`, secondary)
		}},
		{"activity with contradicting details", GearMergeConflictActivities, func(t *testing.T, db *DB, userID, primary, secondary string) {
			act := gearMergeActivity(t, db, userID)
			gearMergeAssign(t, db, userID, act, secondary, "primary", 0)
			gearMergeAssign(t, db, userID, act, primary, "accessory", 0)
			exec(t, db, `UPDATE activity_gear_assignments SET distance_m_override = CASE gear_id WHEN $1 THEN 9000 ELSE 8000 END
			 WHERE activity_id = $2`, primary, act)
		}},
		{"active components in one slot", GearMergeConflictComponentSlot, func(t *testing.T, db *DB, _, primary, secondary string) {
			gearMergeComponent(t, db, primary, "Chain A")
			gearMergeComponent(t, db, secondary, "Chain B")
		}},
		{"two chain rotations", GearMergeConflictChainRotation, func(t *testing.T, db *DB, userID, primary, secondary string) {
			exec(t, db, `INSERT INTO chain_rotation_groups (user_id, gear_id, name) VALUES ($1, $2, 'A'), ($1, $3, 'B')`,
				userID, primary, secondary)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, userID := gearTestDB(t)
			primary := gearMergeCreateGear(t, db, userID, "Gravel bike")
			secondary := gearMergeCreateGear(t, db, userID, "Gravel bike (copy)")
			docID, _ := gearMergeDocument(t, db, userID, secondary)
			c.setup(t, db, userID, primary, secondary)

			err := mergeGearNow(t.Context(), db, userID, primary, secondary)
			conflict, ok := errors.AsType[*GearMergeConflict](err)
			if !ok || !errors.Is(err, ErrGearMergeConflict) {
				t.Fatalf("MergeGear = %v, want a merge conflict", err)
			}
			if conflict.Reason != c.reason {
				t.Errorf("conflict reason = %q, want %q", conflict.Reason, c.reason)
			}
			if !gearMergeRowExists(t, db, `SELECT FROM gear_documents WHERE id = $1 AND gear_id = $2`, docID, secondary) {
				t.Error("rejected merge moved or removed the duplicate's document")
			}
		})
	}
}

// TestMergeGearWaitsForAssignmentWriters runs a merge while another
// transaction holds an importing activity of the duplicate and then locks
// the gear rows, the order assignment writers and the import trigger use.
// The merge must wait for it and succeed instead of deadlocking.
func TestMergeGearWaitsForAssignmentWriters(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	primary := gearMergeCreateGear(t, db, userID, "Touring bike")
	secondary := gearMergeCreateGear(t, db, userID, "Touring bike (copy)")
	act := gearMergeActivity(t, db, userID)
	gearMergeAssign(t, db, userID, act, secondary, "primary", 0)
	// While the activity is still being imported, assignment changes also
	// register the gear on the activity (and lock it) in the import trigger.
	if _, err := db.Pool.Exec(ctx, `
		UPDATE activities SET rule_unavailable_sources = array_append(rule_unavailable_sources, 'processing')
		 WHERE id = $1`, act); err != nil {
		t.Fatalf("mark activity as importing: %v", err)
	}

	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin writer: %v", err)
	}
	defer writer.Rollback(context.Background()) //nolint:errcheck
	var writerPID int
	if err := writer.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatalf("writer pid: %v", err)
	}
	if _, err := writer.Exec(ctx, `SELECT id FROM activities WHERE id = $1 FOR UPDATE`, act); err != nil {
		t.Fatalf("writer locks activity: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- mergeGearNow(ctx, db, userID, primary, secondary) }()

	gearMergeWaitForBlock(t, db, writerPID, done)

	if _, err := writer.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
		t.Fatalf("writer lock timeout: %v", err)
	}
	if _, err := lockGear(ctx, writer, userID, []string{primary, secondary}); err != nil {
		t.Fatalf("writer locks gear after the activity: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("writer commit: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("MergeGear: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("merge did not finish after the writer committed")
	}
	if got := gearMergeGearOf(t, db, "activity_gear_assignments", "activity_id", act); got != primary {
		t.Errorf("assignment gear_id = %q, want %s", got, primary)
	}
}

// TestMergeGearAbortsWhenAReferenceRemains keeps the duplicate when a row
// the moves do not cover still points at it, instead of letting the delete
// cascade to that row.
func TestMergeGearAbortsWhenAReferenceRemains(t *testing.T) {
	db, userID := gearTestDB(t)
	_, other := gearTestDB(t)
	primary := gearMergeCreateGear(t, db, userID, "Fat bike")
	secondary := gearMergeCreateGear(t, db, userID, "Fat bike (copy)")
	// An inconsistent row of another account that points at the duplicate.
	strayDoc, _ := gearMergeDocument(t, db, other, secondary)

	err := mergeGearNow(t.Context(), db, userID, primary, secondary)
	if err == nil || errors.Is(err, ErrGearMergeConflict) || errors.Is(err, ErrGearNotFound) {
		t.Fatalf("MergeGear = %v, want an internal error", err)
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1`, secondary) {
		t.Error("duplicate was deleted although a reference remained")
	}
	if got := gearMergeGearOf(t, db, "gear_documents", "id", strayDoc); got != secondary {
		t.Errorf("remaining document gear_id = %q, want unchanged %s", got, secondary)
	}
}

// TestMergeGearAcceptsEquivalentValues merges items whose purchase,
// attributes and applicable sports are the same, written differently.
func TestMergeGearAcceptsEquivalentValues(t *testing.T) {
	db, userID := gearTestDB(t)
	primary := gearMergeCreateGear(t, db, userID, "Allroad bike")
	secondary := gearMergeCreateGear(t, db, userID, "Allroad bike (copy)")
	for _, c := range []struct{ id, predicates string }{
		{primary, `[{"sport_type": "cycling"}, {"sport_type": "running"}]`},
		{secondary, `[{"sport_type": "running"}, {"sport_type": "cycling"}]`},
	} {
		if _, err := db.Pool.Exec(t.Context(), `
			UPDATE gear SET purchase_price = 900, currency = 'EUR', purchase_date = DATE '2025-01-01',
			       attributes = '{"merge.size": "M"}'::jsonb, applicable_sport_predicates = $2::jsonb
			 WHERE id = $1`, c.id, c.predicates); err != nil {
			t.Fatalf("set fields: %v", err)
		}
	}
	if err := mergeGearNow(t.Context(), db, userID, primary, secondary); err != nil {
		t.Fatalf("MergeGear: %v", err)
	}
}

// TestMergeGearReportsBusyOnLockTimeout keeps the duplicate locked by another
// transaction: the merge gives up after its lock timeout and changes nothing.
func TestMergeGearReportsBusyOnLockTimeout(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	primary := gearMergeCreateGear(t, db, userID, "Single speed")
	secondary := gearMergeCreateGear(t, db, userID, "Single speed (copy)")

	previous := gearMergeLockTimeout
	gearMergeLockTimeout = "200ms"
	t.Cleanup(func() { gearMergeLockTimeout = previous })

	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer holder.Rollback(context.Background()) //nolint:errcheck
	if _, err := holder.Exec(ctx, `SELECT id FROM gear WHERE id = $1 FOR UPDATE`, secondary); err != nil {
		t.Fatalf("hold duplicate: %v", err)
	}

	err = mergeGearNow(ctx, db, userID, primary, secondary)
	if conflict, ok := errors.AsType[*GearMergeConflict](err); !ok || conflict.Reason != GearMergeConflictBusy {
		t.Fatalf("MergeGear = %v, want a busy conflict", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1`, secondary) {
		t.Error("duplicate was deleted by a merge that timed out")
	}
}

// TestMergeGearRetriesWhenAssignmentsChange assigns the duplicate to a new
// activity while the merge waits for the gear rows. The merge must start
// over so that it also holds that activity before moving its assignment.
func TestMergeGearRetriesWhenAssignmentsChange(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	primary := gearMergeCreateGear(t, db, userID, "Tandem")
	secondary := gearMergeCreateGear(t, db, userID, "Tandem (copy)")
	act := gearMergeActivity(t, db, userID)

	var retries atomic.Int32
	gearMergeOnRetry = func() { retries.Add(1) }
	t.Cleanup(func() { gearMergeOnRetry = nil })

	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin writer: %v", err)
	}
	defer writer.Rollback(context.Background()) //nolint:errcheck
	var writerPID int
	if err := writer.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatalf("writer pid: %v", err)
	}
	if _, err := lockGear(ctx, writer, userID, []string{primary, secondary}); err != nil {
		t.Fatalf("writer locks gear: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- mergeGearNow(ctx, db, userID, primary, secondary) }()
	gearMergeWaitForBlock(t, db, writerPID, done)

	if _, err := writer.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES ($1, $2, $3, 'primary', 'user', 1)`, userID, act, secondary); err != nil {
		t.Fatalf("writer assigns duplicate: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("writer commit: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("MergeGear: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("merge did not finish")
	}
	if retries.Load() == 0 {
		t.Error("merge did not start over after the assignments changed")
	}
	if got := gearMergeGearOf(t, db, "activity_gear_assignments", "activity_id", act); got != primary {
		t.Errorf("assignment gear_id = %q, want %s", got, primary)
	}
}

// gearMergeWaitForBlock waits until a backend is blocked by blockerPID.
func gearMergeWaitForBlock(t *testing.T, db *DB, blockerPID int, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err := db.Pool.QueryRow(t.Context(), `
			SELECT EXISTS (SELECT FROM pg_stat_activity
			                WHERE datname = current_database() AND wait_event_type = 'Lock'
			                  AND $1 = ANY (pg_blocking_pids(pid)))`, blockerPID).Scan(&waiting); err != nil {
			t.Fatalf("poll lock waits: %v", err)
		}
		if waiting {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("merge finished while the other transaction held its locks: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("merge never waited for the other transaction")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
