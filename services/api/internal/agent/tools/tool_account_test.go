package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// Exercise both login paths with one connection each. A nested checkout
// of the same pool must not be needed to finish an audit or a preview.
func singleToolDB(t *testing.T) *database.DB {
	t.Helper()
	pool, accounts := strict.Open(t)
	small := func(cfg *pgxpool.Config) *pgxpool.Pool {
		cfg.MaxConns = 1
		p, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	cfg, err := pgxpool.ParseConfig(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.InstallReadonly(cfg); err != nil {
		t.Fatal(err)
	}
	return &database.DB{Pool: small(pool.Config()), Accounts: accounts, ReadonlyPool: small(cfg)}
}

func checkToolRole(ctx context.Context, q database.Querier, userID, base string, read bool) error {
	var role, db, owner string
	var admin, ro bool
	err := q.QueryRow(ctx, `SELECT current_user,current_database(),current_setting('app.current_user_id'),
		current_setting('app.admin')::boolean,current_setting('transaction_read_only')::boolean`).Scan(&role, &db, &owner, &admin, &ro)
	if err != nil {
		return err
	}
	if owner != userID || role != dbrole.ForDatabase(base, db) || admin || ro != read {
		return errors.New("unexpected tool role, owner or transaction mode")
	}
	return nil
}

func TestToolReadServices(t *testing.T) {
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_LIMIT_PER_HOUR", "3")
	db, owner := strictEnvelopeDB(t)
	other := uuid.NewString()
	reg := NewRegistry()
	for _, name := range []string{"plain_read", "audited_read"} {
		tool := &Tool{Name: name, Group: GroupOther, ForeignText: ForeignTextNone, Rights: rightsIn(agent.ScopePublic), Permission: PermissionRead, RateLimitPerHour: 10,
			InputSchema: json.RawMessage(`{"type":"object"}`),
			ExecuteRead: func(ctx context.Context, d *Deps, userID string, _ json.RawMessage) (any, error) {
				if err := checkToolRole(ctx, d.DB.Pool, userID, "skadia_tool_ro", true); err != nil {
					return nil, err
				}
				if _, err := statisticsToday(ctx, d, other); err != nil {
					return nil, err
				}
				if state := geocodePlaceQuota(d).Allow(ctx, other); !state.Used {
					return nil, errors.New("place quota")
				}
				got := consumeLiveWeatherQuota(ctx, d, other, liveWeatherConfig{}, time.Time{})
				if got["consumed"] != true || got["limit_per_hour"] != 3 {
					return nil, errors.New("weather quota")
				}
				return map[string]any{"ok": true}, nil
			}}
		if name == "audited_read" {
			tool.AuditMode = AuditRead
		}
		registerWorking(reg, tool)
	}
	g := NewGateway(reg, actionDeps(t, db, owner))
	for _, name := range reg.Names() {
		_, err := g.Read(dbaccount.Authenticated(t.Context(), owner, true, true), ReadRequest{Access: agent.Assistant(), UserID: owner, ToolName: name, SessionID: uuid.NewString(), ToolCallID: name, Args: json.RawMessage("{}")})
		if err != nil {
			t.Fatal(name, err)
		}
	}
	for key, want := range map[string]int{"tool:plain_read": 1, "tool:audited_read": 1, "geosearch:external": 2, "weather:live": 2} {
		var count int
		err := db.Pool.QueryRow(dbaccount.As(t.Context(), owner), "SELECT sum(count) FROM agent_rate_limits WHERE user_id=$1 AND bucket_key=$2", owner, key).Scan(&count)
		if err != nil || count != want {
			t.Errorf("%s count=%d, want %d: %v", key, count, want, err)
		}
	}
}

func TestToolWriteRoles(t *testing.T) {
	db, owner := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManagerWithPool(db.Pool, time.Minute)
	defer confirm.Close()
	reg := NewRegistry()
	executed := 0
	tool := testWriteTool("update_activity_title", func(ctx context.Context, d *WriteExecutionDeps, id string, _ json.RawMessage) (any, error) {
		executed++
		return map[string]bool{"saved": true}, checkToolRole(ctx, d.Tx, id, "skadia_tool_rw", false)
	})
	checks := 0
	check := func(ctx context.Context) error {
		checks++
		return checkToolRole(ctx, db.Pool, owner, "skadia_tool_ro", true)
	}
	tool.PrepareWrite = func(ctx context.Context, _ *Deps, _ string, _ json.RawMessage) (*PreparedWrite, error) {
		return &PreparedWrite{checkPending: func(ctx context.Context) (func(context.Context) error, func(), error) {
			return check, func() {}, checkToolRole(ctx, db.Pool, owner, "skadia_tool_ro", true)
		}}, check(ctx)
	}
	tool.SummaryForUser = func(ctx context.Context, _ *Deps, _ string, _ json.RawMessage) (WriteSummary, error) {
		return WriteSummary{Text: "Update"}, check(ctx)
	}
	registerWorking(reg, tool)
	g := NewGateway(reg, actionDepsWithConfirm(db, owner, confirm))
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: owner, SessionID: uuid.NewString(), ToolCallID: "save", ToolName: tool.Name, Args: json.RawMessage(`{"id":"a"}`)}
	prepared, err := g.PrepareAction(t.Context(), req)
	if err != nil || checks != 3 {
		t.Fatalf("checks=%d: %v", checks, err)
	}
	own := dbaccount.As(t.Context(), owner)
	if !confirm.ResolveForUser(own, owner, req.SessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("resolve")
	}
	for range 2 {
		if _, err := g.ExecuteConfirmedAction(t.Context(), prepared.ActionID, owner); err != nil {
			t.Fatal(err)
		}
	}
	if executed != 1 {
		t.Fatalf("executed %d times", executed)
	}
}

func TestToolEntryRefusesConflictingOrigin(t *testing.T) {
	pool, accounts := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"invalid identity": 7})
	db := &database.DB{Pool: pool, Accounts: accounts}
	g := NewGateway(NewRegistry(), &Deps{DB: db, Access: func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) {
		t.Fatal("loaded rights")
		return nil, nil
	}})
	ctx := dbaccount.As(t.Context(), uuid.NewString())
	owner := uuid.NewString()
	req := ToolExecutionRequest{Access: agent.Assistant(), UserID: owner}
	before := pool.Stat().AcquireCount()
	_, list := g.Catalog(ctx, agent.ToolCatalogRequest{UserID: owner, Access: agent.Assistant()})
	_, read := g.Read(ctx, ReadRequest{ToolExecutionRequest: req})
	_, execute := g.ExecuteConfirmedAction(ctx, "audit:1", owner)
	_, status := g.GetActionStatus(ctx, "audit:1", owner)
	_, legacy := g.ExecuteConfirmed(ctx, req)
	for _, err := range []error{list, read, execute, status, legacy, g.RecordDeclined(ctx, req, ""), g.RecordDeclinedAction(ctx, "audit:1", owner, "")} {
		if !errors.Is(err, dbaccount.ErrCrossed) {
			t.Errorf("unexpected refusal: %v", err)
		}
	}
	if pool.Stat().AcquireCount() != before {
		t.Fatal("accessed database before checking caller")
	}
}

func TestToolDayMatchesProfile(t *testing.T) {
	setup, id := executionEnvelopeTestDB(t)
	for _, mode := range []dbaccount.Mode{dbaccount.Off, dbaccount.Strict} {
		pool, sw := strict.OpenProbe(t, mode, nil)
		d := &Deps{DB: &database.DB{Pool: pool, Accounts: sw}}
		ctx := dbaccount.As(t.Context(), id)
		for _, state := range []string{"is_active=false,deleted_at=NULL,timezone='Pacific/Auckland'", "is_active=true,timezone='UTC'", "deleted_at=now()"} {
			if _, err := setup.Pool.Exec(t.Context(), "UPDATE users SET "+state+" WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
			profile, err := setup.GetUserByID(t.Context(), id)
			day, got := statisticsToday(ctx, d, id)
			if err != nil {
				if !errors.Is(got, pgx.ErrNoRows) {
					t.Fatalf("deleted account: %v", got)
				}
			} else if got != nil || !day.Equal(calendar.AccountDay(time.Now(), profile.Timezone)) {
				t.Fatalf("day=%v zone=%q: %v", day, profile.Timezone, got)
			}
		}
	}
}

func TestExternalReadChargesOnce(t *testing.T) {
	db, owner := strictEnvelopeDB(t)
	base, provider := geocodeGateway(grantedAccess())
	base.Deps.DB = db
	base.Deps.GeoSearchQuota = nil
	g := NewGateway(base.Registry, base.Deps)
	req := geocodeRequest(true)
	req.UserID = owner
	out, err := g.Read(t.Context(), req)
	if err != nil || out.Question == nil {
		t.Fatalf("request: %v", err)
	}
	if _, err := out.Question.Approve(t.Context()); err != nil || provider.calls != 1 {
		t.Fatalf("approval calls=%d: %v", provider.calls, err)
	}
	for _, key := range []string{"tool:geocode_place", "geosearch:external"} {
		var n int
		if err := db.Pool.QueryRow(dbaccount.As(t.Context(), owner), "SELECT sum(count) FROM agent_rate_limits WHERE user_id=$1 AND bucket_key=$2", owner, key).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s count=%d: %v", key, n, err)
		}
	}
}

func TestReaderRejectsWritesOnBothPools(t *testing.T) {
	_, owner := executionEnvelopeTestDB(t)
	pool, sw := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"permission denied": 2, "permission denied on the reader login": 1})
	db := &database.DB{Pool: pool, Accounts: sw}
	if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	defer db.ReadonlyPool.Close()
	ctx := dbaccount.AsReadOnly(dbaccount.As(t.Context(), owner))
	for _, p := range []*pgxpool.Pool{pool, db.ReadonlyPool} {
		_, err := p.Exec(ctx, "UPDATE tags SET name=name WHERE user_id=$1", owner)
		if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || (pg.Code != "42501" && pg.Code != "25006") {
			t.Fatalf("expected read-only rejection: %v", err)
		}
	}
	// A direct use of the fallback limiter still reports the failed SQL.
	if !geocodePlaceQuota(&Deps{DB: db}).Allow(ctx, owner).Used {
		t.Fatal("missing local fallback")
	}
}

func TestWorkAfterCommitOutlivesRequest(t *testing.T) {
	db, owner := strictEnvelopeDB(t)
	reg := NewRegistry()
	done := make(chan error, 1)
	start := make(chan struct{})
	ctx, cancel := context.WithCancel(dbaccount.Authenticated(t.Context(), owner, true, true))
	defer cancel()
	reg.Register(testWriteTool("update_activity_title", func(_ context.Context, d *WriteExecutionDeps, user string, _ json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, appendAfterCommit(d, func(work context.Context) {
			<-start
			done <- checkToolRole(work, d.DB.Pool, user, "skadia_account", false)
		})
	}))
	g := NewGateway(reg, actionDeps(t, db, owner))
	req := ToolExecutionRequest{Access: agent.Assistant(), UserID: owner, ToolName: "update_activity_title", ToolCallID: "once", SessionID: uuid.NewString(), Args: json.RawMessage(`{"id":"a"}`)}
	if _, err := g.PrepareConfirmation(ctx, req); err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, g.ExecutionEnvelope, req.SessionID, req.ToolCallID)
	_, err := g.ExecuteConfirmed(ctx, req)
	cancel()
	g.Deps.Access = grantedAccess()
	close(start)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing work")
	}
}
