package agent

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestConfirmationManagerRegisterResolve(t *testing.T) {
	ctx := t.Context()
	manager := NewConfirmationManager(time.Minute)
	defer manager.Close()

	ch, err := manager.Register(ctx, &PendingConfirm{
		SessionID:  "session-1",
		ToolCallID: "call-1",
		Tool:       "update_activity_title",
		Args:       json.RawMessage(`{"title":"x"}`),
		Summary:    "Titel ändern",
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !manager.Resolve(t.Context(), "session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	resp := <-ch
	if !resp.Confirmed || resp.Source != "user" {
		t.Fatalf("unexpected response: %#v", resp)
	}
	if manager.Resolve(t.Context(), "session-1", "call-1", ConfirmResponse{Confirmed: false, Source: "user"}) {
		t.Fatal("second Resolve returned true")
	}
}

func TestConfirmationManagerDuplicateRegister(t *testing.T) {
	ctx := t.Context()
	manager := NewConfirmationManager(time.Minute)
	defer manager.Close()
	p := &PendingConfirm{SessionID: "session-1", ToolCallID: "call-1"}
	if _, err := manager.Register(ctx, p); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if _, err := manager.Register(ctx, &PendingConfirm{SessionID: "session-1", ToolCallID: "call-1"}); err == nil {
		t.Fatal("duplicate Register returned nil error")
	}
}

func TestConfirmationManagerTimeout(t *testing.T) {
	ctx := t.Context()
	manager := NewConfirmationManager(20 * time.Millisecond)
	defer manager.Close()
	ch, err := manager.Register(ctx, &PendingConfirm{SessionID: "session-1", ToolCallID: "call-1"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	select {
	case resp := <-ch:
		if resp.Confirmed || resp.Source != "timeout" {
			t.Fatalf("unexpected timeout response: %#v", resp)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("timed out waiting for confirmation timeout")
	}
}

func TestConfirmationManagerConsumeResolvedAction(t *testing.T) {
	ctx := t.Context()
	manager := NewConfirmationManager(time.Minute)
	defer manager.Close()
	ch, err := manager.Register(ctx, &PendingConfirm{
		ActionID:   "audit:1",
		SessionID:  "session-1",
		ToolCallID: "call-1",
		Args:       json.RawMessage(`{"id":"original"}`),
		Metadata:   json.RawMessage(`{"caller":{"transport":"internal_chat"}}`),
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !manager.Resolve(t.Context(), "session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	<-ch
	resp, args, lookupErr := manager.ConsumeConfirmedAction(ctx, "audit:1")
	if lookupErr != nil || !resp.Confirmed || string(args) != `{"id":"original"}` {
		t.Fatalf("ConsumeConfirmedAction = %#v %s %v, want confirmed original args", resp, args, lookupErr)
	}
	if r, _, lookupErr := manager.ConsumeConfirmedAction(ctx, "audit:1"); lookupErr != nil || r.Confirmed {
		t.Fatal("second ConsumeConfirmedAction returned true")
	}
}

func TestConfirmationManagerPrunesExpiredResolvedActions(t *testing.T) {
	ctx := t.Context()
	manager := NewConfirmationManager(20 * time.Millisecond)
	defer manager.Close()
	if _, err := manager.Register(ctx, &PendingConfirm{
		ActionID:   "audit:1",
		SessionID:  "session-1",
		ToolCallID: "call-1",
		ExpiresAt:  time.Now().Add(20 * time.Millisecond),
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !manager.Resolve(t.Context(), "session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	time.Sleep(80 * time.Millisecond)
	if _, ok := manager.ResolvedAction(ctx, "audit:1"); ok {
		t.Fatal("ResolvedAction returned expired confirmation")
	}
}

func TestConfirmationManagerSurvivesFirstRequestCancel(t *testing.T) {
	manager := NewConfirmationManager(20 * time.Millisecond)
	defer manager.Close()

	req1Ctx, cancelReq1 := context.WithCancel(context.Background())
	ch1, err := manager.Register(req1Ctx, &PendingConfirm{SessionID: "session-1", ToolCallID: "call-1"})
	if err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if !manager.Resolve(t.Context(), "session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve first returned false")
	}
	<-ch1
	cancelReq1()

	req2Ctx := t.Context()
	ch2, err := manager.Register(req2Ctx, &PendingConfirm{SessionID: "session-2", ToolCallID: "call-2"})
	if err != nil {
		t.Fatalf("second Register: %v", err)
	}
	select {
	case resp := <-ch2:
		if resp.Confirmed || resp.Source != "timeout" {
			t.Fatalf("unexpected second timeout response: %#v", resp)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("timed out waiting for second confirmation timeout after first request context canceled")
	}
}

func TestConfirmationManagerRunGCAndRegisterNoDeadlock(t *testing.T) {
	manager := NewConfirmationManager(20 * time.Millisecond)
	appCtx, cancelApp := context.WithCancel(context.Background())
	doneGC := make(chan struct{})
	go func() {
		defer close(doneGC)
		manager.RunGC(appCtx)
	}()
	// Give RunGC a moment to enter gcLoop before Register is called.
	time.Sleep(5 * time.Millisecond)

	regDone := make(chan (<-chan ConfirmResponse), 1)
	go func() {
		ch, err := manager.Register(context.Background(), &PendingConfirm{SessionID: "session-gc", ToolCallID: "call-gc"})
		if err != nil {
			t.Errorf("Register: %v", err)
			return
		}
		regDone <- ch
	}()

	var ch <-chan ConfirmResponse
	select {
	case ch = <-regDone:
	case <-time.After(200 * time.Millisecond):
		cancelApp()
		t.Fatal("Register deadlocked while RunGC was active")
	}

	select {
	case resp := <-ch:
		if resp.Confirmed || resp.Source != "timeout" {
			t.Fatalf("unexpected timeout response: %#v", resp)
		}
	case <-time.After(300 * time.Millisecond):
		cancelApp()
		t.Fatal("timed out waiting for confirmation expiry under RunGC")
	}

	cancelApp()
	select {
	case <-doneGC:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("RunGC did not exit after app context cancel")
	}
}

func confirmTestPGPool(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	// Reserve room for two listeners, their polling queries, the row lock,
	// two competing transactions and the lock observer even on small runners.
	pool := testdb.SmallPool(t, 1, "")
	ctx := context.Background()

	userID := uuid.NewString()
	username := "confirm-" + userID[:8]
	email := username + "@example.test"
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash)
		VALUES ($1::uuid, $2, $3, 'hash')
	`, userID, username, email); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1::uuid`, userID)
	})
	base, _ := strict.Open(t)
	cfg := base.Config()
	cfg.MaxConns = 8
	program, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.Close)
	return program, userID
}

func TestConfirmationManagerPGCrossReplicaNotifyAndUserCheck(t *testing.T) {
	pool, userID := confirmTestPGPool(t)
	otherUserID := uuid.NewString()
	sessionID := uuid.NewString()
	ctx := dbaccount.As(t.Context(), userID)

	podA := NewConfirmationManagerWithPool(pool, time.Minute)
	podB := NewConfirmationManagerWithPool(pool, time.Minute)
	defer podA.Close()
	defer podB.Close()

	// Start Pod A loops so LISTEN is subscribed before Register/Resolve.
	appCtx, cancelApp := context.WithCancel(ctx)
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		podA.RunGC(appCtx)
	}()
	// Wait deterministically until LISTEN connection is active on the pool.
	waitUntil := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitUntil) {
		if pool.Stat().AcquiredConns() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	ch, err := podA.Register(ctx, &PendingConfirm{
		UserID:     userID,
		ActionID:   "act-pg-" + uuid.NewString(),
		SessionID:  sessionID,
		ToolCallID: "call-1",
		Kind:       ConfirmKindExternalRead,
		Tool:       "query_weather_at_point_time",
		Args:       json.RawMessage(`{"lat":47.1,"secret":"keep-me-private"}`),
		Summary:    "Fetch live weather",
		Metadata:   json.RawMessage(`{"purpose":"live_weather"}`),
	})
	if err != nil {
		t.Fatalf("podA.Register: %v", err)
	}

	// Wrong user must not be able to resolve.
	if podB.ResolveForUser(ctx, otherUserID, sessionID, "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("ResolveForUser succeeded for wrong user")
	}

	start := time.Now()
	if !podB.ResolveForUser(ctx, userID, sessionID, "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("podB.ResolveForUser returned false")
	}

	select {
	case resp := <-ch:
		if !resp.Confirmed || resp.Source != "user" {
			t.Fatalf("unexpected response on podA: %+v", resp)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("cross-replica delivery took %v, expected < 500ms via LISTEN/NOTIFY", elapsed)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for cross-replica NOTIFY on podA")
	}

	cancelApp()
	select {
	case <-doneA:
	case <-time.After(2 * time.Second):
		t.Fatal("podA.RunGC did not exit cleanly")
	}
	podA.Close()
	if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
		t.Fatalf("expected 0 acquired conns after Close()/UNLISTEN, got %d", acquired)
	}
}

func TestConfirmationManagerPGActionLifecycleAndScrubbing(t *testing.T) {
	pool, userID := confirmTestPGPool(t)
	ctx := dbaccount.As(t.Context(), userID)

	podA := NewConfirmationManagerWithPool(pool, time.Minute)
	podB := NewConfirmationManagerWithPool(pool, time.Minute)
	defer podA.Close()
	defer podB.Close()

	// 1. Register on podA, attach waiter via PendingActionResponse on podB, resolve on podA.
	sessionID := uuid.NewString()
	actionID := "act-consume-" + uuid.NewString()
	if _, err := podA.Register(ctx, &PendingConfirm{
		UserID:     userID,
		ActionID:   actionID,
		SessionID:  sessionID,
		ToolCallID: "call-consume",
		Tool:       "update_activity",
		Args:       json.RawMessage(`{"id":"a1","title":"New"}`),
		Metadata:   json.RawMessage(`{"caller":{"transport":"internal_chat"}}`),
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if r, lookupErr := podB.PendingAction(dbaccount.As(t.Context(), uuid.NewString()), actionID); lookupErr != nil || r != nil {
		t.Fatal("pending action visible to another account")
	}

	waitChB, lookupErr := podB.PendingActionResponse(ctx, actionID)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	if waitChB == nil {
		t.Fatal("podB.PendingActionResponse returned no channel")
	}
	time.Sleep(50 * time.Millisecond)

	if !podA.ResolveForUser(ctx, userID, sessionID, "call-consume", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("podA.ResolveForUser returned false")
	}
	select {
	case resp := <-waitChB:
		if !resp.Confirmed {
			t.Fatalf("waitChB resp = %+v, want confirmed", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting on podB.PendingActionResponse")
	}

	// Consume on podB returns original args and scrubs DB args to {}.
	resp, args, lookupErr := podB.ConsumeConfirmedAction(ctx, actionID)
	if lookupErr != nil || !resp.Confirmed || string(args) != `{"id": "a1", "title": "New"}` && string(args) != `{"id":"a1","title":"New"}` {
		t.Fatalf("ConsumeConfirmedAction = (%+v, %s, %v)", resp, args, lookupErr)
	}
	if r, _, lookupErr := podA.ConsumeConfirmedAction(ctx, actionID); lookupErr != nil || r.Confirmed {
		t.Fatal("second ConsumeConfirmedAction must return false")
	}
	var scrubbedArgs string
	if err := pool.QueryRow(ctx, `SELECT args::text FROM agent_confirmations WHERE action_id = $1`, actionID).Scan(&scrubbedArgs); err != nil {
		t.Fatalf("query scrubbed args: %v", err)
	}
	if scrubbedArgs != "{}" {
		t.Fatalf("expected scrubbed args '{}', got %q", scrubbedArgs)
	}

	// 2. CancelAction on an already-confirmed row cancels it and scrubs args.
	cancelActionID := "act-cancel-" + uuid.NewString()
	cancelSess := uuid.NewString()
	if _, err := podA.Register(ctx, &PendingConfirm{
		UserID:     userID,
		ActionID:   cancelActionID,
		SessionID:  cancelSess,
		ToolCallID: "call-cancel",
		Tool:       "update_activity",
		Args:       json.RawMessage(`{"sensitive":"val"}`),
	}); err != nil {
		t.Fatalf("Register cancel action: %v", err)
	}
	if !podA.ResolveForUser(ctx, userID, cancelSess, "call-cancel", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve cancel action returned false")
	}
	aborted, cancel := context.WithCancel(ctx)
	cancel()
	if !podB.CancelAction(aborted, cancelActionID) {
		t.Fatal("podB.CancelAction on confirmed row returned false")
	}
	if r, _, lookupErr := podA.ConsumeConfirmedAction(ctx, cancelActionID); lookupErr != nil || r.Confirmed {
		t.Fatal("confirmed action remained consumable after CancelAction")
	}
	if err := pool.QueryRow(ctx, `SELECT args::text FROM agent_confirmations WHERE action_id = $1`, cancelActionID).Scan(&scrubbedArgs); err != nil {
		t.Fatalf("query cancelled scrubbed args: %v", err)
	}
	if scrubbedArgs != "{}" {
		t.Fatalf("expected scrubbed args '{}' after CancelAction, got %q", scrubbedArgs)
	}

	// 3. Dedicated PG expiry transitions status='timeout', scrubs args, and wakes waiter.
	expMgr := NewConfirmationManagerWithPool(pool, 60*time.Millisecond)
	defer expMgr.Close()
	expSess := uuid.NewString()
	chExp, err := expMgr.Register(ctx, &PendingConfirm{
		UserID:     userID,
		SessionID:  expSess,
		ToolCallID: "call-exp",
		Tool:       "update_activity",
		Args:       json.RawMessage(`{"secret":"expire-me"}`),
		ExpiresAt:  time.Now().Add(60 * time.Millisecond),
	})
	if err != nil {
		t.Fatalf("Register expiring: %v", err)
	}
	select {
	case resp := <-chExp:
		if resp.Confirmed || resp.Source != "timeout" {
			t.Fatalf("unexpected expiry response: %+v", resp)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed out waiting for PG expiry notification")
	}
	if err := pool.QueryRow(ctx, `SELECT args::text FROM agent_confirmations WHERE session_id = $1::uuid AND tool_call_id = 'call-exp'`, expSess).Scan(&scrubbedArgs); err != nil {
		t.Fatalf("query expired scrubbed args: %v", err)
	}
	if scrubbedArgs != "{}" {
		t.Fatalf("expected scrubbed args '{}' after timeout, got %q", scrubbedArgs)
	}
}

func TestConfirmationManagerPGConsumedPreservesStatusReusedIDAndExpiryRace(t *testing.T) {
	pool, userID := confirmTestPGPool(t)
	ctx := dbaccount.As(t.Context(), userID)

	podA := NewConfirmationManagerWithPool(pool, time.Minute)
	podB := NewConfirmationManagerWithPool(pool, time.Minute)
	defer podA.Close()
	defer podB.Close()

	// 1. M3: Pod A confirms AND consumes action via consumed_at; Pod B syncing
	// from DB must still observe Confirmed:true (never misread consumed as declined).
	sess := uuid.NewString()
	actID := "act-m3-" + uuid.NewString()
	if _, err := podA.Register(ctx, &PendingConfirm{
		UserID:     userID,
		ActionID:   actID,
		SessionID:  sess,
		ToolCallID: "call-m3",
		Tool:       "update_activity",
		Args:       json.RawMessage(`{"id":"a1"}`),
	}); err != nil {
		t.Fatalf("Register m3: %v", err)
	}
	waitChB, lookupErr := podB.PendingActionResponse(ctx, actID)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	if waitChB == nil {
		t.Fatal("podB.PendingActionResponse returned no channel")
	}
	if !podA.ResolveForUser(ctx, userID, sess, "call-m3", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("podA.ResolveForUser returned false")
	}
	if resp, _, lookupErr := podA.ConsumeConfirmedAction(ctx, actID); lookupErr != nil || !resp.Confirmed {
		t.Fatalf("podA.ConsumeConfirmedAction = (%+v, %v), want confirmed", resp, lookupErr)
	}
	// Force sync on Pod B after consumption.
	podB.syncOneFromDB(ctx, sess, "call-m3")
	select {
	case resp := <-waitChB:
		if !resp.Confirmed {
			t.Fatalf("podB received Confirmed=false after podA consumed confirmed action: %+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("podB waiter did not receive response")
	}

	// 2. M4: Reusing the same (session_id, tool_call_id) after resolution succeeds.
	chReuse, err := podA.Register(ctx, &PendingConfirm{
		UserID:     userID,
		SessionID:  sess,
		ToolCallID: "call-m3",
		Kind:       ConfirmKindExternalRead,
		Tool:       "query_weather_at_point_time",
		Args:       json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("Register reused tool_call_id failed: %v", err)
	}
	if !podB.ResolveForUser(ctx, userID, sess, "call-m3", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("ResolveForUser on reused tool_call_id returned false")
	}
	if !podA.MarkConsumed(ctx, sess, "call-m3") {
		t.Fatal("MarkConsumed returned false for confirmed external_read")
	}
	select {
	case resp := <-chReuse:
		if !resp.Confirmed {
			t.Fatalf("reused confirmation resp = %+v, want confirmed", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("reused confirmation did not wake waiter")
	}

	// 3. Concurrent resolveExpired vs ResolveForUser must converge consistently without split-brain.
	raceSess := uuid.NewString()
	chRace, err := podA.Register(ctx, &PendingConfirm{
		UserID:     userID,
		SessionID:  raceSess,
		ToolCallID: "call-race",
		Tool:       "update_activity",
		Args:       json.RawMessage(`{"k":"v"}`),
		ExpiresAt:  time.Now().Add(40 * time.Millisecond),
	})
	if err != nil {
		t.Fatalf("Register race: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var resolvedByUser bool
	go func() {
		defer wg.Done()
		time.Sleep(35 * time.Millisecond)
		resolvedByUser = podB.ResolveForUser(ctx, userID, raceSess, "call-race", ConfirmResponse{Confirmed: true, Source: "user"})
	}()
	go func() {
		defer wg.Done()
		time.Sleep(45 * time.Millisecond)
		podA.resolveExpired(dbaccount.System(t.Context(), dbaccount.Jobs), time.Now().Add(time.Second))
	}()
	wg.Wait()

	var dbStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM agent_confirmations WHERE session_id = $1::uuid AND tool_call_id = 'call-race'`, raceSess).Scan(&dbStatus); err != nil {
		t.Fatalf("query race status: %v", err)
	}
	select {
	case resp := <-chRace:
		if resolvedByUser && (!resp.Confirmed || dbStatus != "confirmed") {
			t.Fatalf("split-brain: user resolved=true, waiter=%+v, dbStatus=%q", resp, dbStatus)
		}
		if !resolvedByUser && (resp.Confirmed || dbStatus != "timeout") {
			t.Fatalf("split-brain: user resolved=false, waiter=%+v, dbStatus=%q", resp, dbStatus)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for race confirmation result")
	}
}

type subscriptionTrace struct {
	ready     chan uint32
	reconnect chan struct{}
	release   chan struct{}
	first     bool
}

type listeningKey struct{}

func (s *subscriptionTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if q.SQL != "LISTEN "+confirmNotifyChannel {
		return ctx
	}
	// The single listener reconnects after its first connection was lost.
	if s.first {
		select {
		case s.reconnect <- struct{}{}:
		default:
		}
		select {
		case <-s.release:
		case <-ctx.Done():
		}
	}
	s.first = true
	return context.WithValue(ctx, listeningKey{}, true)
}

func (s *subscriptionTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, q pgx.TraceQueryEndData) {
	if ctx.Value(listeningKey{}) == true && q.Err == nil {
		rows, err := conn.PgConn().Exec(ctx, "SELECT current_user").ReadAll()
		if err != nil || len(rows) != 1 || len(rows[0].Rows) != 1 || string(rows[0].Rows[0][0]) != dbrole.ForDatabase("sk_task_jobs", conn.Config().Database) {
			return
		}
		select {
		case s.ready <- conn.PgConn().PID():
		default:
		}
	}
}

func TestConfirmationManagerReconnect(t *testing.T) {
	trace := &subscriptionTrace{ready: make(chan uint32, 2), reconnect: make(chan struct{}, 1), release: make(chan struct{})}
	pool, _ := strict.Open(t, trace)
	control := testdb.SmallPool(t, 1, "")
	pod := NewConfirmationManagerWithPool(pool, time.Minute)
	pod.pollInterval = time.Minute
	defer pod.Close()
	release := sync.OnceFunc(func() { close(trace.release) })
	defer release()
	remotePool, a := confirmTestPGPool(t)
	_, b := confirmTestPGPool(t)
	remote := NewConfirmationManagerWithPool(remotePool, time.Minute)
	defer remote.Close()
	next := func() uint32 {
		select {
		case pid := <-trace.ready:
			return pid
		case <-time.After(5 * time.Second):
			t.Fatal("listener did not subscribe")
			return 0
		}
	}
	type registration struct {
		user, session string
		result        <-chan ConfirmResponse
	}
	var pending []registration
	for _, user := range []string{a, b} {
		session := uuid.NewString()
		ch, err := pod.Register(dbaccount.As(t.Context(), user), &PendingConfirm{UserID: user, SessionID: session, ToolCallID: "reconnect", Tool: "update_activity", Args: json.RawMessage("{}")})
		if err != nil {
			t.Fatal(err)
		}
		pending = append(pending, registration{user, session, ch})
	}
	first := next()
	var stopped bool
	if err := control.QueryRow(t.Context(), `SELECT pg_terminate_backend(pid)
		FROM pg_stat_activity WHERE datname=current_database() AND pid=$1`, first).Scan(&stopped); err != nil || !stopped {
		t.Fatalf("stop test listener: %v, %v", stopped, err)
	}
	select {
	case <-trace.reconnect:
	case <-time.After(5 * time.Second):
		t.Fatal("missing reconnect")
	}
	for i, r := range pending {
		if !remote.ResolveForUser(dbaccount.As(t.Context(), r.user), r.user, r.session, "reconnect", ConfirmResponse{Confirmed: true, Source: "user"}) {
			t.Fatal("resolve")
		}
		if i == 0 {
			release()
			if next() == first {
				t.Fatal("expected a fresh listener connection")
			}
		}
		select {
		case response := <-r.result:
			pod.syncPendingFromDB(dbaccount.System(t.Context(), dbaccount.Jobs))
			select {
			case <-r.result:
				t.Fatal("duplicate response")
			default:
			}
			if !response.Confirmed {
				t.Fatal("wrong response")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing delivery")
		}
	}
}

func TestOperationCleanup(t *testing.T) {
	pool, user := confirmTestPGPool(t)
	setup := testdb.Open(t)
	ctx := t.Context()
	_, err := setup.Exec(ctx, `WITH access AS (
 INSERT INTO agent_accesses(user_id,kind,name,read_scopes) VALUES ($1,'external','Sample','[]') RETURNING id
 ), slots AS (
 INSERT INTO agent_audit_log(user_id,session_id,tool_call_id,tool_name,args,result_status)
 SELECT $1,id,n::text,'sample','{}','pending' FROM access CROSS JOIN generate_series(-3,1,2) n
 RETURNING id,session_id,tool_call_id
 )
 INSERT INTO agent_operations(audit_id,user_id,access_id,access_name,request_id,fingerprint,read_scopes,needs_approval,summary,expires_at,request,preview,preview_hash)
 SELECT id,$1,session_id,'Sample',tool_call_id,'hash','{}',true,'Example',now()+tool_call_id::int*interval '1 day','request','{}','hash' FROM slots`, user)
	if err != nil {
		t.Fatal(err)
	}
	manager := &ConfirmationManager{pool: pool}
	// A concurrent removal may already have locked one expired row.
	tx, err := setup.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "SELECT audit_id FROM agent_operations WHERE user_id=$1 AND request_id='-3' FOR UPDATE", user); err != nil {
		t.Fatal(err)
	}
	manager.sweepOperations(ctx)
	var ok bool
	err = setup.QueryRow(ctx, `SELECT bool_and(has_request=(request_id<>'-1')) FROM agent_operations WHERE user_id=$1`, user).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("expected only the unlocked expired request to be cleared", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	manager.sweepOperations(ctx)
	err = setup.QueryRow(ctx, `SELECT count(*)=3 AND bool_and(has_request=(expires_at>now()) AND (preview IS NULL)=(expires_at<now()) AND a.result_status='pending')
 FROM agent_operations o JOIN agent_audit_log a ON a.id=o.audit_id WHERE o.user_id=$1`, user).Scan(&ok)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	cleanup := dbaccount.System(ctx, dbaccount.Cleanup)
	err = pool.QueryRow(cleanup, `SELECT bool_or(has_column_privilege(current_user,'agent_operations',col,'SELECT'))
 FROM unnest(ARRAY['request','preview','preview_hash']) col`).Scan(&ok)
	if err != nil || ok {
		t.Error("cleanup access to pending data", ok, err)
	}
}
