package migrate

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestServerLogins(t *testing.T) {
	pool := installedPool(t)
	ctx := t.Context()
	setup := func(t *testing.T) {
		t.Helper()
		if err := RunWithServerLogins(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	// An installation without the logins stays as it was.
	if created := textRows(t, pool, "SELECT dbrole::text,'' FROM skadia_rules.logins JOIN pg_roles ON rolname=dbrole"); len(created) != 0 {
		t.Fatalf("the migration created %v", created)
	}
	grants, rules := startupGrants(t, pool), ruleSnapshot(t, pool)
	setup(t)

	t.Run("repeated and concurrent setup", func(t *testing.T) {
		state := func() []string {
			return append(ruleSnapshot(t, pool), slices.Sorted(maps.Values(textRows(t, pool, "SELECT rolname::text,rolname||xmin::text||coalesce(rolpassword,'') FROM pg_authid WHERE shobj_description(oid,'pg_authid')='Skadia database role for '||current_database()")))...)
		}
		before := state()
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if err := RunWithServerLogins(ctx, pool); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		for _, line := range state() {
			if !slices.Contains(before, line) {
				t.Errorf("a further setup changed the installation: %s", line)
			}
		}
	})

	// The way back removes the logins.
	t.Run("back and forward", func(t *testing.T) {
		at := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_server_logins.up.sql") })
		if at < 1 {
			t.Fatal("no migration")
		}
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(all[at].name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
		execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[at-1].version)
		if err := Run(ctx, pool); err != nil {
			t.Fatal(err)
		}
		requireSame(t, "rights without the logins", startupGrants(t, pool), grants)
		if !slices.Equal(ruleSnapshot(t, pool), rules) {
			t.Error("the rules differ after the way back and forward")
		}
		setup(t)
	})
}
