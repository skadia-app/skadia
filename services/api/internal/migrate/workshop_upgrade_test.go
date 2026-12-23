package migrate

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// textRows reads a query of two text columns into a map.
func textRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var key, value string
	if _, err := pgx.ForEachRow(rows, []any{&key, &value}, func() error {
		if _, twice := out[key]; twice {
			return fmt.Errorf("%s appears twice", key)
		}
		out[key] = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// schemaObjects describes every column, constraint, index, trigger, policy,
// function and access right of the public schema.
func schemaObjects(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	return textRows(t, pool, `
 SELECT 'column '||c.relname||'.'||a.attname, format_type(a.atttypid,a.atttypmod)||' '||a.attnotnull||' '||coalesce(pg_get_expr(d.adbin,d.adrelid),'')||' '||coalesce(a.attacl::text,'')
 FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum
 WHERE c.relnamespace='public'::regnamespace AND c.relkind IN ('r','p','v','m') AND a.attnum>0 AND NOT a.attisdropped
 UNION ALL SELECT 'table '||relname, relrowsecurity||' '||relforcerowsecurity||' '||coalesce(relacl::text,'')
 FROM pg_class WHERE relnamespace='public'::regnamespace AND relkind IN ('r','p','v','m')
 UNION ALL SELECT 'constraint '||conrelid::regclass||'.'||conname, pg_get_constraintdef(oid)
 FROM pg_constraint WHERE connamespace='public'::regnamespace
 UNION ALL SELECT 'index '||indexname, indexdef FROM pg_indexes WHERE schemaname='public'
 UNION ALL SELECT 'trigger '||tgrelid::regclass||'.'||tgname, pg_get_triggerdef(oid)
 FROM pg_trigger WHERE NOT tgisinternal AND tgrelid IN (SELECT oid FROM pg_class WHERE relnamespace='public'::regnamespace)
 UNION ALL SELECT 'policy '||tablename||'.'||policyname, concat_ws(' ',permissive,roles::text,cmd,qual,'|',with_check) FROM pg_policies WHERE schemaname='public'
 UNION ALL SELECT 'function '||p.oid::regprocedure, pg_get_functiondef(p.oid)||coalesce(p.proacl::text,'')
 FROM pg_proc p WHERE p.pronamespace='public'::regnamespace AND p.prokind IN ('f','p')
   AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.objid=p.oid AND d.deptype='e')`)
}

// equipmentRows returns each older equipment record of the account, without
// the columns the workshop adds.
func equipmentRows(t *testing.T, pool *pgxpool.Pool, owner string) map[string]string {
	t.Helper()
	part := `JOIN gear_components c ON c.id=r.component_id JOIN gear g ON g.id=c.gear_id WHERE g.user_id=$1`
	var queries []string
	for table, from := range map[string]string{
		"gear":                       `WHERE r.user_id=$1`,
		"gear_components":            `JOIN gear g ON g.id=r.gear_id WHERE g.user_id=$1`,
		"component_assignments":      part,
		"gear_component_swap_events": `WHERE r.user_id=$1`,
		"gear_service_intervals":     part,
		"gear_service_events":        part,
		"chain_rotation_groups":      `WHERE r.user_id=$1`,
		"chain_rotation_members":     part,
		"gear_documents":             `WHERE r.user_id=$1`,
		"bike_setups":                `JOIN gear g ON g.id=r.gear_id WHERE g.user_id=$1`,
		"gear_schema_definitions":    `WHERE r.user_id=$1`,
		"activity_gear_assignments":  `WHERE r.user_id=$1`,
	} {
		row := `to_jsonb(r)`
		if table == "gear_components" {
			row += `-'user_id'-'part_number'`
		}
		queries = append(queries, `SELECT '`+table+` '||r.id, (`+row+`)::text FROM `+table+` r `+from)
	}
	return textRows(t, pool, strings.Join(queries, ` UNION ALL `), owner)
}

func requireSame(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if value, ok := got[key]; !ok {
			t.Errorf("%s: %s is missing", what, key)
		} else if value != want[key] {
			t.Errorf("%s: %s\n got %s\nwant %s", what, key, value, want[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[key]; !ok {
			t.Errorf("%s: unexpected %s", what, key)
		}
	}
}

// An installation with older equipment data upgrades, downgrades and
// upgrades again without changing a record. The switch to the workshop
// history that follows keeps every total or explains its change.
func TestWorkshopUpgradeKeepsEquipment(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	pool := db.Pool

	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	first := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_workshop_inventory.up.sql") })
	last := slices.IndexFunc(all, func(m embeddedMigration) bool {
		return strings.HasSuffix(m.name, "_workshop_takeover_failures.up.sql")
	})
	if first < 1 || last < first {
		t.Fatal("workshop migrations not found")
	}
	if err := ensureSchemaMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	apply := func(migrations []embeddedMigration) {
		t.Helper()
		for _, m := range migrations {
			if err := applyPendingMigration(ctx, pool, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	apply(all[:first])

	owner, bare := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, bare} {
		if _, err := pool.Exec(ctx, `INSERT INTO users(id,username,email,email_verified,registration_source) VALUES($1,$2,$3,true,'test')`,
			id, "upgrade_"+id[:8], id+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	ids := testdb.SeedLegacyEquipment(t, pool, owner)
	schema, equipment := schemaObjects(t, pool), equipmentRows(t, pool, owner)

	workshopMigrations := all[first : last+1]
	apply(workshopMigrations)
	upgraded := schemaObjects(t, pool)
	requireSame(t, "upgrade", equipmentRows(t, pool, owner), equipment)
	// Deleting equipment takes its parts along, as before the upgrade. A part
	// left behind would rule out the downgrade.
	var sold string
	if err := pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Sold','bike','bike') RETURNING id`, bare).Scan(&sold); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Chain','chain')`, sold); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteGear(ctx, bare, sold); err != nil {
		t.Fatal(err)
	}
	for _, m := range slices.Backward(workshopMigrations) {
		down, err := os.ReadFile(filepath.Join("migrations", strings.Replace(m.name, ".up.", ".down.", 1)))
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, string(down))
			return err
		}); err != nil {
			t.Fatalf("downgrade %s: %v", m.name, err)
		}
	}
	downgraded := schemaObjects(t, pool)
	// Documents without a subject, possible since the upgrade, may stay.
	const subject = "constraint gear_documents.gear_documents_target_check"
	downgraded[subject] = strings.TrimSuffix(downgraded[subject], " NOT VALID")
	requireSame(t, "schema after the downgrade", downgraded, schema)
	requireSame(t, "downgrade", equipmentRows(t, pool, owner), equipment)
	apply(workshopMigrations)
	requireSame(t, "schema after the second upgrade", schemaObjects(t, pool), upgraded)
	requireSame(t, "second upgrade", equipmentRows(t, pool, owner), equipment)
	apply(all[last+1:])

	requireNumberedParts(t, pool, owner)
	requireReconciledSwitch(t, db, owner, ids)

	// An account without equipment switches too and has nothing to compare.
	if r, err := db.RunWorkshopTakeover(ctx, bare, database.WorkshopTakeoverOptions{}); err != nil || r.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("switch without equipment: %+v %v", r, err)
	}
	view, err := db.WorkshopView(ctx, bare, database.WorkshopQuery{})
	if err != nil || !view.Activated || view.Takeover.Reconciliation != nil {
		t.Fatalf("switch without equipment: %+v %v", view.Takeover, err)
	}
}

func requireNumberedParts(t *testing.T, pool *pgxpool.Pool, owner string) {
	t.Helper()
	var parts, distinct, highest, allocated int
	if err := pool.QueryRow(t.Context(), `SELECT count(*), count(DISTINCT part_number), max(part_number),
 (SELECT last_part_number FROM workshop_accounts WHERE user_id=$1) FROM gear_components WHERE user_id=$1`, owner).Scan(&parts, &distinct, &highest, &allocated); err != nil {
		t.Fatal(err)
	}
	if parts != 8 || distinct != parts || highest != parts || allocated != parts {
		t.Fatalf("%d parts have %d numbers up to %d, allocated %d", parts, distinct, highest, allocated)
	}
}

// requireReconciledSwitch switches the account and compares the totals the
// switch reports with the records read independently.
func requireReconciledSwitch(t *testing.T, db *database.DB, owner string, ids testdb.LegacyEquipment) {
	t.Helper()
	ctx := t.Context()
	var want workshop.LegacyTotals
	var gearDistance, partDistance float64
	if err := db.Pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM gear WHERE user_id=$1), (SELECT count(*) FROM gear_components WHERE user_id=$1),
 (SELECT count(*) FROM component_assignments r JOIN gear_components c ON c.id=r.component_id WHERE c.user_id=$1),
 (SELECT count(*) FROM activity_gear_assignments WHERE user_id=$1),
 (SELECT count(*) FROM gear_component_swap_events WHERE user_id=$1),
 (SELECT count(*) FROM chain_rotation_groups WHERE user_id=$1),
 (SELECT count(*) FROM chain_rotation_members r JOIN gear_components c ON c.id=r.component_id WHERE c.user_id=$1),
 (SELECT sum(total_distance_m) FROM gear WHERE user_id=$1), (SELECT sum(total_distance_m) FROM gear_components WHERE user_id=$1)`, owner).Scan(
		&want.Gear, &want.Parts, &want.Assignments, &want.ActivityAssignments, &want.Swaps, &want.Rotations, &want.Members, &gearDistance, &partDistance); err != nil {
		t.Fatal(err)
	}
	r, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{})
	if err != nil || r.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("switch: %+v %v", r, err)
	}
	view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	summary := view.Takeover.Reconciliation
	if summary == nil {
		t.Fatal("the switch reports no totals")
	}
	counts := func(l workshop.LegacyTotals) [7]int {
		return [7]int{l.Gear, l.Parts, l.Assignments, l.ActivityAssignments, l.Swaps, l.Rotations, l.Members}
	}
	if counts(summary.Before) != counts(want) || counts(summary.After) != counts(want) {
		t.Errorf("counts before %v and after %v, recorded %v", counts(summary.Before), counts(summary.After), counts(want))
	}
	if !maps.Equal(summary.Before.Amounts, summary.After.Amounts) || summary.Before.Costs != summary.After.Costs {
		t.Errorf("costs before %+v, after %+v", summary.Before, summary.After)
	}
	if got := summary.Before.GearUsage["distance_m"]; got != gearDistance {
		t.Errorf("gear distance before %v, recorded %v", got, gearDistance)
	}
	if got := summary.Before.PartUsage["distance_m"]; got != partDistance {
		t.Errorf("part distance before %v, recorded %v", got, partDistance)
	}
	explained := map[string]float64{}
	for _, e := range summary.Explanations {
		explained[e.Scope+" "+string(e.Metric)] += e.Delta
	}
	for scope, usage := range map[string][2]map[workshop.Metric]float64{
		"gear": {summary.Before.GearUsage, summary.After.GearUsage},
		"part": {summary.Before.PartUsage, summary.After.PartUsage},
	} {
		for metric, after := range usage[1] {
			if delta := after - usage[0][metric]; math.Abs(delta-explained[scope+" "+string(metric)]) > 1e-6 {
				t.Errorf("%s %s changed by %v, explained %v", scope, metric, delta, explained[scope+" "+string(metric)])
			}
		}
	}
	costs, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{Gear: ids["tour"], View: "costs"})
	if err != nil {
		t.Fatal(err)
	}
	// The invoice of the bike repeats its price and must not count twice.
	if c := costs.Costs; len(c.Totals) != 1 || c.Totals[0].Currency != "EUR" || c.Totals[0].Amount != "1899.5" || len(c.Postings) != 9 {
		t.Errorf("costs of the bike: %+v with %d postings", c.Totals, len(c.Postings))
	}
}
