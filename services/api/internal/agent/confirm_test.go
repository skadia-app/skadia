package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestConfirmationManagerRegisterResolve(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	if !manager.Resolve("session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	resp := <-ch
	if !resp.Confirmed || resp.Source != "user" {
		t.Fatalf("unexpected response: %#v", resp)
	}
	if manager.Resolve("session-1", "call-1", ConfirmResponse{Confirmed: false, Source: "user"}) {
		t.Fatal("second Resolve returned true")
	}
}

func TestConfirmationManagerDuplicateRegister(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	if !manager.Resolve("session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	<-ch
	resp, args, ok := manager.ConsumeConfirmedAction("audit:1")
	if !ok || !resp.Confirmed || string(args) != `{"id":"original"}` {
		t.Fatalf("ConsumeConfirmedAction = %#v %s %v, want confirmed original args", resp, args, ok)
	}
	if _, _, ok := manager.ConsumeConfirmedAction("audit:1"); ok {
		t.Fatal("second ConsumeConfirmedAction returned true")
	}
}

func TestConfirmationManagerPrunesExpiredResolvedActions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	if !manager.Resolve("session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	time.Sleep(80 * time.Millisecond)
	if _, ok := manager.ResolvedAction("audit:1"); ok {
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
	if !manager.Resolve("session-1", "call-1", ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve first returned false")
	}
	<-ch1
	cancelReq1()

	req2Ctx, cancelReq2 := context.WithCancel(context.Background())
	defer cancelReq2()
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
