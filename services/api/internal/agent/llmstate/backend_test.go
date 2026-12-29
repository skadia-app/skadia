package llmstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
)

func writeBody(t *testing.T, w io.Writer, body string) {
	t.Helper()
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write response: %v", err)
	}
}

func TestBackendScopes(t *testing.T) {
	const (
		base    = "https://llm.example/v1"
		backend = model.LLMBackendOpenAI
	)
	secrets := secretstoretest.Ring(0xab)
	makeBackend := func(kind, url, name, key string, secrets *secretstore.Ring) *Backend {
		t.Helper()
		b, err := New(nil, kind, url, name, key, secrets)
		if err != nil {
			t.Fatal(err)
		}
		if len(b.quota) != 32 || len(b.rules) != 32 || bytes.Equal(b.quota, b.rules) {
			t.Fatal("expected independent 32-byte scopes")
		}
		return b
	}
	ref := makeBackend(backend, base, "Sample", "key", secrets)
	for _, tc := range []struct {
		label, kind, url, name, key string
		secrets                     *secretstore.Ring
		quota, rules                bool
	}{
		{"canonical", backend, "https://LLM.EXAMPLE:443/", "Sample", "key", secretstoretest.Ring(0xab), true, true},
		{"path", backend, base + "/other", "Sample", "key", secrets, true, false},
		{"model", backend, base, "sample", "key", secrets, true, false},
		{"backend", model.LLMBackendOllama, base, "Sample", "key", secrets, true, false},
		{"port", backend, "https://llm.example:8443/v1", "Sample", "key", secrets, false, false},
		{"host", backend, "https://other.example/v1", "Sample", "key", secrets, false, false},
		{"scheme", backend, "http://llm.example/v1", "Sample", "key", secrets, false, false},
		{"rotation", backend, base, "Sample", "other", secrets, false, false},
		{"keyless", backend, base, "Sample", "", nil, false, false},
		{"secret", backend, base, "Sample", "key", secretstoretest.Ring(0xcd), false, false},
	} {
		b := makeBackend(tc.kind, tc.url, tc.name, tc.key, tc.secrets)
		if bytes.Equal(ref.quota, b.quota) != tc.quota || bytes.Equal(ref.rules, b.rules) != tc.rules {
			t.Errorf("%s: incorrect quota or learning scope", tc.label)
		}
	}
	if _, err := New(nil, backend, base, "Sample", "key", nil); err == nil {
		t.Fatal("credential accepted without encryption key")
	}
}

func testBackends(t *testing.T, base string) (*Backend, *Backend) {
	t.Helper()
	if base == "" {
		base = "https://" + uuid.NewString() + ".example/v1"
	}
	open := func() *Backend {
		b, err := New(testdb.Open(t), model.LLMBackendOpenAI, base, "probe", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	a, b := open(), open()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
		defer cancel()
		if _, err := a.pool.Exec(ctx, `DELETE FROM llm_parameter_rules WHERE scope=$1`, a.rules); err != nil {
			t.Error(err)
		}
		if _, err := a.pool.Exec(ctx, `DELETE FROM llm_backend_state WHERE scope=$1`, a.quota); err != nil {
			t.Error(err)
		}
	})
	return a, b
}

func seedRole(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	role := "probe-" + uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO llm_system_config(role,backend_type,enabled,model_name) VALUES($1,'openai',true,'probe')`, role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM llm_system_config WHERE role=$1`, role); err != nil {
			t.Error(err)
		}
	})
	return role
}

func TestRulesMergeAcrossPoolsAndRespectExpiryAndVersions(t *testing.T) {
	a, b := testBackends(t, "")
	ctx := t.Context()
	var wg sync.WaitGroup
	wg.Go(func() {
		a.learn(ctx, []llmwire.Rule{{Name: "max_tokens"}, {Name: "top_p"}, {Name: "temperature", Value: "0.8"}})
	})
	wg.Go(func() {
		b.learn(ctx, []llmwire.Rule{{Name: "max_tokens"}, {Name: "stream_options"}, {Name: "reasoning_effort", Value: "high"}})
	})
	wg.Wait()
	loaded := a.load(ctx, []string{"high", "0.8"})
	if len(loaded) != 5 || len(b.load(ctx, []string{"low", "0.1"})) != 3 {
		t.Fatalf("unexpected merged rules %v", loaded)
	}
	version := func() int64 {
		for _, r := range b.load(ctx, nil) {
			if r.Name == "max_tokens" {
				return r.Version
			}
		}
		return 0
	}
	v := version()
	if v == 0 || version() != v {
		t.Fatal("missing or refreshed mapping on read")
	}
	if _, err := a.pool.Exec(ctx, `UPDATE llm_parameter_rules SET expires_at=expires_at+interval '1 second' WHERE scope=$1 AND rule='max_tokens'`, a.rules); err != nil {
		t.Fatal(err)
	}
	a.learn(ctx, []llmwire.Rule{{Name: "max_tokens", Remove: true, Version: v}})
	next := version()
	if next == 0 || next == v {
		t.Fatal("stale removal affected a refreshed mapping")
	}
	b.learn(ctx, []llmwire.Rule{{Name: "max_tokens", Remove: true, Version: next}})
	if version() != 0 {
		t.Fatal("current mapping not removed")
	}
	if _, err := a.pool.Exec(ctx, `UPDATE llm_parameter_rules SET expires_at=clock_timestamp()-interval '1 second' WHERE scope=$1`, a.rules); err != nil {
		t.Fatal(err)
	}
	if got := b.load(ctx, []string{"high", "0.8"}); len(got) != 0 {
		t.Fatalf("expired rules visible: %v", got)
	}
}

func TestConcurrentValueRulesEvictEarliestPerField(t *testing.T) {
	a, b := testBackends(t, "")
	ctx := t.Context()
	a.learn(ctx, []llmwire.Rule{{Name: "temperature", Value: "0"}, {Name: "top_p", Value: "0"}})
	if _, err := a.pool.Exec(ctx, `UPDATE llm_parameter_rules SET expires_at=clock_timestamp()+interval '1 hour' WHERE scope=$1`, a.rules); err != nil {
		t.Fatal(err)
	}
	var values = []string{"0"}
	var left, right []llmwire.Rule
	for i := 1; i <= 16; i++ {
		value := "0." + strconv.Itoa(10+i)
		values = append(values, value)
		rule := llmwire.Rule{Name: "temperature", Value: value}
		if i%2 == 0 {
			left = append(left, rule)
		} else {
			right = append(right, rule)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { a.learn(ctx, left) })
	wg.Go(func() { b.learn(ctx, right) })
	wg.Wait()
	if got := b.load(ctx, values); len(got) != 17 {
		t.Fatalf("expected 16 temperature values and one top_p: %v", got)
	}
	if got := a.load(ctx, []string{"0"}); len(got) != 1 || got[0].Name != "top_p" {
		t.Fatalf("wrong value evicted: %v", got)
	}
}

func TestClientLearnsAcrossPoolsAndCallModes(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		switch posts.Add(1) {
		case 1:
			if body["presence_penalty"] != 0.2 || body["reasoning_effort"] != "high" {
				t.Errorf("first request %v", body)
			}
			w.WriteHeader(400)
			writeBody(t, w, "Penalty is not enabled")
		case 2:
			if body["presence_penalty"] != nil || body["reasoning_effort"] != "high" {
				t.Errorf("second request %v", body)
			}
			w.WriteHeader(422)
			writeBody(t, w, `{"error":{"code":"unsupported_value","param":"reasoning_effort"}}`)
		case 3:
			if body["presence_penalty"] != nil || body["reasoning_effort"] != nil {
				t.Errorf("third request %v", body)
			}
			writeBody(t, w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		case 4, 5:
			if body["presence_penalty"] != nil || posts.Load() == 4 && body["reasoning_effort"] != nil || posts.Load() == 5 && body["reasoning_effort"] != "low" {
				t.Errorf("incorrect persisted rule application: %v", body)
			}
			writeBody(t, w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		default:
			t.Error("unexpected extra request")
		}
	}))
	defer srv.Close()
	a, b := testBackends(t, srv.URL)
	client := func(backend *Backend, effort string) llmwire.ProviderClient {
		c, err := llmwire.NewProviderClient(model.LLMBackendOpenAI, srv.URL, "", srv.Client(), backend.Policy(effort))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	req := llmwire.ChatRequest{Model: "probe", Messages: []llmwire.ChatMessage{{Role: "user", Content: "hello"}}, PresencePenalty: new(0.2)}
	s := client(a, "high").Stream(t.Context(), req)
	for s.Next() {
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	for _, effort := range []string{"high", "low"} {
		if _, err := client(b, effort).Complete(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	if posts.Load() != 5 {
		t.Fatalf("got %d requests, want 5", posts.Load())
	}
}

func acquireLease(t *testing.T, b *Backend, role string, rpm int) (context.Context, *Lease) {
	t.Helper()
	ctx, l, err := b.Acquire(t.Context(), role, 0, rpm)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Release)
	return ctx, l
}

func TestLeaseContentionSpacingCancellationAndRevision(t *testing.T) {
	a, b := testBackends(t, "")
	first, second := seedRole(t, a.pool), seedRole(t, b.pool)
	ctx, lease := acquireLease(t, a, first, 1)
	if _, unexpected, err := b.Acquire(t.Context(), second, 0, 0); !errors.Is(err, ErrBusy) {
		if unexpected != nil {
			unexpected.Release()
		}
		t.Fatalf("concurrent evaluation: %v", err)
	}
	other, _ := testBackends(t, "")
	acquireLease(t, other, second, 0)
	if err := lease.Reserve(ctx, nil); err != nil {
		t.Fatal(err)
	}
	lease.Release()

	run, next := acquireLease(t, b, second, 0)
	waitCtx, cancel := context.WithTimeout(run, time.Second)
	defer cancel()
	var waiting bool
	err := next.Reserve(waitCtx, func() {
		waiting = true
		cancel()
	})
	if !waiting || !errors.Is(err, context.Canceled) {
		t.Fatalf("shared slot ignored, waiting=%v err=%v", waiting, err)
	}
	var preserved bool
	if err := a.pool.QueryRow(run, `SELECT next_eval_at>clock_timestamp()+interval '50 seconds' FROM llm_backend_state WHERE scope=$1`, a.quota).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("canceled wait lost previous reservation: %v", err)
	}
	if _, err := a.pool.Exec(run, `UPDATE llm_backend_state SET next_eval_at=clock_timestamp()+interval '100 milliseconds' WHERE scope=$1`, a.quota); err != nil {
		t.Fatal(err)
	}
	var earliest time.Time
	if err := a.pool.QueryRow(run, `SELECT next_eval_at FROM llm_backend_state WHERE scope=$1`, a.quota).Scan(&earliest); err != nil {
		t.Fatal(err)
	}
	if err := next.Reserve(run, nil); err != nil {
		t.Fatal(err)
	}
	var reserved time.Time
	if err := a.pool.QueryRow(run, `SELECT next_eval_at FROM llm_backend_state WHERE scope=$1`, a.quota).Scan(&reserved); err != nil || reserved.Before(earliest) {
		t.Fatalf("reservation %v before previous slot %v: %v", reserved, earliest, err)
	}
	if _, err := a.pool.Exec(run, `UPDATE llm_system_config SET updated_at=now() WHERE role=$1`, second); err != nil {
		t.Fatal(err)
	}
	if err := next.Reserve(run, nil); !errors.Is(err, ErrChanged) {
		t.Fatalf("role revision ignored: %v", err)
	}
}

func TestStaleOwnerCannotReserveSaveOrReleaseNewLease(t *testing.T) {
	a, b := testBackends(t, "")
	role := seedRole(t, a.pool)
	stale, old := acquireLease(t, a, role, 0)
	if _, err := b.pool.Exec(stale, `UPDATE llm_backend_state SET lease_until=clock_timestamp()-interval '1 second' WHERE scope=$1`, a.quota); err != nil {
		t.Fatal(err)
	}
	run, current := acquireLease(t, b, role, 0)
	if err := old.Reserve(stale, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale reservation: %v", err)
	}
	db := &database.DB{Pool: a.pool}
	report := map[string]any{"status": "passed", "completed": true}
	if err := db.SaveLLMEvaluation(stale, role, "passed", report, false, 0, old.Guard); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale commit: %v", err)
	}
	old.Release()
	if err := current.Reserve(run, nil); err != nil {
		t.Fatalf("stale release displaced current lease: %v", err)
	}
	if err := db.SaveLLMEvaluation(run, role, "passed", report, false, 0, current.Guard); err != nil {
		t.Fatal(err)
	}
}

func TestLeaseExpiresWhileCommitWaitsForRoleLock(t *testing.T) {
	a, b := testBackends(t, "")
	role := seedRole(t, a.pool)
	run, lease := acquireLease(t, a, role, 0)
	ctx, cancel := context.WithTimeout(run, 5*time.Second)
	defer cancel()
	lock, err := b.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if _, err := lock.Exec(ctx, `SELECT role FROM llm_system_config WHERE role=$1 FOR UPDATE`, role); err != nil {
		t.Fatal(err)
	}
	// Shorten the actual lease under its own row lock after the first
	// successful check, so the role lock is the only source of delay.
	deadline := make(chan time.Time, 1)
	var checks int
	guard := func(ctx context.Context, tx pgx.Tx) error {
		checks++
		if err := lease.Guard(ctx, tx); err != nil {
			return err
		}
		if checks == 1 {
			var until time.Time
			err := tx.QueryRow(ctx, `UPDATE llm_backend_state SET lease_until=clock_timestamp()+interval '100 milliseconds'
				WHERE scope=$1 RETURNING lease_until`, a.quota).Scan(&until)
			if err != nil {
				return err
			}
			deadline <- until
		}
		return nil
	}
	db := &database.DB{Pool: a.pool}
	done := make(chan error, 1)
	go func() {
		done <- db.SaveLLMEvaluation(ctx, role, "passed", map[string]any{"status": "passed", "completed": true}, false, 0, guard)
	}()
	var until time.Time
	select {
	case until = <-deadline:
	case err := <-done:
		t.Fatalf("save ended before waiting: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for {
		var expiredAndBlocked bool
		err = lock.QueryRow(ctx, `SELECT clock_timestamp()>$1::timestamptz AND EXISTS (
			SELECT FROM pg_locks waiter JOIN pg_locks holder USING (transactionid)
			WHERE holder.pid=pg_backend_pid() AND holder.granted AND NOT waiter.granted
		)`, until).Scan(&expiredAndBlocked)
		if err != nil {
			t.Fatal(err)
		}
		if expiredAndBlocked {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("did not wait on locked role: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrUnavailable) || checks != 2 {
		t.Fatalf("guard calls=%d, save returned %v", checks, err)
	}
	cfg, _, err := db.GetLLMRole(ctx, role)
	if err != nil || cfg.Revision != 0 || cfg.EvalStatus != model.LLMEvalStatusUntested || len(cfg.EvalReport) > 0 {
		t.Fatalf("expired lease changed the role: %+v (%v)", cfg, err)
	}
}

func TestCooldownPropagatesAcrossPoolsAndCannotBeShortened(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, code string
		cooldown   time.Duration
	}{
		{429, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`, "rate_limited", time.Minute},
		{200, `{"error":{"code":"insufficient_quota"}}`, "quota_exhausted", 15 * time.Minute},
	} {
		t.Run(tc.code, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			a, b := testBackends(t, srv.URL)
			role := seedRole(t, a.pool)
			run, lease := acquireLease(t, a, role, 0)
			checkLimit := func(err error, code string, wait time.Duration) {
				t.Helper()
				got, remaining := llmwire.Limit(err)
				if got != code || remaining > wait || remaining < wait-5*time.Second {
					t.Fatalf("limit=(%q,%v), want (%q,%v): %v", got, remaining, code, wait, err)
				}
			}
			client := func(b *Backend) llmwire.ProviderClient {
				c, err := llmwire.NewProviderClient(model.LLMBackendOpenAI, srv.URL, "", srv.Client(), b.Policy(""))
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			req := llmwire.ChatRequest{Model: "probe", Messages: []llmwire.ChatMessage{{Role: "user", Content: "hello"}}}
			_, err := client(b).Complete(run, req)
			if got, _ := llmwire.Limit(err); got != tc.code {
				t.Fatalf("classification %q: %v", got, err)
			}
			stream := client(a).Stream(run, req)
			for stream.Next() {
			}
			checkLimit(stream.Err(), tc.code, tc.cooldown)
			checkLimit(lease.Reserve(run, nil), tc.code, tc.cooldown)
			if posts.Load() != 1 {
				t.Fatalf("unexpected %d requests", posts.Load())
			}
			lease.Release()
			_, unexpected, err := b.Acquire(t.Context(), role, 0, 0)
			if unexpected != nil {
				unexpected.Release()
				t.Fatal("acquired blocked scope")
			}
			checkLimit(err, tc.code, tc.cooldown)
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			a.block(canceled, "quota_exhausted", 48*time.Hour)
			b.block(t.Context(), "rate_limited", time.Second)
			checkLimit(a.check(t.Context()), "quota_exhausted", 24*time.Hour)
			if _, err := a.pool.Exec(t.Context(), `UPDATE llm_backend_state SET blocked_until=clock_timestamp()-interval '1 second' WHERE scope=$1`, a.quota); err != nil {
				t.Fatal(err)
			}
			acquireLease(t, b, role, 0)
		})
	}
}

func TestLLMStatePrivileges(t *testing.T) {
	pool := testdb.Open(t)
	var scoped bool
	if err := pool.QueryRow(t.Context(), `SELECT to_regprocedure('public.skadia_db_role(text,text)') IS NOT NULL`).Scan(&scoped); err != nil {
		t.Fatal(err)
	}
	roles := []string{"skadia_readonly", "skadia_sql_agent", "skadia_tiles"}
	if scoped {
		for i, base := range roles {
			if err := pool.QueryRow(t.Context(), `SELECT public.skadia_db_role($1)::text`, base).Scan(&roles[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, table := range []string{"public.llm_backend_state", "public.llm_parameter_rules"} {
		for _, priv := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
			var allowed bool
			if err := pool.QueryRow(t.Context(), `SELECT has_table_privilege(current_user,$1::text,$2::text)`, table, priv).Scan(&allowed); err != nil || !allowed {
				t.Fatalf("API pool lacks %s on %s: %v", priv, table, err)
			}
			for _, role := range roles {
				if err := pool.QueryRow(t.Context(), `SELECT has_table_privilege($1::name,$2::text,$3::text)`, role, table, priv).Scan(&allowed); err != nil || allowed {
					t.Errorf("expected no %s on %s for %s: allowed=%v err=%v", priv, table, role, allowed, err)
				}
			}
		}
	}
}

func TestCooldownRefinesQuotaWithoutShorteningOrDowngrading(t *testing.T) {
	a, b := testBackends(t, "")
	ctx := t.Context()
	a.block(ctx, "rate_limited", time.Minute)
	b.block(ctx, "quota_exhausted", time.Second)
	if code, wait := llmwire.Limit(a.check(ctx)); code != "quota_exhausted" || wait < 55*time.Second {
		t.Fatalf("quota classification lost or shortened: %s %v", code, wait)
	}
	a.block(ctx, "rate_limited", 2*time.Minute)
	if code, wait := llmwire.Limit(b.check(ctx)); code != "quota_exhausted" || wait < 115*time.Second {
		t.Fatalf("late rate limit lost quota or extension: %s %v", code, wait)
	}
}

func TestLeaseRenewalLossCancelsProvider(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the lease renewal interval")
	}
	a, b := testBackends(t, "")
	role := seedRole(t, a.pool)
	run, lease := acquireLease(t, a, role, 0)
	if err := lease.Reserve(run, nil); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(run, 22*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
		if err == nil {
			var resp *http.Response
			resp, err = srv.Client().Do(req)
			if resp != nil {
				resp.Body.Close()
			}
		}
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("request exited early: %v", err)
	}
	if _, err := b.pool.Exec(ctx, `UPDATE llm_backend_state SET owner=$2 WHERE scope=$1`, a.quota, uuid.New()); err != nil {
		t.Fatal(err)
	}
	// The HTTP transport can propagate the cancellation cause itself.
	if err := <-done; ctx.Err() != context.Canceled || !errors.Is(context.Cause(run), ErrUnavailable) ||
		(!errors.Is(err, ErrUnavailable) && !errors.Is(err, context.Canceled)) {
		t.Fatalf("request error %v, lease cause %v", err, context.Cause(run))
	}
}

func TestSharedStateBound(t *testing.T) {
	fixture, _ := testBackends(t, "")
	role := seedRole(t, fixture.pool)
	b := *fixture
	b.pool, _ = strict.Open(t)
	ctx := dbaccount.As(t.Context(), uuid.NewString())
	b.learn(ctx, []llmwire.Rule{{Name: "max_tokens"}})
	if len(b.load(ctx, nil)) != 1 {
		t.Fatal("missing learned rule")
	}
	run, lease, err := b.Acquire(ctx, role, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := lease.Reserve(run, nil); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(run, b.pool, func(tx pgx.Tx) error {
		if err := lease.Guard(run, tx); err != nil {
			return err
		}
		var allowed bool
		if err := tx.QueryRow(run, "SELECT has_table_privilege('llm_backend_state','SELECT')").Scan(&allowed); err != nil {
			return err
		}
		if allowed {
			return errors.New("lease guard retained shared privileges")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b.block(ctx, "rate_limited", time.Minute)
	if code, _ := llmwire.Limit(b.check(ctx)); code != "rate_limited" {
		t.Fatal("missing backend limit")
	}
}
