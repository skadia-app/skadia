package migrate

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The list of the server logins and the end of the statements of a process:
// who may run them, and the way forward, back and forward again.
func TestMigration_WorkerQueryCancel_Grants(t *testing.T) {
	checkFunctionUpgrade(t, "_worker_query_cancel.up.sql", map[string]string{
		"skadia_server_logins()": "", "skadia_cancel_worker_queries(text,interval)": "jobs",
	}, false)
	logins := func(db interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) (listed []string, caller string) {
		t.Helper()
		if err := db.QueryRow(t.Context(), `SELECT ARRAY(SELECT public.skadia_server_logins()), session_user::text`).Scan(&listed, &caller); err != nil {
			t.Fatal(err)
		}
		slices.Sort(listed)
		return listed, caller
	}
	listed, owner := logins(testdb.Open(t))
	if !slices.Equal(listed, []string{owner}) {
		t.Errorf("server logins for the owner %s: %v", owner, listed)
	}
	conn, err := pgx.Connect(t.Context(), testdb.SecondOwnerDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	listed, caller := logins(conn)
	want := []string{owner, caller}
	slices.Sort(want)
	if caller == owner || !slices.Equal(listed, want) {
		t.Errorf("server logins for %s: %v, want %v", caller, listed, want)
	}
}

func TestMigration_CountryBoundaryStatistics_Grants(t *testing.T) {
	checkFunctionUpgrade(t, "_country_boundary_statistics.up.sql", map[string]string{"skadia_analyze_country_boundaries()": "maps"}, false)
}

// The state of the rules and the start check change no right of a role.
func TestMigration_RuleState_RoundTrip(t *testing.T) {
	checkFunctionUpgrade(t, "_rule_state_by_name.up.sql", nil, true)
}

func TestMigration_AccountStartCheck_RoundTrip(t *testing.T) {
	checkFunctionUpgrade(t, "_account_start_check.up.sql", nil, true)
}

func TestMigration_ServerLogins_RoundTrip(t *testing.T) {
	checkFunctionUpgrade(t, "_server_logins.up.sql", map[string]string{"skadia_start_problems(bigint,boolean)": ""}, true)
}

func TestMigration_MLLogin_RoundTrip(t *testing.T) {
	checkFunctionUpgrade(t, "_ml_login.up.sql", nil, true)
}

// checkFunctionUpgrade checks a migration that adds functions of the owner.
// callers names the purpose that may run each of them, or none. With rules,
// it may also add objects to the schema of the rules, which no role may use,
// and close or register functions there. A purpose it adds may bring rights
// of its own role.
// Nothing else gains a right, and the way back restores rights and
// definitions.
func checkFunctionUpgrade(t *testing.T, migration string, callers map[string]string, rules bool) {
	t.Helper()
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
	at := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, migration) })
	if at < 1 {
		t.Fatalf("no migration %s", migration)
	}
	for _, m := range all[:at] {
		if err := applyPendingMigration(ctx, pool, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := registerIntermediateTables(ctx, pool); err != nil {
		t.Fatal(err)
	}
	definitions := installedDefinitions(t, pool)
	checkGrantRange(t, pool, migration, migration, func(before, expected, after, roles map[string]string, owner string) {
		for signature, caller := range callers {
			expected["owner function "+signature] = owner
			expected["routine public."+signature] = "{" + caller + "}"
			if caller != "" {
				expected["function "+signature+" "+roles[caller]+" EXECUTE"] = owner + " f"
			}
			for id, role := range roles {
				var may bool
				if err := pool.QueryRow(ctx, "SELECT has_function_privilege($1,$2,'EXECUTE')", role, "public."+signature).Scan(&may); err != nil || may != (id == caller) {
					t.Errorf("%s may execute %s: %t, %v", id, signature, may, err)
				}
			}
		}
		for id, role := range roles {
			if _, known := before["role "+role]; known {
				continue
			}
			for key, value := range after {
				if strings.Contains(key, role) || strings.HasPrefix(key, "purpose "+id+" ") || strings.HasSuffix(key, ".sk_rule_"+id) ||
					value == strings.TrimSuffix(expected[key], "}")+","+id+"}" {
					expected[key] = value
				}
			}
		}
		for key, value := range after {
			if _, known := expected[key]; rules && !known && strings.Contains(key, " skadia_rules.") &&
				(strings.HasPrefix(key, "owner ") || strings.HasPrefix(key, "routine ") || strings.HasSuffix(key, " - EXECUTE")) {
				expected[key] = value
			}
		}
		for key := range expected {
			if _, kept := after[key]; rules && !kept && strings.Contains(key, " skadia_rules.") && strings.HasSuffix(key, " - EXECUTE") {
				delete(expected, key)
			}
		}
		requireSame(t, "upgrade", after, expected)
	})
	upgraded := installedDefinitions(t, pool)
	if slices.Equal(upgraded, definitions) {
		t.Error("the upgrade changed no definition")
	}
	down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(all[at].name, ".up.sql")+".down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, pool, string(down))
	if got := installedDefinitions(t, pool); !slices.Equal(got, definitions) {
		t.Error("the way back left other definitions")
	}
}
