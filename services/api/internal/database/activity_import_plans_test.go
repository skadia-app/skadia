package database

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Capture the actual reader SQL on an empty account. The plans can then run
// in the fixture transaction without publishing its rows to other tests.
type importPlanQueries struct {
	queries  []pgx.TraceQueryStartData
	analyzed chan struct{}
}

func (q *importPlanQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if q.analyzed == nil && strings.Contains(data.SQL, "activities") {
		q.queries = append(q.queries, data)
	}
	return ctx
}

func (q *importPlanQueries) TraceQueryEnd(_ context.Context, _ *pgx.Conn, result pgx.TraceQueryEndData) {
	if q.analyzed != nil && result.CommandTag.String() == "ANALYZE" && result.Err == nil {
		select {
		case q.analyzed <- struct{}{}:
		default:
		}
	}
}

func importReaders(t *testing.T, pool *pgxpool.Pool, id string) []pgx.TraceQueryStartData {
	t.Helper()
	var trace importPlanQueries
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = &trace
	readers, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	db := DB{Pool: readers}
	if _, err := db.GetDistribution(t.Context(), id, "sport", "count", OutingFilter{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetYearlyOverview(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetPersonalRecords(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	// Distribution and yearly overview each check the account's zones.
	// Keep these lookups separate from the three reports under test.
	var plans []pgx.TraceQueryStartData
	var checks int
	for _, q := range trace.queries {
		if q.SQL != outingZonesSQL {
			plans = append(plans, q)
			continue
		}
		if len(q.Args) != 1 || q.Args[0] != id {
			t.Fatal("zone lookup must use the requested account")
		}
		checks++
	}
	if checks != 2 || len(plans) != 3 {
		t.Fatalf("got %d zone lookups and %d statistics queries, want 2 and 3", checks, len(plans))
	}
	return plans
}

type importPlan struct {
	Hits     int          `json:"Shared Hit Blocks"`
	Reads    int          `json:"Shared Read Blocks"`
	Loops    int          `json:"Actual Loops"`
	Index    string       `json:"Index Name"`
	Children []importPlan `json:"Plans"`
}

func (p importPlan) accountScans() int {
	var loops int
	if p.Index == "activities_user_id_started_at_idx" || p.Index == "activity_fusion_memberships_user_idx" {
		loops = p.Loops
	}
	for _, child := range p.Children {
		loops = max(loops, child.accountScans())
	}
	return loops
}

type importPlanFixture struct {
	t  *testing.T
	tx pgx.Tx
}

func (f importPlanFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.tx.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

// Each batch has forty activities, including a multisport recording,
// a merged recording with two sources and four recording groups.
func (f importPlanFixture) seed(id string, batches int) {
	f.exec(`INSERT INTO users(id,username) VALUES ($1::uuid, $1::uuid::text)`, id)
	for _, sql := range []string{
		`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,elapsed_time_s,title,parent_id)
		 SELECT md5($1::text||g)::uuid, $1::text::uuid,
		    CASE WHEN g<=$2::int THEN 'multisport' ELSE (ARRAY['running','cycling','hiking','walking'])[1+g%4] END,
		    timestamptz '2020-01-01' + g * interval '7 hours',1000+g,600+g,'Synthetic '||g,
		    CASE WHEN g BETWEEN $2::int+1 AND 4*$2::int THEN md5($1::text||((g-$2::int-1)/3+1))::uuid END
		 FROM generate_series(1,40*$2::int) g`,
		`INSERT INTO activity_fusion_memberships(merged_id,source_id,field_key,user_id)
		 SELECT md5($1::text||(4*$2::int+1+(s-1)/2))::uuid, md5($1::text||(5*$2::int+s))::uuid, k, $1::text::uuid
		 FROM generate_series(1,2*$2::int) s CROSS JOIN unnest(ARRAY['heart_rate','power','cadence']) k`,
		`INSERT INTO recording_groups(id,user_id,primary_activity_id,sport_type)
		 SELECT md5($1::text||'g'||g)::uuid, $1::text::uuid, md5($1::text||(7*$2::int-1+2*g))::uuid,'cycling'
		 FROM generate_series(1,4*$2::int) g`,
		`INSERT INTO recording_group_members(group_id,activity_id)
		 SELECT md5($1::text||'g'||((g+1)/2))::uuid, md5($1::text||(7*$2::int+g))::uuid
		 FROM generate_series(1,8*$2::int) g`,
	} {
		f.exec(sql, id, batches)
	}
	f.exec("SET CONSTRAINTS ALL IMMEDIATE; SET CONSTRAINTS ALL DEFERRED")
}

func (f importPlanFixture) smallAccounts(accounts, size int) {
	if accounts == 0 {
		return
	}
	prefix := uuid.NewString()
	f.exec(`INSERT INTO users(id,username)
		SELECT md5($1::text||i)::uuid, $1::text||i FROM generate_series(1,$2::int) i`, prefix, accounts)
	f.exec(`INSERT INTO activities(user_id,sport_type,started_at,distance_m,elapsed_time_s,title)
		SELECT md5($1::text||i)::uuid,(ARRAY['running','cycling','hiking','walking'])[1+g%4],
		    timestamptz '2020-01-01'+(i*40+g)*interval '3 hours',1000+g,600+g,'Synthetic '||g
		FROM generate_series(1,$2::int) i CROSS JOIN generate_series(1,$3::int) g`, prefix, accounts, size)
}

func (f importPlanFixture) explain(sql string, args ...any) importPlan {
	f.t.Helper()
	var plans []struct{ Plan importPlan }
	if err := f.tx.QueryRow(f.t.Context(), "EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) "+sql, args...).Scan(&plans); err != nil {
		f.t.Fatal(err)
	}
	return plans[0].Plan
}

func (f importPlanFixture) prepare(name string, q pgx.TraceQueryStartData) func(importPlanFixture) importPlan {
	f.exec("PREPARE " + name + " AS " + q.SQL)
	params := make([]string, len(q.Args))
	for i := range params {
		params[i] = fmt.Sprintf("$%d", i+1)
	}
	sql := "EXECUTE " + name + "(" + strings.Join(params, ",") + ")"
	args := append([]any{pgx.QueryExecModeSimpleProtocol}, q.Args...)
	return func(reader importPlanFixture) importPlan { return reader.explain(sql, args...) }
}

func checkImportPlan(t *testing.T, name string, before, after importPlan) {
	t.Helper()
	old, fresh := before.Hits+before.Reads, after.Hits+after.Reads
	t.Logf("%s: account scans %d -> %d, buffers %d -> %d", name, before.accountScans(), after.accountScans(), old, fresh)
	// The planner picks different slow plans for an account it does not
	// know: some scan the account index again for every activity, others
	// read the tables many times over without doing so.
	if before.accountScans() <= 1 && old < 10*fresh {
		t.Errorf("%s: fixture did not reproduce a slow plan", name)
	}
	if after.accountScans() > 1 || fresh >= old {
		t.Errorf("%s: repeated scans or no buffer improvement", name)
	}
}

func TestActivityImportPlans(t *testing.T) {
	pool := testdb.OpenOwn(t)
	id := uuid.NewString()
	queries := importReaders(t, pool, id)
	for _, tc := range []struct {
		name                 string
		small, size, batches int
	}{
		{"new", 0, 0, 40},
		{"four", 4, 1, 40},
		{"many", 300, 20, 160},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			f := importPlanFixture{t, tx}
			f.smallAccounts(tc.small, tc.size)
			if tc.small < 300 {
				f.seed(uuid.NewString(), 40)
			}
			f.exec(analyzeActivityImports)
			f.seed(id, tc.batches)
			testdb.SetRequestAccount(t, tx, id)
			var before []importPlan
			for _, q := range queries {
				before = append(before, f.explain(q.SQL, q.Args...))
			}
			f.exec("RESET ROLE")
			if err := refreshActivityStatisticsTx(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			testdb.SetRequestAccount(t, tx, id)
			for i, name := range []string{"distribution", "yearly", "records"} {
				execute := f.prepare(name, queries[i])
				for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
					f.exec("SET LOCAL plan_cache_mode = " + mode)
					checkImportPlan(t, name+" "+mode, before[i], execute(f))
				}
				f.exec("DEALLOCATE " + name)
			}
		})
	}
}

// Keep the reader session and its prepared statement across the writer's
// commit and shutdown. Only the two synthetic accounts survive the seed tx.
func TestActivityImportPlansWarmConnection(t *testing.T) {
	ctx := t.Context()
	pool := testdb.OpenOwn(t)
	id, prior := uuid.NewString(), uuid.NewString()
	query := importReaders(t, pool, id)[0]
	t.Cleanup(func() {
		for _, table := range []string{"activities WHERE user_id", "users WHERE id"} {
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" IN ($1,$2)", id, prior); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	reader := testdb.SmallPool(t, 1, "force_generic_plan")
	begin := func(p *pgxpool.Pool) importPlanFixture {
		tx, err := p.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return importPlanFixture{t, tx}
	}
	seed := begin(pool)
	defer seed.tx.Rollback(ctx)
	seed.seed(prior, 40)
	seed.exec(analyzeActivityImports)
	if err := seed.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := begin(reader)
	defer r.tx.Rollback(ctx)
	// Prevent an automatic analyze between the two commits and the initial plan.
	r.exec("LOCK TABLE activities IN SHARE UPDATE EXCLUSIVE MODE")
	pid := r.tx.Conn().PgConn().PID()
	batch := begin(pool)
	defer batch.tx.Rollback(ctx)
	batch.seed(id, 40)
	if err := batch.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testdb.SetRequestAccount(t, r.tx, id)
	execute := r.prepare("warm_distribution", query)
	before := execute(r)
	if err := r.tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	trace := &importPlanQueries{analyzed: make(chan struct{}, 1)}
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = trace
	writer, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := &DB{Pool: writer, workerID: "test-import"}
	defer db.Close()
	hash := uuid.NewString()
	parent := &model.Activity{ID: uuid.NewString(), UserID: id, SportType: "multisport", StartedAt: time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC), FileHash: &hash, ImportPendingHash: &hash}
	if err := db.InsertMultisportParent(ctx, parent); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteActivityImport(ctx, id, parent.ID, hash); err != nil {
		t.Fatal(err)
	}
	select {
	case <-trace.analyzed:
	case <-time.After(15 * time.Second):
		t.Fatal("server did not refresh the committed import")
	}
	db.activityStats.close(db.refreshActivityStatistics)
	after := begin(reader)
	defer after.tx.Rollback(ctx)
	if after.tx.Conn().PgConn().PID() != pid {
		t.Fatal("reader connection changed")
	}
	testdb.SetRequestAccount(t, after.tx, id)
	checkImportPlan(t, "warm distribution", before, execute(after))
}

func TestActivityImportStatisticsBound(t *testing.T) {
	db := strictDB(t)
	db.workerID = "statistics"
	ctx := dbaccount.System(t.Context(), dbaccount.Upkeep)
	for _, shutdown := range []bool{false, true} {
		var start time.Time
		if err := db.Pool.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&start); err != nil {
			t.Fatal(err)
		}
		db.ActivityImported()
		if shutdown {
			db.activityStats.close(db.refreshActivityStatistics)
		}
		// A successful command tag alone does not prove a table was analyzed.
		deadline := time.Now().Add(statisticsTimeout)
		for {
			var n int
			err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_all_tables WHERE schemaname='public'
			AND relname IN ('activities','activity_fusion_memberships','recording_groups','recording_group_members')
			AND last_analyze > $1`, start).Scan(&n)
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("shutdown=%t: %d tables analyzed, want 4: %v", shutdown, n, err)
			}
			if n == 4 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}
