package migrate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// effectiveToolRights lists what the two assistant roles can change or run
// with the owner's rights: every table, partition, view and sequence outside
// the system schemas, read from the catalog with inherited and public rights.
const effectiveToolRights = `
WITH actor AS (SELECT id, dbrole FROM skadia_rules.identities WHERE id IN ('tool_rw','tool_ro'))
SELECT ARRAY(
    SELECT concat_ws(' ', a.id, n.nspname||'.'||c.relname, r.cmd, r.cols)
    FROM actor a CROSS JOIN pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    CROSS JOIN LATERAL (
        SELECT cmd, string_agg(att.attname::text, ',' ORDER BY att.attname) cols
        FROM unnest(ARRAY['INSERT','UPDATE','REFERENCES']) cmd
        JOIN pg_attribute att ON att.attrelid=c.oid AND att.attnum>0 AND NOT att.attisdropped
        WHERE c.relkind<>'S' AND has_column_privilege(a.dbrole, c.oid, att.attnum, cmd) GROUP BY cmd
        UNION ALL
        SELECT cmd, NULL FROM unnest(ARRAY['DELETE','TRUNCATE','TRIGGER','MAINTAIN']) cmd
        WHERE c.relkind<>'S' AND has_table_privilege(a.dbrole, c.oid, cmd)
        UNION ALL
        SELECT 'SEQUENCE', NULL WHERE c.relkind='S' AND has_sequence_privilege(a.dbrole, c.oid, 'USAGE,UPDATE')
    ) r
    WHERE c.relkind IN ('r','p','v','m','f','S') AND n.nspname NOT IN ('pg_catalog','information_schema')
        AND n.nspname NOT LIKE 'pg\_%'
    UNION ALL
    SELECT concat_ws(' ', a.id, 'routine', p.oid::regprocedure)
    FROM actor a CROSS JOIN pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
    WHERE p.prosecdef AND has_function_privilege(a.dbrole, p.oid, 'EXECUTE')
        AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_%'
        AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e')
    ORDER BY 1)`

func toolRights(t *testing.T, db database.Querier) (rights []string) {
	t.Helper()
	if err := db.QueryRow(t.Context(), effectiveToolRights).Scan(&rights); err != nil {
		t.Fatal(err)
	}
	return rights
}

// listedToolRights is the reviewed list. A tool that needs another right
// gets it in a migration that extends the list of its table, and here.
func listedToolRights(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "assistant_write_rights.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func sameRights(t *testing.T, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	var extra, missing []string
	for _, line := range got {
		if !slices.Contains(want, line) {
			extra = append(extra, line)
		}
	}
	for _, line := range want {
		if !slices.Contains(got, line) {
			missing = append(missing, line)
		}
	}
	t.Fatalf("rights of the assistant differ from the list\nnot listed: %q\nnot granted: %q", extra, missing)
}

// The installed rights of the assistant are exactly the reviewed list, and
// a right outside it on any kind of object is noticed.
func TestMigration_AssistantWriteLimits_Listed(t *testing.T) {
	ctx := t.Context()
	want := listedToolRights(t)
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	sameRights(t, toolRights(t, tx), want)

	account := uuid.NewString()
	execRuleSQL(t, tx, `WITH account AS (
        INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test') RETURNING id)
        INSERT INTO activities(user_id,sport_type,started_at) SELECT id,'running',now() FROM account`, account)
	testdb.SeedSeries(t, tx, account, "2037-02-03")
	chunks := testdb.ChunkNames(t, tx, []string{"health_snapshots"}, nil)
	if len(chunks) == 0 {
		t.Fatal("no partition to test with")
	}
	sameRights(t, toolRights(t, tx), want)
	var writer, reader string
	if err := tx.QueryRow(ctx, `SELECT quote_ident(skadia_db_role('skadia_tool_rw')),
        quote_ident(skadia_db_role('skadia_tool_ro'))`).Scan(&writer, &reader); err != nil {
		t.Fatal(err)
	}
	undone := errors.New("undo")
	for name, change := range map[string]string{
		"column":    `GRANT UPDATE (user_id) ON public.tags TO ` + writer,
		"table":     `GRANT INSERT ON public.activity_streams TO ` + writer,
		"partition": `GRANT UPDATE ON ` + chunks[0] + ` TO ` + writer,
		"view":      `GRANT DELETE ON skadia_account.health_snapshots TO ` + writer,
		"reader":    `GRANT INSERT (name) ON public.tags TO ` + reader,
		"routine":   `CREATE FUNCTION public.synthetic_owner() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'`,
		"sequence":  `CREATE SEQUENCE public.synthetic_counter; GRANT USAGE ON SEQUENCE public.synthetic_counter TO ` + writer,
	} {
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			execRuleSQL(t, sp, change)
			if got := toolRights(t, sp); slices.Equal(got, want) {
				t.Errorf("%s: a right outside the list went unnoticed", name)
			}
			return undone
		})
		if !errors.Is(err, undone) {
			t.Fatal(err)
		}
	}

	// A new column or table gives the assistant nothing to write, while the
	// account itself writes it at once.
	execRuleSQL(t, tx, `ALTER TABLE tags ADD COLUMN synthetic_extra text;
        CREATE TABLE synthetic_new(user_id uuid, note text);
        INSERT INTO skadia_rules.class(rel,kind,col) VALUES ('synthetic_new','own','user_id');
        SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel IN ('tags','synthetic_new')`)
	sameRights(t, toolRights(t, tx), want)
	var open bool
	if err := tx.QueryRow(ctx, `SELECT has_column_privilege(a,'tags','synthetic_extra','UPDATE')
        AND has_table_privilege(a,'synthetic_new','INSERT,UPDATE,DELETE')
        AND (SELECT bool_and(has_table_privilege(dbrole,'synthetic_new','SELECT')
                AND has_column_privilege(dbrole,'tags','synthetic_extra','SELECT'))
            FROM skadia_rules.identities WHERE id IN ('tool_rw','tool_ro'))
        FROM skadia_db_role('skadia_account') a`).Scan(&open); err != nil || !open {
		t.Fatalf("new column and table for the account and for reading: %t, %v", open, err)
	}
}

// An entry that cannot be granted is reported, and its table stays closed
// until the entry is corrected.
func TestMigration_AssistantWriteLimits_Entries(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	issues := func(q database.Querier) (advice []string) {
		t.Helper()
		if err := q.QueryRow(ctx, `SELECT ARRAY(SELECT advice FROM skadia_rules.registration_issues
            WHERE rel<>'_test_meta' ORDER BY 1)`).Scan(&advice); err != nil {
			t.Fatal(err)
		}
		return advice
	}
	if got := issues(tx); len(got) != 0 {
		t.Fatalf("issues before any change: %q", got)
	}
	undone := errors.New("undo")
	for name, tc := range map[string]struct{ change, want string }{
		"unknown":   {`UPDATE skadia_rules.tool_limit SET update_columns=update_columns||'{no_such_column}' WHERE rel='tags'`, "Remove column no_such_column of tags from"},
		"hidden":    {`UPDATE skadia_rules.tool_limit SET insert_columns='{auth_secret_enc}' WHERE rel='user_map_layers'`, "Remove column auth_secret_enc of user_map_layers from"},
		"fixed":     {`UPDATE skadia_rules.tool_limit SET update_columns='{is_admin}' WHERE rel='users'`, "Remove column is_admin of users from"},
		"immutable": {`UPDATE skadia_rules.tool_limit SET may_delete=true WHERE rel='users'`, "write columns of users."},
		"unread":    {`UPDATE skadia_rules.tool_limit SET may_delete=true WHERE rel='refresh_tokens'`, "write columns of refresh_tokens."},
		"catalog": {`INSERT INTO skadia_rules.tool_limit(rel,may_delete)
            SELECT rel,true FROM skadia_rules.class WHERE kind='catalog' ORDER BY rel LIMIT 1`, "Remove the assistant's write columns of "},
	} {
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			execRuleSQL(t, sp, tc.change)
			if got := issues(sp); len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Errorf("%s: %q", name, got)
			}
			return undone
		})
		if !errors.Is(err, undone) {
			t.Fatal(err)
		}
	}
	shared, err := accesssql.SharedAccountRules()
	if err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, tx, `UPDATE skadia_rules.tool_limit SET update_columns=update_columns||'{no_such_column}' WHERE rel='tags'`)
	execRuleSQL(t, tx, `SELECT skadia_rules.register_tables($1::jsonb)`, shared)
	execRuleSQL(t, tx, `SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='tags'`)
	var reached bool
	if err := tx.QueryRow(ctx, `SELECT bool_or(has_any_column_privilege(dbrole,'public.tags','SELECT,INSERT,UPDATE')
        OR has_table_privilege(dbrole,'public.tags','DELETE')) FROM skadia_rules.identities`).Scan(&reached); err != nil || reached {
		t.Fatalf("table with a wrong entry stayed open: %t, %v", reached, err)
	}
}

// installedDefinitions lists what the two migrations define: functions,
// triggers, the views and entries of the rules, by name and content.
func installedDefinitions(t *testing.T, pool *pgxpool.Pool) (entries []string) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `SELECT ARRAY(
        SELECT concat_ws('|','routine',p.oid::regprocedure,p.prosecdef,p.proacl,md5(pg_get_functiondef(p.oid)))
            FROM pg_proc p WHERE p.pronamespace IN ('public'::regnamespace,'skadia_rules'::regnamespace) AND p.prokind IN ('f','p')
            AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e')
        UNION ALL SELECT concat_ws('|','trigger',g.tgrelid::regclass,g.tgenabled,pg_get_triggerdef(g.oid))
            FROM pg_trigger g JOIN pg_class c ON c.oid=g.tgrelid WHERE NOT g.tgisinternal AND c.relnamespace='public'::regnamespace
        UNION ALL SELECT concat_ws('|','view',viewname,definition) FROM pg_views WHERE schemaname='skadia_rules'
        UNION ALL SELECT concat_ws('|','limit',l::text) FROM skadia_rules.tool_limit l
        UNION ALL SELECT concat_ws('|','entry',signature,callers) FROM skadia_rules.routine
        ORDER BY 1)`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

// requireSettled fails unless the installation recorded every table the
// way it is now, with the routines, for the current schema version. The
// records themselves name objects by number, which changes when a view is
// created again.
func requireSettled(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var tables, stale int
	var settled bool
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM skadia_rules.applied),
        (SELECT count(*) FROM skadia_rules.class c LEFT JOIN skadia_rules.applied a USING(rel)
            WHERE skadia_rules.resolve_table(c.rel) IS NOT NULL
            AND (a.wanted IS DISTINCT FROM skadia_rules.wanted(c) OR a.actual IS DISTINCT FROM skadia_rules.actual(c))),
        (SELECT ready AND auxiliary=skadia_rules.auxiliary_state() AND target=(SELECT version FROM public.schema_migrations)
            FROM skadia_rules.installation)`).Scan(&tables, &stale, &settled); err != nil {
		t.Fatal(err)
	}
	if tables == 0 || stale != 0 || !settled {
		t.Fatalf("recorded states: %d tables, %d of them stale, installation settled %t", tables, stale, settled)
	}
}

const newNightRight = "tool_rw public.health_sleep INSERT "

// Recording a new night is the only right the migration adds, and the way
// back takes it away again.
func TestMigration_AssistantNewNights_Rights(t *testing.T) {
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_assistant_new_nights.up.sql") })
	if at < 0 {
		t.Fatal("migration not found")
	}
	tx, err := testdb.Open(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	run := func(name string) []string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, tx, string(raw))
		execRuleSQL(t, tx, `SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='health_sleep'`)
		return toolRights(t, tx)
	}
	with := listedToolRights(t)
	without := slices.DeleteFunc(slices.Clone(with), func(line string) bool { return strings.HasPrefix(line, newNightRight) })
	if len(without) != len(with)-1 {
		t.Fatalf("the list names the right %d times", len(with)-len(without))
	}
	sameRights(t, run(strings.TrimSuffix(all[at].name, ".up.sql")+".down.sql"), without)
	sameRights(t, run(all[at].name), with)
}

// Both migrations go forward, back and forward again from the schema
// before them. The upgrade keeps what both assistant roles read and
// continues after an interruption between two tables. The way back
// restores every definition and leaves the tables to the next installation
// step, like the upgrade does.
func TestMigration_AssistantWriteLimits_Upgrade(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := ensureSchemaMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	from := slices.IndexFunc(all, func(m embeddedMigration) bool {
		return strings.HasSuffix(m.name, "_handoff_and_revision_triggers.up.sql")
	})
	at := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_assistant_write_limits.up.sql") })
	if from < 1 || at != from+1 {
		t.Fatalf("expected both migrations next to each other, found them at %d and %d", from, at)
	}
	install := func(migrations ...embeddedMigration) {
		t.Helper()
		for _, m := range migrations {
			if err := applyPendingMigration(ctx, pool, m); err != nil {
				t.Fatalf("%s: %v", m.name, err)
			}
		}
	}
	register := func() {
		t.Helper()
		if err := registerIntermediateTables(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() (columns []string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT ARRAY(
            SELECT concat_ws('|',id,table_schema,table_name,column_name) FROM information_schema.column_privileges
            JOIN skadia_rules.identities ON dbrole=grantee
            WHERE id IN ('tool_ro','tool_rw') AND privilege_type='SELECT' ORDER BY 1)`).Scan(&columns); err != nil {
			t.Fatal(err)
		}
		return columns
	}
	writes := func(column string) (tags, activities bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT has_column_privilege(r,'public.tags',$1,'UPDATE'),
            has_column_privilege(r,'public.activities',$1,'UPDATE') FROM skadia_db_role('skadia_tool_rw') r`, column).Scan(&tags, &activities); err != nil {
			t.Fatal(err)
		}
		return tags, activities
	}
	type installed struct{ rules, definitions []string }
	snapshot := func() installed {
		t.Helper()
		requireSettled(t, pool)
		return installed{ruleSnapshot(t, pool), installedDefinitions(t, pool)}
	}
	same := func(step string, got, want installed) {
		t.Helper()
		for name, pair := range map[string][2][]string{"rules": {got.rules, want.rules}, "definitions": {got.definitions, want.definitions}} {
			if !slices.Equal(pair[0], pair[1]) {
				var differing []string
				for i, lines := range pair {
					for _, line := range lines {
						if !slices.Contains(pair[1-i], line) {
							differing = append(differing, []string{"got ", "want "}[i]+line)
						}
					}
				}
				t.Fatalf("%s: %s differ in %d entries: %.600q", step, name, len(differing), differing)
			}
		}
	}

	// Adding a night of sleep came later.
	listed := slices.DeleteFunc(listedToolRights(t), func(line string) bool { return strings.HasPrefix(line, newNightRight) })
	install(all[:from]...)
	register()
	prior, priorRights, priorReads := snapshot(), toolRights(t, pool), reads()
	if len(priorReads) == 0 || slices.Equal(priorRights, listed) {
		t.Fatalf("expected the earlier rights before the upgrade (%d columns to read)", len(priorReads))
	}

	// The installation stops after some tables and continues on the next start.
	install(all[from], all[at])
	execRuleSQL(t, pool, `CREATE FUNCTION interrupt_rules() RETURNS event_trigger LANGUAGE plpgsql AS $$
        BEGIN
            IF EXISTS (SELECT FROM pg_event_trigger_ddl_commands() WHERE object_identity LIKE '% on public.gear') THEN
                RAISE EXCEPTION 'installation interrupted';
            END IF;
        END $$;
        CREATE EVENT TRIGGER interrupt_rules ON ddl_command_end WHEN TAG IN ('CREATE POLICY') EXECUTE FUNCTION interrupt_rules()`)
	if _, err := pool.Exec(ctx, "CALL skadia_rules.apply_rules()"); err == nil || !strings.Contains(err.Error(), "installation interrupted") {
		t.Fatalf("expected an interrupted installation: %v", err)
	}
	if tags, activities := writes("user_id"); !tags || activities {
		t.Fatalf("interrupted between tables: tags %t, activities %t", tags, activities)
	}
	execRuleSQL(t, pool, "DROP EVENT TRIGGER interrupt_rules; DROP FUNCTION interrupt_rules()")
	register()
	sameRights(t, toolRights(t, pool), listed)
	if got := reads(); !slices.Equal(got, priorReads) {
		t.Fatalf("the upgrade changed what the assistant reads (%d / %d columns)", len(priorReads), len(got))
	}
	after := snapshot()

	// The way back restores the definitions itself and keeps no record of
	// the tables, so that the next installation step applies each of them.
	for _, m := range []embeddedMigration{all[at], all[from]} {
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(m.name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
	}
	execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[from-1].version)
	var recorded int
	var compared bool
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM skadia_rules.applied),
        (SELECT auxiliary IS NOT NULL FROM skadia_rules.installation)`).Scan(&recorded, &compared); err != nil || recorded != 0 || compared {
		t.Fatalf("records kept by the way back: %d tables, routines %t, %v", recorded, compared, err)
	}
	if got := installedDefinitions(t, pool); !slices.Equal(got, prior.definitions) {
		same("way back", installed{definitions: got}, installed{definitions: prior.definitions})
	}
	register()
	same("way back", snapshot(), prior)
	sameRights(t, toolRights(t, pool), priorRights)
	if got := reads(); !slices.Equal(got, priorReads) {
		t.Fatalf("the way back changed what the assistant reads (%d / %d columns)", len(priorReads), len(got))
	}

	install(all[from], all[at])
	register()
	same("second upgrade", snapshot(), after)
	sameRights(t, toolRights(t, pool), listed)
}
