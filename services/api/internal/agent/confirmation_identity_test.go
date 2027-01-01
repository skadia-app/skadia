package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func chatManagers(t *testing.T, shared bool) (*ConfirmationManager, *ConfirmationManager, string, string) {
	t.Helper()
	if !shared {
		a := NewConfirmationManager(time.Minute)
		t.Cleanup(a.Close)
		return a, a, uuid.NewString(), uuid.NewString()
	}
	pool, user := confirmTestPGPool(t)
	session, err := (&database.DB{Pool: pool}).CreateSession(dbaccount.As(t.Context(), user), user)
	if err != nil {
		t.Fatal(err)
	}
	a, b := NewConfirmationManagerWithPool(pool, time.Minute), NewConfirmationManagerWithPool(pool, time.Minute)
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	return a, b, user, session.ID
}

func TestChatRegistrationIdentity(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "replicas"}[shared], func(t *testing.T) {
			a, b, user, session := chatManagers(t, shared)
			ctx := dbaccount.As(t.Context(), user)
			const call = "same|call"
			var prior *ChatRegistration
			for i, kind := range []ConfirmKind{ConfirmKindExternalRead, ConfirmKindWriteTool, ConfirmKindExternalRead, ConfirmKindExternalRead, ConfirmKindWriteTool} {
				p := PendingConfirm{UserID: strings.ToUpper(user), SessionID: strings.ToUpper(session), ToolCallID: call, Kind: kind, Tool: "example", Args: json.RawMessage(`{"name":"prepared"}`), Summary: "purpose", Metadata: json.RawMessage(`{"caller":{"transport":"internal_chat"}}`)}
				if kind == ConfirmKindWriteTool {
					p.ActionID = uuid.NewString()
				}
				if i == 3 {
					p.Tool = "second"
				}
				owner, err := a.RegisterChat(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := uuid.Parse(owner.ID()); err != nil {
					t.Fatal(err)
				}
				if _, err := b.RegisterChat(ctx, p); err == nil {
					t.Fatal("second registration took over")
				}
				if r, lookupErr := b.PendingActionResponse(ctx, p.ActionID); lookupErr != nil || r != nil {
					t.Fatal("second owner")
				}
				if prior != nil {
					for _, yes := range []bool{true, false} {
						if b.ResolveChat(ctx, user, session, ChatAnswer{call, prior.ID(), yes}) {
							t.Fatal("late answer for A was delivered to B")
						}
					}
					if _, ok := prior.Cancel(ctx); ok {
						t.Fatal("late cancellation")
					}
					if _, _, ok := prior.Consume(ctx); ok {
						t.Fatal("late consumption")
					}
					a.deliver(&confirmationRow{PendingConfirm: *prior.p, status: "declined"})
					a.syncBatchFromDB(ctx, []*PendingConfirm{prior.p})
				}
				answer := ChatAnswer{call, owner.ID(), true}
				if b.ResolveChat(ctx, uuid.NewString(), session, answer) || b.ResolveForUser(ctx, user, session, call, ConfirmResponse{Confirmed: true}) {
					t.Fatal("wrong owner or transport")
				}
				if !owner.Pending(ctx) || !b.ResolveChat(ctx, user, session, answer) || b.ResolveChat(ctx, user, session, answer) {
					t.Fatal("expected exactly one decision")
				}
				if _, err := a.RegisterChat(ctx, p); err == nil {
					t.Fatal("unconsumed approval was replaced")
				}
				select {
				case resp := <-owner.Response():
					if !resp.Confirmed || !strings.Contains(string(resp.Metadata), "internal_chat") {
						t.Fatalf("bad response: %+v", resp)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("missing response")
				}
				if r, _, lookupErr := b.ConsumeConfirmedAction(ctx, p.ActionID); lookupErr != nil || r.Confirmed {
					t.Fatal("non-owner consumed")
				}
				_, args, ok := owner.Consume(ctx)
				if !ok || kind == ConfirmKindExternalRead && string(args) != "{}" || kind == ConfirmKindWriteTool && !strings.Contains(string(args), "prepared") {
					t.Fatalf("consumed=%t args=%s", ok, args)
				}
				prior = owner
			}
		})
	}
}

func TestChatRegistrationRaces(t *testing.T) {
	for _, shared := range []bool{false, true} {
		a, b, user, session := chatManagers(t, shared)
		ctx := dbaccount.As(t.Context(), user)
		for range 5 {
			p := PendingConfirm{UserID: user, SessionID: session, ToolCallID: "race", Tool: "tool", ActionID: uuid.NewString()}
			r, err := a.RegisterChat(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			answers := make(chan bool, 3)
			go func() { answers <- r.AutoConfirm(ctx, ConfirmSourceAutoSingle) }()
			for _, yes := range []bool{true, false} {
				go func() { answers <- b.ResolveChat(ctx, user, session, ChatAnswer{"race", r.ID(), yes}) }()
			}
			wins := 0
			for range 3 {
				if <-answers {
					wins++
				}
			}
			if wins != 1 {
				t.Fatalf("%d winners", wins)
			}
			a.syncPendingFromDB(ctx)
			if resp := <-r.Response(); resp.Confirmed {
				go func() { _, ok := r.Cancel(ctx); answers <- ok }()
				go func() { _, _, ok := r.Consume(ctx); answers <- ok }()
				first := <-answers
				second := <-answers
				if first == second {
					t.Fatal("expected either cancellation or consumption")
				}
			}
		}
	}
}

func TestChatRegistrationCancelAfterTimeoutOrConsumption(t *testing.T) {
	m, _, user, session := chatManagers(t, false)
	ctx := dbaccount.As(t.Context(), user)
	p := PendingConfirm{UserID: user, SessionID: session, ToolCallID: "late", Tool: "tool", ActionID: uuid.NewString()}
	first, err := m.RegisterChat(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	m.resolveExpired(ctx, first.ExpiresAt())
	if resp, ok := first.Cancel(ctx); ok || resp.Source != ConfirmSourceTimeout || resp.Confirmed {
		t.Fatalf("lost recorded timeout: %+v cancelled=%t", resp, ok)
	}
	p.ActionID = uuid.NewString()
	next, err := m.RegisterChat(ctx, p)
	if err != nil || !next.AutoConfirm(ctx, ConfirmSourceAutoSingle) {
		t.Fatalf("second decision: %v", err)
	}
	if _, _, ok := next.Consume(ctx); !ok {
		t.Fatal("consumption failed")
	}
	if resp, ok := next.Cancel(ctx); ok || resp.Source != "" || resp.Confirmed {
		t.Fatalf("reinterpreted consumption: %+v cancelled=%t", resp, ok)
	}
}

func TestChatRegistrationCancelAndDelete(t *testing.T) {
	for _, shared := range []bool{false, true} {
		a, b, user, sid := chatManagers(t, shared)
		ctx := dbaccount.As(t.Context(), user)
		p := PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "cancel", Tool: "tool", ActionID: uuid.NewString(), Args: json.RawMessage(`{"name":"x"}`)}
		r, err := a.RegisterChat(ctx, p)
		if err != nil || !r.AutoConfirm(ctx, ConfirmSourceAutoSession) {
			t.Fatalf("automatic decision: %v", err)
		}
		before := a.action(ctx, p.ActionID)
		if resp, ok := r.Cancel(ctx); !ok || !resp.Confirmed {
			t.Fatal("lost prior decision")
		}
		after := a.action(ctx, p.ActionID)
		var meta struct {
			Confirmed bool `json:"confirmed"`
		}
		if after == nil || after.status != "cancelled" || after.source != ConfirmSourceAutoSession || !after.resolvedAt.Equal(*before.resolvedAt) || string(after.Args) != "{}" || json.Unmarshal(after.Metadata, &meta) != nil || !meta.Confirmed {
			t.Fatalf("cancelled row: %+v", after)
		}
		if _, _, ok := r.Consume(ctx); ok {
			t.Fatal("consumed after cancellation")
		}
		p.ActionID = uuid.NewString()
		r, err = a.RegisterChat(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		pending, err := a.RegisterChat(ctx, PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "read", Kind: ConfirmKindExternalRead, Tool: "read"})
		if err != nil || !r.AutoConfirm(ctx, ConfirmSourceAutoSingle) {
			t.Fatal(err)
		}
		if err := b.DeleteSession(user, sid, func() error {
			if !shared {
				return nil
			}
			return (&database.DB{Pool: b.pool}).DeleteSession(ctx, sid, user)
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := r.Consume(ctx); ok {
			t.Fatal("consumed after deletion")
		}
		if a.ResolveChat(ctx, user, sid, ChatAnswer{"read", pending.ID(), true}) {
			t.Fatal("answered after deletion")
		}
		if _, err := a.RegisterChat(ctx, p); err == nil {
			t.Fatal("registered after deletion")
		}
		if resp := pending.FinalCheck(ctx); resp.Source != "unknown" {
			t.Fatal(resp)
		}
	}
}

func TestChatRegistrationDeadlineAfterLock(t *testing.T) {
	a, b, user, sid := chatManagers(t, true)
	ctx := dbaccount.As(t.Context(), user)
	a.ttl = 350 * time.Millisecond
	for _, approved := range []bool{false, true} {
		r, err := a.RegisterChat(ctx, PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "lock", Kind: ConfirmKindExternalRead, Tool: "read"})
		if err != nil {
			t.Fatal(err)
		}
		answer := ChatAnswer{"lock", r.ID(), true}
		if approved && !b.ResolveChat(ctx, user, sid, answer) {
			t.Fatal("answer failed")
		}
		tx, err := a.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SELECT 1 FROM agent_confirmations WHERE session_id=$1 FOR UPDATE`, sid); err != nil {
			t.Fatal(err)
		}
		done := make(chan bool, 1)
		go func() {
			if approved {
				_, _, ok := r.Consume(ctx)
				done <- ok
			} else {
				done <- b.ResolveChat(ctx, user, sid, answer)
			}
		}()
		if _, err := tx.Exec(ctx, "SELECT pg_sleep(greatest(0,extract(epoch from ($1::timestamptz-clock_timestamp())))+0.02)", r.ExpiresAt()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if <-done {
			t.Fatal("accepted after waiting past expiry")
		}
		if !approved && r.FinalCheck(ctx).Source != ConfirmSourceTimeout {
			t.Fatal("missing authoritative timeout")
		}
	}
}

// The chat stops waiting a little before the stored deadline if storing the
// card took time, or if the clock of the database runs behind. The card is then
// still open, and only its deadline can prove that nobody answered.
func TestChatRegistrationFinalCheckWaitsForDeadline(t *testing.T) {
	const ttl, late = 600 * time.Millisecond, 300 * time.Millisecond
	for _, shared := range []bool{false, true} {
		for _, bound := range []bool{false, true} {
			t.Run(fmt.Sprintf("shared=%t/bound=%t", shared, bound), func(t *testing.T) {
				m, other, user, sid := chatManagers(t, shared)
				ctx := dbaccount.As(t.Context(), user)
				register := func(call string) *ChatRegistration {
					p := PendingConfirm{UserID: user, SessionID: sid, ToolCallID: call, ActionID: uuid.NewString(), Tool: "tool", ExpiresAt: time.Now().Add(ttl)}
					if bound {
						p.ConfirmationID = uuid.NewString()
					}
					r, err := m.RegisterChat(ctx, p)
					if err != nil {
						t.Fatal(err)
					}
					r.waitUntil = r.ExpiresAt().Add(-late)
					time.Sleep(time.Until(r.WaitUntil()))
					return r
				}
				check := func(ctx context.Context, r *ChatRegistration, grace time.Duration) ConfirmResponse {
					final, stop := context.WithDeadline(ctx, r.WaitUntil().Add(grace))
					defer stop()
					return r.FinalCheck(final)
				}
				if got := check(ctx, register("expired"), confirmDBTimeout); got.Confirmed || got.Source != ConfirmSourceTimeout {
					t.Errorf("no answer: %+v, want the timeout", got)
				}
				if got := check(ctx, register("out of reach"), late/2); got.Source != "unknown" {
					t.Errorf("deadline after the grace period: %+v", got)
				}
				answered := register("answered")
				if !other.ResolveChat(ctx, user, sid, ChatAnswer{"answered", answered.ID(), true}) {
					t.Fatal("the card is closed before its deadline")
				}
				if got := check(ctx, answered, confirmDBTimeout); !got.Confirmed {
					t.Errorf("answer before the deadline: %+v", got)
				}
				if !time.Now().Before(answered.WaitUntil()) {
					t.Error("no time is left to carry out the answer")
				}
				left, cancel := context.WithCancel(ctx)
				gone := register("gone")
				cancel()
				if got := check(left, gone, confirmDBTimeout); got.Source != "unknown" {
					t.Errorf("caller left: %+v", got)
				}
			})
		}
	}
}

func TestChatRegistrationAnswerSizeAndPoll(t *testing.T) {
	a, b, user, sid := chatManagers(t, true)
	ctx := dbaccount.As(t.Context(), user)
	base, _ := json.Marshal(ChatAnswer{"", uuid.NewString(), false})
	call := strings.Repeat(`"`, (ConfirmBodyLimit-len(base))/2) + strings.Repeat("x", (ConfirmBodyLimit-len(base))%2)
	p := PendingConfirm{UserID: user, SessionID: sid, ToolCallID: call + "x", Kind: ConfirmKindExternalRead, Tool: "read"}
	if _, err := a.RegisterChat(ctx, p); err == nil {
		t.Fatal("oversized escaped answer")
	}
	for _, p.ToolCallID = range []string{call, strings.Repeat("x", 7000-len(sid)-1), strings.Repeat("x", 7000-len(sid))} {
		r, err := a.RegisterChat(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if !b.ResolveChat(ctx, user, sid, ChatAnswer{p.ToolCallID, r.ID(), false}) {
			t.Fatal("answer failed")
		}
		a.syncPendingFromDB(ctx)
		select {
		case resp := <-r.Response():
			if resp.Confirmed || resp.Source != "user" {
				t.Fatal(resp)
			}
		case <-time.After(time.Second):
			t.Fatal("poll missed decision")
		}
	}
}

func TestChatRegistrationAbortedInsert(t *testing.T) {
	a, _, user, sid := chatManagers(t, true)
	ctx, cancel := context.WithCancel(dbaccount.As(t.Context(), user))
	cancel()
	if _, err := a.RegisterChat(ctx, PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "aborted", Tool: "tool"}); err == nil || a.hasPendingLocal() {
		t.Fatal("uncommitted registration has waiter")
	}
}

// Hold the confirmation row so the first operation waits while owning the
// session lock. Observe the actual lock chain before releasing either writer.
func TestChatRegistrationDeletionOrder(t *testing.T) {
	for _, op := range []string{"register", "answer", "consume"} {
		for _, first := range []string{"delete", "transition"} {
			t.Run(op+"/"+first, func(t *testing.T) {
				a, b, user, sid := chatManagers(t, true)
				ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), user), 4*time.Second)
				defer cancel()
				p := PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "slot", Tool: "tool", Kind: ConfirmKindExternalRead}
				owner, err := a.RegisterChat(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				answer := ChatAnswer{"slot", owner.ID(), op == "consume"}
				if op != "answer" && !a.ResolveChat(ctx, user, sid, answer) {
					t.Fatal("setup failed")
				}
				tx, err := a.pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.WithoutCancel(ctx))
				if _, err := tx.Exec(ctx, "SELECT 1 FROM agent_confirmations WHERE session_id=$1 FOR UPDATE", sid); err != nil {
					t.Fatal(err)
				}
				deleted := make(chan error, 1)
				changed := make(chan bool, 1)
				remove := func() { deleted <- (&database.DB{Pool: b.pool}).DeleteSession(ctx, sid, user) }
				change := func() {
					switch op {
					case "answer":
						changed <- a.ResolveChat(ctx, user, sid, answer)
					case "consume":
						_, _, ok := owner.Consume(ctx)
						changed <- ok
					case "register":
						_, err := a.RegisterChat(ctx, p)
						changed <- err == nil
					}
				}
				start, next := change, remove
				if first == "delete" {
					start, next = remove, change
				}
				go start()
				pid := waitForConfirmationBlocker(t, ctx, a, int32(tx.Conn().PgConn().PID()))
				go next()
				waitForConfirmationBlocker(t, ctx, a, pid)
				if op == "register" {
					a.syncPendingFromDB(ctx)
					if a.hasPendingLocal() {
						t.Fatal("waiter attached before commit")
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := <-deleted; err != nil {
					t.Fatal(err)
				}
				if ok := <-changed; ok != (first == "transition") {
					t.Fatalf("transition accepted: %t", ok)
				}
				a.syncPendingFromDB(ctx)
				if a.hasPendingLocal() {
					t.Fatal("receiver survived deletion")
				}
			})
		}
	}
}

func waitForConfirmationBlocker(t *testing.T, ctx context.Context, m *ConfirmationManager, blocker int32) int32 {
	t.Helper()
	for {
		var pid int32
		err := m.pool.QueryRow(ctx, `SELECT coalesce(min(pid),0) FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid))`, blocker).Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}
		if pid != 0 {
			return pid
		}
		time.Sleep(time.Millisecond)
	}
}

func TestChatRegistrationLocalDeletionIsScoped(t *testing.T) {
	a, _, user, sid := chatManagers(t, false)
	ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), user), time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- a.DeleteSession(user, sid, func() error {
			close(started)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	<-started
	p := PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "slot", Tool: "tool", Kind: ConfirmKindExternalRead}
	if _, err := a.RegisterChat(ctx, p); err == nil {
		t.Fatal("registration during deletion")
	}
	p.SessionID = uuid.NewString()
	owner, err := a.RegisterChat(ctx, p)
	if err != nil || !a.ResolveChat(ctx, user, p.SessionID, ChatAnswer{"slot", owner.ID(), true}) {
		t.Fatalf("unrelated card blocked: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestChatRegistrationConflictStatus(t *testing.T) {
	m, _, user, sid := chatManagers(t, false)
	p := PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "slot", Tool: "tool", Kind: ConfirmKindExternalRead}
	if _, err := m.RegisterChat(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	_, err := m.RegisterChat(t.Context(), p)
	var result ToolRuntimeResult
	result.setFailure(err)
	if result.Outcome != OutcomeBlocked || result.ReasonCode != "call_conflict" {
		t.Fatalf("conflict: %+v", result)
	}
}

func TestChatRegistrationCancelDuringFailedDeletion(t *testing.T) {
	for _, approved := range []bool{false, true} {
		m, _, user, sid := chatManagers(t, false)
		ctx := dbaccount.As(t.Context(), user)
		owner, err := m.RegisterChat(ctx, PendingConfirm{UserID: user, SessionID: sid, ToolCallID: "slot", Tool: "tool", ActionID: "action", Args: json.RawMessage(`{"name":"example"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if approved && !owner.AutoConfirm(ctx, ConfirmSourceAutoSingle) {
			t.Fatal("automatic approval failed")
		}
		err = m.DeleteSession(user, sid, func() error {
			if _, _, ok := owner.Consume(ctx); ok {
				t.Fatal("consumed during deletion")
			}
			if before, ok := owner.Cancel(ctx); !ok || before.Confirmed != approved {
				t.Error("cancellation lost during session deletion")
			}
			return context.Canceled
		})
		if err == nil || m.ResolveChat(ctx, user, sid, ChatAnswer{"slot", owner.ID(), true}) {
			t.Fatal("failed deletion reopened card")
		}
		if c := m.action(ctx, "action"); c == nil || c.status != "cancelled" || string(c.Args) != "{}" {
			t.Fatal("still executable after failed deletion")
		}
	}
}

// An answer and its use count up to the deadline, but not at it.
func TestConfirmationDeadlineBoundary(t *testing.T) {
	deadline := time.Date(2026, 5, 13, 10, 0, 0, 0, time.UTC)
	for op, status := range map[transition]string{checkPending: "pending", decide: "pending", consume: "confirmed"} {
		for offset, want := range map[time.Duration]bool{-time.Microsecond: true, 0: false, time.Microsecond: false} {
			c := &confirmationRow{ExpiresAt: deadline, status: status}
			if got := c.apply(op, ConfirmResponse{Confirmed: true}, deadline.Add(offset)); got != want {
				t.Errorf("%s at %v: %v", op, offset, got)
			}
		}
	}
}
