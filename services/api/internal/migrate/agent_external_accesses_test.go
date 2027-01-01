package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Back and forth with accesses and keys in use, as an owner of the tables
// without superuser rights. The forced policy hides every row from such an
// owner, which a run as superuser would never show.
func TestMigration_AgentExternalAccesses_RoundTrip(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{}
	for _, way := range []string{"up", "down"} {
		names, err := filepath.Glob("migrations/*_agent_external_accesses." + way + ".sql")
		if err != nil || len(names) != 1 {
			t.Fatalf("%s migration: %q, %v", way, names, err)
		}
		raw, err := os.ReadFile(names[0])
		if err != nil {
			t.Fatal(err)
		}
		files[way] = string(raw)
	}
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
	}
	// state describes the two tables without their rows, and the register.
	state := func() (out string) {
		t.Helper()
		exec(`RESET ROLE`)
		if err := tx.QueryRow(ctx, `SELECT concat_ws(E'\n',
			(SELECT string_agg(concat_ws(' ', conrelid::regclass, conname, pg_get_constraintdef(oid)), E'\n' ORDER BY conrelid::regclass::text, conname)
			   FROM pg_constraint WHERE conrelid IN ('agent_accesses'::regclass, 'user_api_keys'::regclass)),
			(SELECT string_agg(indexdef, E'\n' ORDER BY indexname) FROM pg_indexes WHERE tablename IN ('agent_accesses', 'user_api_keys')),
			(SELECT string_agg(concat_ws(' ', table_name, column_name, data_type, is_nullable), E'\n' ORDER BY table_name, column_name)
			   FROM information_schema.columns WHERE table_schema = 'public' AND table_name IN ('agent_accesses', 'user_api_keys')),
			(SELECT string_agg(concat_ws(' ', relname, relrowsecurity, relforcerowsecurity), E'\n' ORDER BY relname)
			   FROM pg_class WHERE oid IN ('agent_accesses'::regclass, 'user_api_keys'::regclass)),
			(SELECT string_agg(l::text, E'\n' ORDER BY l::text) FROM skadia_rules.composite_link l),
			(SELECT string_agg(advice, E'\n') FROM skadia_rules.registration_issues WHERE rel <> '_test_meta'))`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	installed := state()
	if !strings.Contains(installed, "agent_accesses t t") || strings.Contains(installed, "Classify reference") {
		t.Fatalf("installed state:\n%s", installed)
	}

	user := uuid.NewString()
	exec(`INSERT INTO users (id, username) VALUES ($1, $2)`, user, "access_"+user[:8])
	exec(`INSERT INTO agent_accesses (user_id, kind, read_scopes) VALUES ($1, 'assistant', '["gear"]')`, user)
	exec(`WITH access AS (INSERT INTO agent_accesses (user_id, kind, name, read_scopes) VALUES ($1, 'external', 'Agent', '["gear"]') RETURNING id)
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, access_id)
		SELECT $1, 'Agent', 'ska_abcdefgh', $2, '{agent:access}', id FROM access`, user, strings.Repeat("a", 64))
	exec(`INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes) VALUES ($1, 'Ordinary', 'ska_ijklmnop', $2, '{gear:read}')`, user, strings.Repeat("b", 64))

	owner := pgx.Identifier{"external_access_owner_" + uuid.NewString()[:8]}.Sanitize()
	exec(`CREATE ROLE ` + owner + ` NOLOGIN NOSUPERUSER NOBYPASSRLS`)
	exec(`GRANT USAGE, CREATE ON SCHEMA public TO ` + owner)
	exec(`GRANT USAGE ON SCHEMA skadia_rules, skadia_account, skadia_task, dem TO ` + owner)
	exec(`GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA skadia_rules TO ` + owner)
	exec(`GRANT SELECT, INSERT, DELETE ON ALL TABLES IN SCHEMA skadia_rules TO ` + owner)
	exec(`ALTER TABLE agent_accesses OWNER TO ` + owner)
	exec(`ALTER TABLE user_api_keys OWNER TO ` + owner)

	// Negative control: under the forced policy the external access stays, and
	// the older rule for the kind cannot come back.
	const unforce = `ALTER TABLE agent_accesses NO FORCE ROW LEVEL SECURITY;`
	if !strings.Contains(files["down"], unforce) {
		t.Fatal("the way back does not lift the forced policy")
	}
	exec(`SAVEPOINT forced`)
	exec(`SET LOCAL ROLE ` + owner)
	if _, err := tx.Exec(ctx, strings.Replace(files["down"], unforce, "", 1)); err == nil || !strings.Contains(err.Error(), "agent_accesses_kind_known") {
		t.Fatalf("way back under the forced policy: %v, the owner role proves nothing", err)
	}
	exec(`ROLLBACK TO SAVEPOINT forced`)

	exec(`SET LOCAL ROLE ` + owner)
	exec(files["down"])
	if old := state(); strings.Contains(old, "access_id") || strings.Contains(old, "agent_accesses name ") || !strings.Contains(old, "agent_accesses t t") {
		t.Errorf("state after going back:\n%s", old)
	}
	var kinds, keys string
	if err := tx.QueryRow(ctx, `SELECT (SELECT string_agg(kind, ',') FROM agent_accesses WHERE user_id = $1),
		(SELECT string_agg(name, ',') FROM user_api_keys WHERE user_id = $1)`, user).Scan(&kinds, &keys); err != nil {
		t.Fatal(err)
	}
	if kinds != "assistant" || keys != "Ordinary" {
		t.Errorf("after going back: accesses %q, keys %q", kinds, keys)
	}

	// The next start applies the rules of what was released, so the way forward
	// meets them as on every installation.
	exec(`SELECT skadia_rules.restore()`)
	exec(`SET LOCAL ROLE ` + owner)
	exec(files["up"])
	if again := state(); again != installed {
		t.Errorf("going forward again gives\n%s\nwant\n%s", again, installed)
	}
}
