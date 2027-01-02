package database

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// The purge test stores one row of an account in every table that names users
// or activities, directly or through other tables. It reads the tables, their
// columns and foreign keys from the catalog, so a new table is covered without
// a change here. If a check constraint or trigger of a new table refuses the
// generated row, add the values it needs to purgeSeedValues.

// purgeSeedValues are column values the generator cannot derive, as SQL
// expressions. {table} is the ID of the account's row there and {second table}
// that of one more row.
var purgeSeedValues = map[string]map[string]string{
	"activities":                           {"sport_type": "'cycling'"},
	"activity_enrichments":                 {"category": "'surface'", "type": "'asphalt'", "length_m": "10", "percentage": "10"},
	"activity_fusion_memberships":          {"source_id": "{second activities}"},
	"activity_value_transitions":           {"metric": "'elevation'", "target_source": "'dem'", "split_at": "now()"},
	"agent_accesses":                       {"kind": "'external'", "name": "'Agent'", "read_scopes": "'[]'"},
	"agent_files":                          {"content_hash": "repeat('d', 64)", "format": "'gpx'"},
	"agent_import_origins":                 {"kind": "'recording'", "file_hash": "repeat('d', 64)"},
	"agent_route_references":               {"expires_at": "timestamptz '2026-05-01 08:30Z'"},
	"api_idempotency_keys":                 {"request_hash": "repeat('b', 64)"},
	"best_effort_exclusions":               {"category": "'dist_5km'"}, // The default __all__ moves to the activity on insert.
	"chat_write_trust":                     {"identity_hash": "repeat('a', 64)"},
	"course_version_controls":              {"primitive": "'point'", "geometry_shape": "'point'", "geom": "ST_GeomFromText('POINT(8 49)', 4326)", "hit_radius_m": "10"},
	"deleted_recordings":                   {"file_hash": "repeat('c', 64)"},
	"fusion_candidates":                    {"activity_id_b": "{second activities}"},
	"fusion_pair_checks":                   {"activity_id_a": "LEAST({activities}, {second activities})", "activity_id_b": "GREATEST({activities}, {second activities})"},
	"gear_distinct_pairs":                  {"gear_a": "LEAST({gear}, {second gear})", "gear_b": "GREATEST({gear}, {second gear})"},
	"garmin_entries":                       {"wanted_since": "now()"},
	"geo_area_requests":                    {"features": "ARRAY['trails']", "kind": "'catalog'", "region_id": "'example-region'"},
	"governance_actor_target_projection":   {"actor_type": "'user'", "actor_user_id": "{users}"},
	"route_course_profile_projection":      {"visibility": "'private'", "subject_version_key": "'00000000-0000-0000-0000-000000000000'"},
	"route_course_publications":            {"visibility_snapshot": "'private'", "publish_policy": "'new_course'"},
	"route_course_relationships":           {"target_course_segment_id": "{second segments}"},
	"route_publication_events":             {"subject_kind": "'planned_route'", "subject_id": "{planned_routes}"},
	"route_relationships":                  {"target_route_id": "{second planned_routes}"},
	"routing_profiles":                     {"predicates": `'[{"sport": "cycling"}]'`},
	"target_activity_observations":         {"overlay_subject_kind": "'course'", "subject_id": "{segments}"},
	"target_change_events":                 {"subject_type": "'place'", "subject_id": "{target_places}"},
	"target_collection_members":            {"member_kind": "'place'", "member_id": "{target_places}"},
	"target_collection_summary_projection": {"visibility": "'private'"},
	"target_object_search_projection":      {"visibility": "'private'", "object_kind": "'place'", "object_id": "{target_places}"},
	"target_reports":                       {"overlay_subject_kind": "'course'", "subject_id": "{segments}"},
	"target_user_content":                  {"overlay_subject_kind": "'course'", "subject_id": "{segments}"},
	"task_schedules":                       {"scope": "'user'", "kind": "'manual'"},
	"user_api_keys":                        {"key_prefix": "'x-prefix-001'", "key_hash": "md5(random()::text) || md5(random()::text)", "scopes": "ARRAY['agent:access']"},
	"user_map_layers":                      {"url_template": "'https://tiles.example.com/{z}/{x}/{y}.png'", "source_kind": "'raster_tiles'"},
	"workshop_takeover_checks":             {"outcome": "'pending'"},
}

// purgeSeedElsewhere are the tables the generator does not fill itself, with
// the origin of their row.
var purgeSeedElsewhere = map[string]string{
	"recording_group_members":                        "seedPurgeAccount: a group needs two members",
	"recording_groups":                               "seedPurgeAccount: a group needs two members",
	"segment_leaderboard_equivalence_group_versions": "trigger on segment_versions",
	"workshop_accounts":                              "trigger on gear_components",
	"workshop_invalidations":                         purgeSeedNever,
	"workshop_takeover_checks":                       "trigger on users",
}

// purgeSeedNever marks a table that a trigger empties before the commit.
const purgeSeedNever = "none"

// purgeKeeps are the tables with a reference to accounts in which a row stays
// without that reference, with the reason.
var purgeKeeps = map[string]string{
	"agent_audit_log":      "audit entries stay without the account",
	"auth_audit_log":       "audit entries stay without the account",
	"background_jobs":      "the record of the purge itself",
	"email_templates":      "setting of the installation",
	"server_settings":      "setting of the installation",
	"target_change_events": "history of changes stays without the account",
}

type seedColumn struct {
	name, typ string
	required  bool
	check     string // the check constraints that name the column
}

type seedReference struct {
	columns, refColumns []string
	table               string
}

type seedTable struct {
	columns    []seedColumn
	references []seedReference
	key        []string
}

func (s *seedTable) column(name string) *seedColumn {
	if i := slices.IndexFunc(s.columns, func(c seedColumn) bool { return c.name == name }); i >= 0 {
		return &s.columns[i]
	}
	return nil
}

func loadSeedTables(t *testing.T, pool *pgxpool.Pool) map[string]*seedTable {
	t.Helper()
	tables := map[string]*seedTable{}
	rows, err := pool.Query(t.Context(), `
		SELECT c.relname, a.attname, format_type(a.atttypid, a.atttypmod),
		       a.attnotnull AND NOT a.atthasdef AND a.attidentity = '',
		       COALESCE((SELECT string_agg(pg_get_constraintdef(k.oid), ' ') FROM pg_constraint k
		                 WHERE k.conrelid = c.oid AND k.contype = 'c' AND a.attnum = ANY(k.conkey)), ''),
		       EXISTS (SELECT FROM pg_index i WHERE i.indrelid = c.oid AND i.indisprimary AND a.attnum = ANY(i.indkey))
		FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'r' AND a.attgenerated = ''
		  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e')
		  AND c.relname NOT IN ('schema_migrations', '_test_meta') -- state of the test database itself
		ORDER BY c.relname, a.attnum`)
	if err != nil {
		t.Fatal(err)
	}
	var table string
	var c seedColumn
	var inKey bool
	if _, err := pgx.ForEachRow(rows, []any{&table, &c.name, &c.typ, &c.required, &c.check, &inKey}, func() error {
		if tables[table] == nil {
			tables[table] = &seedTable{}
		}
		tables[table].columns = append(tables[table].columns, c)
		if inKey {
			tables[table].key = append(tables[table].key, c.name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = pool.Query(t.Context(), `
		SELECT k.conrelid::regclass::text, k.confrelid::regclass::text,
		       (SELECT array_agg(a.attname::text ORDER BY n) FROM unnest(k.conkey) WITH ORDINALITY u(num, n)
		        JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = u.num),
		       (SELECT array_agg(a.attname::text ORDER BY n) FROM unnest(k.confkey) WITH ORDINALITY u(num, n)
		        JOIN pg_attribute a ON a.attrelid = k.confrelid AND a.attnum = u.num)
		FROM pg_constraint k JOIN pg_class parent ON parent.oid = k.confrelid
		WHERE k.contype = 'f' AND k.connamespace = 'public'::regnamespace
		  AND parent.relnamespace = 'public'::regnamespace -- not the copies for single chunks
		ORDER BY k.conname`)
	if err != nil {
		t.Fatal(err)
	}
	var ref seedReference
	if _, err := pgx.ForEachRow(rows, []any{&table, &ref.table, &ref.columns, &ref.refColumns}, func() error {
		tables[table].references = append(tables[table].references, seedReference{
			columns: slices.Clone(ref.columns), refColumns: slices.Clone(ref.refColumns), table: ref.table,
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The hypertables and a few other tables name their owner without a
	// foreign key.
	for _, s := range tables {
		for _, c := range s.columns {
			for suffix, owner := range map[string]string{"user_id": "users", "activity_id": "activities"} {
				if (c.typ == "uuid" || c.typ == "text") && strings.HasSuffix(c.name, suffix) && !slices.ContainsFunc(s.references, func(r seedReference) bool {
					return slices.Contains(r.columns, c.name)
				}) {
					s.references = append(s.references, seedReference{columns: []string{c.name}, refColumns: []string{"id"}, table: owner})
				}
			}
		}
	}
	return tables
}

// ownedTables are the tables from which references lead to users or
// activities.
func ownedTables(tables map[string]*seedTable) []string {
	owned := map[string]bool{"users": true, "activities": true}
	for grown := true; grown; {
		grown = false
		for name, s := range tables {
			if !owned[name] && slices.ContainsFunc(s.references, func(r seedReference) bool { return owned[r.table] }) {
				owned[name], grown = true, true
			}
		}
	}
	return slices.Sorted(maps.Keys(owned))
}

var checkLiteral = regexp.MustCompile(`'([^']*)'::`)

// value is an SQL expression for the column that its type and its check
// constraints are likely to accept.
func (c seedColumn) value(unique string) string {
	base, _, _ := strings.Cut(c.typ, "(")
	switch {
	case strings.HasSuffix(c.typ, "[]"):
		return "'{}'"
	case base == "geometry":
		wkt := map[string]string{
			"Point":           "POINT(8 49)",
			"Polygon":         "POLYGON((8 49, 9 49, 9 50, 8 49))",
			"MultiPolygon":    "MULTIPOLYGON(((8 49, 9 49, 9 50, 8 49)))",
			"MultiLineString": "MULTILINESTRING((8 49, 8.01 49.01))",
		}[strings.TrimSuffix(strings.TrimPrefix(c.typ, "geometry("), ",4326)")]
		return "ST_GeomFromText('" + cmp.Or(wkt, "LINESTRING(8 49, 8.01 49.01)") + "', 4326)"
	}
	switch base {
	case "text", "character varying", "character", "name":
		// The first literal behind the column's name is an allowed value.
		if _, rule, ok := strings.Cut(c.check, c.name+" = "); ok {
			if m := checkLiteral.FindStringSubmatch(rule); m != nil {
				return "'" + m[1] + "'"
			}
		}
		return "'" + unique + "'"
	case "uuid":
		return "gen_random_uuid()"
	case "timestamp with time zone":
		return "timestamptz '2026-05-01 08:00Z'"
	case "date":
		return "date '2026-05-01'"
	case "jsonb":
		return "'{}'"
	case "bytea":
		return `'\x01'`
	case "boolean":
		return "true"
	case "inet":
		return "'192.0.2.1'"
	}
	return "1"
}

type purgeSeeder struct {
	t      *testing.T
	tx     pgx.Tx
	tables map[string]*seedTable
	user   string
	// rows maps a table to the values of its row, as text; nil while the row
	// is being stored.
	rows   map[string]map[string]*string
	failed map[string]error
}

// seedPlaceholder stands for the ID of the account's row in a table, or of a
// second row there for tables that link two of them.
var seedPlaceholder = regexp.MustCompile(`\{(second )?([a-z_]{4,})\}`)

// row stores the account's row of the table, after the rows it refers to. The
// name "second <table>" stands for one more row.
func (s *purgeSeeder) row(rowName string) map[string]*string {
	if stored, ok := s.rows[rowName]; ok || s.failed[rowName] != nil {
		return stored
	}
	s.rows[rowName] = nil
	name := strings.TrimPrefix(rowName, "second ")
	table := s.tables[name]
	values := map[string]string{}
	unique := "x-" + uuid.NewString()[:8]
	for _, c := range table.columns {
		if c.required {
			values[c.name] = c.value(unique)
		}
	}
	for _, ref := range table.references {
		required := slices.ContainsFunc(ref.columns, func(c string) bool { return table.column(c).required })
		if !required && ref.table != "users" && ref.table != "activities" {
			continue
		}
		if purgeSeedValues[name][ref.columns[0]] != "" {
			continue // names its row itself
		}
		parent := s.row(ref.table)
		for i, column := range ref.columns {
			if parent != nil && parent[ref.refColumns[i]] != nil {
				values[column] = "'" + *parent[ref.refColumns[i]] + "'"
			}
		}
	}
	for column, value := range purgeSeedValues[name] {
		values[column] = seedPlaceholder.ReplaceAllStringFunc(value, func(placeholder string) string {
			if id := s.row(strings.Trim(placeholder, "{}"))["id"]; id != nil {
				return "uuid '" + *id + "'"
			}
			return "NULL"
		})
	}
	if rowName == "users" {
		values["id"] = "'" + s.user + "'"
	}
	var columns, expressions []string
	for column, value := range values {
		columns = append(columns, pgx.Identifier{column}.Sanitize())
		expressions = append(expressions, value)
	}
	sql := fmt.Sprintf(`WITH new AS (INSERT INTO %s (%s) VALUES (%s) RETURNING *)
		SELECT array_agg(field.name), array_agg(field.value) FROM new, jsonb_each_text(to_jsonb(new)) field(name, value)`,
		pgx.Identifier{name}.Sanitize(), strings.Join(columns, ", "), strings.Join(expressions, ", "))
	err := pgx.BeginFunc(s.t.Context(), s.tx, func(tx pgx.Tx) error {
		var keys []string
		var texts []*string
		if err := tx.QueryRow(s.t.Context(), sql).Scan(&keys, &texts); err != nil {
			return err
		}
		stored := map[string]*string{}
		for i, key := range keys {
			stored[key] = texts[i]
		}
		s.rows[rowName] = stored
		_, err := tx.Exec(s.t.Context(), `SET CONSTRAINTS ALL IMMEDIATE; SET CONSTRAINTS ALL DEFERRED`)
		return err
	})
	if err != nil {
		delete(s.rows, rowName)
		s.failed[rowName] = err
	}
	return s.rows[rowName]
}

func seedPurgeAccount(t *testing.T, pool *pgxpool.Pool, tables map[string]*seedTable) *purgeSeeder {
	t.Helper()
	s := &purgeSeeder{t: t, tables: tables, user: uuid.NewString(), rows: map[string]map[string]*string{}, failed: map[string]error{}}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		s.tx = tx
		for _, name := range ownedTables(tables) {
			if purgeSeedElsewhere[name] == "" {
				s.row(name)
			}
		}
		_, err := tx.Exec(t.Context(), `
			WITH recording AS (INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id)
			INSERT INTO recording_group_members (group_id, activity_id)
			SELECT recording.id, a.id FROM recording, activities a WHERE a.user_id = $1`, s.user)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(s.failed)) {
		t.Errorf("no row for table %s: %v", name, s.failed[name])
	}
	return s
}

// TestPurgeLeavesNothingOfTheAccount compares the whole database before an
// account existed and after its purge, while a second account stays.
func TestPurgeLeavesNothingOfTheAccount(t *testing.T) {
	pool := testdb.Open(t)
	program, sw := strict.Open(t)
	db := &DB{Pool: program, Accounts: sw}
	tables := loadSeedTables(t, pool)
	empty := storedRows(t, pool, tables)
	purge := func(user string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at = now() - interval '31 days' WHERE id = $1`, user); err != nil {
			t.Fatal(err)
		}
		// The generated file registrations have no physical objects.
		if err := db.DeleteUserData(dbaccount.As(t.Context(), user), user, func(ctx context.Context, id string) error {
			_, err := program.Exec(ctx, `DELETE FROM user_files WHERE user_id=$1`, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	other := seedPurgeAccount(t, pool, tables)
	before := storedRows(t, pool, tables)
	gone := seedPurgeAccount(t, pool, tables)
	seeded := map[string]bool{}
	for row := range storedRows(t, pool, tables) {
		if !before[row] {
			name, _, _ := strings.Cut(row, ": ")
			seeded[name] = true
		}
	}
	owned := ownedTables(tables)
	for _, name := range owned {
		if !seeded[name] && purgeSeedElsewhere[name] != purgeSeedNever {
			t.Errorf("table %s has no row of the account", name)
		}
	}

	purge(gone.user)
	after := storedRows(t, pool, tables)
	for row := range before {
		if !after[row] {
			t.Errorf("the purge changed a row of another account: %s", row)
		}
	}
	ids := []string{gone.user, *gone.rows["activities"]["id"], *gone.rows["second activities"]["id"]}
	for row := range after {
		if before[row] {
			continue
		}
		name, _, _ := strings.Cut(row, ": ")
		if slices.Contains(owned, name) && purgeKeeps[name] == "" {
			t.Errorf("the purge left a row: %s", row)
		}
		// Only the record and the audit entries of the purge name the account.
		if !strings.Contains(row, "gdpr_purge") && slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(row, id) }) {
			t.Errorf("a row still names the account: %s", row)
		}
	}

	// Leave the database as it was.
	purge(other.user)
	for range 3 { // rows that others refer to go in a later round
		for row := range storedRows(t, pool, tables) {
			if name, text, _ := strings.Cut(row, ": "); !empty[row] {
				_, _ = pool.Exec(t.Context(), `DELETE FROM `+pgx.Identifier{name}.Sanitize()+` stored WHERE to_jsonb(stored)::text = $1`, text)
			}
		}
	}
	for row := range storedRows(t, pool, tables) {
		if !empty[row] {
			t.Errorf("the test left a row: %s", row)
		}
	}
}

// storedRows returns every row of the tables, as "table: row".
func storedRows(t *testing.T, pool *pgxpool.Pool, tables map[string]*seedTable) map[string]bool {
	t.Helper()
	stored := map[string]bool{}
	for name := range tables {
		rows, err := pool.Query(t.Context(), `SELECT to_jsonb(stored)::text FROM `+pgx.Identifier{name}.Sanitize()+` stored`)
		if err != nil {
			t.Fatal(err)
		}
		var row string
		if _, err := pgx.ForEachRow(rows, []any{&row}, func() error {
			stored[name+": "+row] = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return stored
}
