package handler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Inspect the actual SQL connection, not an expected wrapper invocation.
// The optional wait is confined to this tracer; product code has no test hook.
type notificationProbeAudit struct {
	counter      *jobStreamQueryCounter
	mu           sync.Mutex
	reads        map[string]int
	pids         map[uint32]bool
	failures     []error
	waitAccount  string
	panicAccount string
	timedOut     bool
	sampleDelay  time.Duration
	inFlight     int
	peak         int
}

func (a *notificationProbeAudit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if a.counter != nil {
		a.counter.TraceQueryStart(ctx, conn, data)
	}
	sql := strings.Join(strings.Fields(data.SQL), " ")
	if !strings.HasPrefix(sql, "SELECT COUNT(*) FROM notifications") {
		if strings.Contains(sql, "FROM notifications") && strings.Contains(sql, "ANY(") {
			a.mu.Lock()
			a.failures = append(a.failures, errors.New("unbound bulk notification query"))
			a.mu.Unlock()
		}
		return ctx
	}
	account, ok := data.Args[0].(string)
	var role, bound, readOnly string
	err := conn.QueryRow(ctx, `SELECT current_user,
		COALESCE(current_setting('app.current_user_id',true),''),
		current_setting('transaction_read_only')`).Scan(&role, &bound, &readOnly)
	expectedRole := dbrole.ForDatabase(dbrole.Request, conn.Config().Database)
	a.mu.Lock()
	a.reads[account]++
	a.pids[conn.PgConn().PID()] = true
	if err != nil || !ok || role != expectedRole || bound != strings.ToLower(account) || readOnly != "on" {
		a.failures = append(a.failures, fmt.Errorf("actual count context: %q/%q/%q for %q: %v", role, bound, readOnly, account, err))
	}
	wait := a.waitAccount == account
	panics := a.panicAccount == account
	delay := a.sampleDelay
	if delay > 0 {
		a.inFlight++
		a.peak = max(a.peak, a.inFlight)
	}
	a.mu.Unlock()
	if panics {
		panic("synthetic notification count panic")
	}
	if wait {
		<-ctx.Done()
		a.mu.Lock()
		a.timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		a.mu.Unlock()
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		return context.WithValue(ctx, notificationProbeInFlightKey{}, a)
	}
	return ctx
}

type notificationProbeInFlightKey struct{}

func (a *notificationProbeAudit) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(notificationProbeInFlightKey{}) == a {
		a.mu.Lock()
		a.inFlight--
		a.mu.Unlock()
	}
}

func (a *notificationProbeAudit) snapshot(t *testing.T) map[string]int {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.failures) != 0 {
		t.Fatalf("notification SQL was not account-bound: %v", a.failures)
	}
	return maps.Clone(a.reads)
}

func notificationProbePool(t *testing.T, fixture *pgxpool.Pool, restricted bool, maxConns int32) (*pgxpool.Pool, *notificationProbeAudit) {
	t.Helper()
	a := &notificationProbeAudit{counter: &jobStreamQueryCounter{counts: map[string]int{}},
		reads: map[string]int{}, pids: map[uint32]bool{}}
	cfg := fixture.Config()
	cfg.MaxConns = maxConns
	cfg.ConnConfig.Tracer = a
	if restricted {
		// The idle session reads no notifications. The nil account lets it count
		// pending activities, of which it finds none.
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			role := dbrole.ForDatabase(dbrole.Readonly, conn.Config().Database)
			_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize()+"; SET app.current_user_id = '"+uuid.Nil.String()+"'")
			return err
		}
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, a
}

func notificationProbeRows(t *testing.T, pool *pgxpool.Pool, account string, count int) []string {
	t.Helper()
	var ids []string
	for range count {
		var id string
		if err := pool.QueryRow(t.Context(), `INSERT INTO public.notifications
			(user_id,category,title,body,read) VALUES($1,'job','Synthetic notification','Synthetic body',false)
			RETURNING id`, account).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func notificationProbePolicy(t *testing.T, pool *pgxpool.Pool, using string) func() {
	t.Helper()
	name := pgx.Identifier{"synthetic_notification_probe_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	execStreamSQL(t, pool, "CREATE POLICY "+name+" ON public.notifications AS RESTRICTIVE FOR SELECT TO "+
		pgx.Identifier{role}.Sanitize()+" USING ("+using+")")
	var once sync.Once
	drop := func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := pool.Exec(ctx, "DROP POLICY "+name+" ON public.notifications"); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(drop)
	return drop
}

// sampledUnread returns the notification counters of a sample of the job
// display. An account without that counter is missing, never zero.
func sampledUnread(ctx context.Context, db *database.DB, accounts []string) (map[string]int, error) {
	sampled, err := db.SampleAccountCounts(ctx, accounts)
	counts := map[string]int{}
	for account, c := range sampled {
		if c.UnreadNotifications != nil {
			counts[account] = *c.UnreadNotifications
		}
	}
	return counts, err
}

func TestNotificationProbeUsesBoundCountsAndReleasesConnections(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := insertTestUser(t, fixture), insertTestUser(t, fixture)
	notificationProbeRows(t, fixture, a, 2)
	pool, audit := notificationProbePool(t, fixture, true, 1)
	db := &database.DB{Pool: pool}
	var direct bool
	if err := pool.QueryRow(t.Context(), `SELECT has_any_column_privilege(current_user,'public.notifications','SELECT')`).Scan(&direct); err != nil || direct {
		t.Fatalf("idle role must not read notifications: %v/%v", direct, err)
	}
	for _, user := range []string{a, b, a} {
		want := 2
		if user == b {
			want = 0
		}
		got, err := sampledUnread(t.Context(), db, []string{user, user})
		if err != nil || len(got) != 1 || got[user] != want {
			t.Fatalf("bound sample: %v, %v", got, err)
		}
		var binding string
		if err := pool.QueryRow(t.Context(), `SELECT COALESCE(current_setting('app.current_user_id',true),'')`).Scan(&binding); err != nil || binding != uuid.Nil.String() {
			t.Fatalf("released connection retained binding: %q/%v", binding, err)
		}
	}
	if got := audit.snapshot(t); got[a] != 2 || got[b] != 1 {
		t.Fatalf("duplicate sampling: %v", got)
	}
	audit.mu.Lock()
	pids := len(audit.pids)
	audit.mu.Unlock()
	if pids != 1 {
		t.Fatalf("A/B/A did not reuse one backend: %d", pids)
	}

	// The row restriction itself must work even without the DAO's WHERE clause.
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	if _, err = tx.Exec(t.Context(), "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), "SET LOCAL app.current_user_id = ''"); err != nil {
		t.Fatal(err)
	}
	var missing int
	if err = tx.QueryRow(t.Context(), "SELECT COUNT(*) FROM public.notifications").Scan(&missing); err != nil || missing != 0 {
		t.Fatalf("missing binding exposed data: %d/%v", missing, err)
	}
	// Bind as the login, then restore Request, exactly as the production helper.
	if _, err = tx.Exec(t.Context(), "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), "SELECT set_config('app.current_user_id',$1,true)", b); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	var foreign int
	if err = tx.QueryRow(t.Context(), "SELECT COUNT(*) FROM public.notifications").Scan(&foreign); err != nil || foreign != 0 {
		t.Fatalf("B sees A without a WHERE guard: %d/%v", foreign, err)
	}
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	conn.Release()
	// Empty, invalid and canceled callers cannot trigger a privileged fallback.
	if got, err := sampledUnread(t.Context(), db, nil); err != nil || len(got) != 0 {
		t.Fatalf("empty sample: %v/%v", got, err)
	}
	if got, err := sampledUnread(t.Context(), db, []string{"invalid", a}); err == nil || len(got) != 1 || got[a] != 2 {
		t.Fatalf("invalid account spoiled valid one: %v/%v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := sampledUnread(ctx, db, []string{a, b}); !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Fatalf("canceled sample: %v/%v", got, err)
	}
}

func TestNotificationProbeFansOutOnlyAuthorizedCounts(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := insertTestUser(t, fixture), insertTestUser(t, fixture)
	ids := notificationProbeRows(t, fixture, a, 2)
	notificationProbeRows(t, fixture, b, 1)
	notificationProbePolicy(t, fixture, "id <> '"+ids[1]+"'::uuid")
	pool, audit := notificationProbePool(t, fixture, false, 4)
	h := newTestHandler(t, pool)
	h.jobStreams.timing = &manualJobStreamTiming
	a1, a2, bs := openJobStream(t, h, a, false), openJobStream(t, h, a, false), openJobStream(t, h, b, false)
	for _, client := range []*jobStreamClient{a1, a2, bs} {
		e := client.first()
		if e.Data.UnreadNotifications == nil || *e.Data.UnreadNotifications != 1 {
			t.Fatalf("initial bound count: %+v", e.Data)
		}
	}
	before := audit.snapshot(t)
	probes, pending := audit.counter.count("probe"), audit.counter.count("count")
	execStreamSQL(t, fixture, "UPDATE public.notifications SET read=true WHERE id=$1", ids[0])
	notificationProbeRows(t, fixture, b, 1)
	probeJobStreams(h, true)
	for _, client := range []*jobStreamClient{a1, a2} {
		client.next("authorized zero", func(e jobStreamEvent) bool {
			return e.Data.UnreadNotifications != nil && *e.Data.UnreadNotifications == 0
		})
	}
	bs.next("B's two notifications", func(e jobStreamEvent) bool {
		return e.Data.UnreadNotifications != nil && *e.Data.UnreadNotifications == 2
	})
	after := audit.snapshot(t)
	if after[a]-before[a] != 1 || after[b]-before[b] != 1 {
		t.Fatalf("one sample per account, not per tab: before=%v after=%v", before, after)
	}
	if audit.counter.count("probe")-probes != 1 || audit.counter.count("count")-pending != 4 {
		t.Fatal("job probe batching or the dedup of the counts per account changed")
	}

	notificationProbeRows(t, fixture, a, 1) // Ensure A has a visible unread row that evaluates the error.
	// A genuine Request-only policy error must not publish zero for A or drop B.
	// Use a runtime expression: no immutable literal division folded at planning.
	drop := notificationProbePolicy(t, fixture, "CASE WHEN current_setting('app.current_user_id',true)='"+a+
		"' THEN 1/(length(current_setting('app.current_user_id',true))-36)=1 ELSE true END")
	execStreamSQL(t, fixture, `INSERT INTO activities(user_id,sport_type,started_at,enrichment_status)
		VALUES($1,'running',NOW(),'pending')`, a)
	notificationProbeRows(t, fixture, b, 1)
	probeJobStreams(h, true)
	for _, client := range []*jobStreamClient{a1, a2} {
		e := client.next("A's independent pending count", func(e jobStreamEvent) bool {
			return e.Data.PendingEnrichments != nil && *e.Data.PendingEnrichments == 1
		})
		if e.Data.UnreadNotifications != nil {
			t.Fatalf("failed A count was published as %d", *e.Data.UnreadNotifications)
		}
	}
	bs.next("unaffected B count", func(e jobStreamEvent) bool {
		return e.Data.UnreadNotifications != nil && *e.Data.UnreadNotifications == 3
	})
	audit.snapshot(t)
	drop()
	// A later successful count remains publishable; nil is not a permanent cache.
	execStreamSQL(t, fixture, "UPDATE public.notifications SET read=false WHERE id=$1", ids[0])
	probeJobStreams(h, true)
	for _, client := range []*jobStreamClient{a1, a2} {
		client.next("recovered own count", func(e jobStreamEvent) bool {
			return e.Data.UnreadNotifications != nil && *e.Data.UnreadNotifications == 2
		})
	}
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatalf("open streams retained a transaction: %v", err)
	}
}

func TestNotificationProbeBoundsOneAccountWithoutLosingOthers(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := insertTestUser(t, fixture), insertTestUser(t, fixture)
	notificationProbeRows(t, fixture, a, 1)
	notificationProbeRows(t, fixture, b, 2)
	pool, audit := notificationProbePool(t, fixture, true, 2)
	audit.waitAccount = a
	db := &database.DB{Pool: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	counts, err := sampledUnread(ctx, db, []string{a, b, a})
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("individual timeout was not bounded separately: %v/%v", err, ctx.Err())
	}
	if _, ok := counts[a]; ok || len(counts) != 1 || counts[b] != 2 {
		t.Fatalf("timed-out account produced zero or discarded B: %v", counts)
	}
	audit.snapshot(t)
	audit.mu.Lock()
	timedOut := audit.timedOut
	audit.waitAccount = ""
	audit.mu.Unlock()
	if !timedOut {
		t.Fatal("the slow count did not receive its deadline")
	}
	if got, err := sampledUnread(t.Context(), db, []string{a, b}); err != nil || got[a] != 1 || got[b] != 2 {
		t.Fatalf("count pool did not recover: %v/%v", got, err)
	}
}

func TestNotificationProbeContainsPanicsPerAccount(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := insertTestUser(t, fixture), insertTestUser(t, fixture)
	notificationProbeRows(t, fixture, a, 1)
	notificationProbeRows(t, fixture, b, 2)
	pool, audit := notificationProbePool(t, fixture, true, 2)
	audit.panicAccount = a
	db := &database.DB{Pool: pool}
	counts, err := sampledUnread(t.Context(), db, []string{a, b})
	if err == nil || !strings.Contains(err.Error(), "synthetic notification count panic") {
		t.Fatalf("sample panic did not become a failed count: %v", err)
	}
	if _, ok := counts[a]; ok || len(counts) != 1 || counts[b] != 2 {
		t.Fatalf("panicking account spoiled other results: %v", counts)
	}
	audit.snapshot(t)
	audit.mu.Lock()
	audit.panicAccount = ""
	audit.mu.Unlock()
	if got, err := sampledUnread(t.Context(), db, []string{a, b}); err != nil || got[a] != 1 || got[b] != 2 {
		t.Fatalf("count pool did not recover after panic: %v/%v", got, err)
	}
}

func TestNotificationProbeLimitsConcurrentAccountSamples(t *testing.T) {
	fixture := testdb.Open(t)
	var accounts []string
	for range 8 {
		account := insertTestUser(t, fixture)
		notificationProbeRows(t, fixture, account, 1)
		accounts = append(accounts, account)
	}
	// The pool is deliberately larger than the approved four workers. The
	// tracer delay measures overlapping actual count statements, not goroutine
	// creation, without adding a product test hook or timing-based SLA.
	pool, audit := notificationProbePool(t, fixture, true, 8)
	audit.sampleDelay = 50 * time.Millisecond
	db := &database.DB{Pool: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started := time.Now()
	counts, err := sampledUnread(ctx, db, accounts)
	elapsed := time.Since(started)
	if err != nil || len(counts) != len(accounts) {
		t.Fatalf("bounded complete sample: %v/%v", counts, err)
	}
	reads := audit.snapshot(t)
	for _, account := range accounts {
		if counts[account] != 1 || reads[account] != 1 {
			t.Fatalf("account sample was omitted or repeated: counts=%v reads=%v", counts, reads)
		}
	}
	audit.mu.Lock()
	peak, active := audit.peak, audit.inFlight
	audit.mu.Unlock()
	if peak < 1 || peak > 4 || active != 0 {
		t.Fatalf("active count statements peak=%d remaining=%d; want 1..4 and none remaining", peak, active)
	}
	t.Logf("8 distinct account counts: peak=%d, elapsed=%s, tracer delay=%s per count (not a throughput benchmark)", peak, elapsed, audit.sampleDelay)
}
