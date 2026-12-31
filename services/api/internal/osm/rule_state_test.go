package osm

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// ruleStates reads the state of the rights of every import table as the
// installation of the access rules computes it, and the identity of the table.
func (f *firstFixture) ruleStates(t *testing.T) (states map[string]string, ids map[string]uint32) {
	t.Helper()
	states, ids = map[string]string{}, map[string]uint32{}
	rows, err := f.Pool.Query(t.Context(), `SELECT c.rel, skadia_rules.actual(c), to_regclass(c.rel)::oid,
		a.actual IS NOT DISTINCT FROM skadia_rules.actual(c)
		FROM skadia_rules.class c JOIN skadia_rules.applied a USING (rel) WHERE c.rel = ANY($1)`, importNames(""))
	if err != nil {
		t.Fatal(err)
	}
	var name, state string
	var id uint32
	var recorded bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &state, &id, &recorded}, func() error {
		states[name], ids[name] = state, id
		if !recorded {
			t.Errorf("%s: the state is not the recorded one", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(states) != len(importNames("")) {
		t.Fatalf("%d of %d tables have a recorded state", len(states), len(importNames("")))
	}
	return states, ids
}

// A server compares the recorded state of the rights when it starts. An
// import and a repair replace tables with ones that have the same rights, so
// both leave the state as recorded. A right taken away by hand does not.
func TestReplacedTablesKeepTheRecordedRights(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	states, ids := f.ruleStates(t)
	replaced := func(step string) {
		t.Helper()
		got, now := f.ruleStates(t)
		if !maps.Equal(got, states) {
			t.Errorf("%s changed the state of the rights", step)
		}
		for name := range ids {
			if now[name] == ids[name] {
				t.Errorf("%s did not replace %s", step, name)
			}
		}
		ids = now
		if err := migrate.CheckStart(t.Context(), f.Pool); err != nil {
			t.Errorf("a server does not start after %s: %v", step, err)
		}
	}

	pool, _ := f.boundMaps(t, 4)
	ctx := dbaccount.MapStructure(t.Context())
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p := &Pipeline{Pool: pool, CheckSchema: f.CheckSchema}
	published, err := p.publishOrMerge(ctx, conn, &importBuild{staging: "staging_sample", region: "sample"}, f.job,
		regionRecorder("sample", "", []string{"ways"}, time.Now()), &phaseRecorder{})
	conn.Release()
	if err != nil || !published {
		t.Fatalf("published=%t: %v", published, err)
	}
	replaced("the import")

	opts := defaultRepairOptions()
	opts.forceDropRename = true
	for _, name := range importNames("") {
		if _, _, err := repairCorruptedTableWith(t.Context(), pool, name, opts); err != nil {
			t.Fatalf("repair %s: %v", name, err)
		}
	}
	replaced("the repair")

	f.exec(t, `DO $$ BEGIN EXECUTE format('REVOKE SELECT ON osm_ways FROM %I', public.skadia_db_role('skadia_account')); END $$`)
	f.check(t, "(SELECT a.actual<>skadia_rules.actual(c) FROM skadia_rules.class c JOIN skadia_rules.applied a USING (rel) WHERE rel='osm_ways')")
	if err := migrate.CheckStart(t.Context(), f.Pool); err == nil || !strings.Contains(err.Error(), "installed ones: osm_ways") {
		t.Errorf("start without a right: %v", err)
	}
}
