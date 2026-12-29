package agent

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	setErr, clearErr, flushErr error
	deadlines                  []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadlines = append(r.deadlines, deadline)
	if deadline.IsZero() {
		return r.clearErr
	}
	return r.setErr
}

func (r *deadlineRecorder) FlushError() error { return r.flushErr }

func TestHTTPSSESinkDeadlineFailures(t *testing.T) {
	setErr := errors.New("set failed")
	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), setErr: setErr}
	if err := NewHTTPSSESink(rec, nil).WriteRaw("heartbeat"); !errors.Is(err, setErr) || rec.Body.Len() != 0 || len(rec.deadlines) != 1 {
		t.Fatalf("write without deadline: err=%v body=%q deadlines=%v", err, rec.Body, rec.deadlines)
	}

	for _, flushErr := range []error{nil, errors.New("flush failed")} {
		clearErr := errors.New("clear failed")
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), clearErr: clearErr, flushErr: flushErr}
		err := NewHTTPSSESink(rec, nil).Send(SSEEvent{Type: EventToolConfirmRequest})
		if !errors.Is(err, clearErr) || (flushErr != nil && !errors.Is(err, flushErr)) {
			t.Fatalf("lost stream error: %v", err)
		}
		if len(rec.deadlines) != 2 || rec.deadlines[0].IsZero() || !rec.deadlines[1].IsZero() {
			t.Fatalf("deadlines: %v", rec.deadlines)
		}
	}
}

func TestHTTPSSESinkSendFormatsSSEFrame(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := NewHTTPSSESink(rec, rec)

	if err := sink.Send(SSEEvent{Type: EventThinking, ID: "msg-1", Step: ThinkingAnalyze}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	want := `data: {"type":"chat.thinking","id":"msg-1","step":"Analyzing question..."}`
	got := strings.TrimSpace(rec.Body.String())
	if got != want {
		t.Fatalf("frame = %q, want %q", got, want)
	}
}

func TestHTTPSSESinkOnChunkReceivesDeltasInOrder(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := NewHTTPSSESink(rec, rec)

	var chunks []string
	sink.OnChunk(func(delta string) {
		chunks = append(chunks, delta)
	})

	for _, delta := range []string{"Hallo", " ", "Demo"} {
		if err := sink.Send(SSEEvent{Type: EventChunk, ID: "msg-1", Delta: delta}); err != nil {
			t.Fatalf("Send %q: %v", delta, err)
		}
	}
	if got, want := strings.Join(chunks, ""), "Hallo Demo"; got != want {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
}

func TestHTTPSSESinkWriteRawFlushesCommentFrame(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := NewHTTPSSESink(rec, rec)

	if err := sink.WriteRaw(": heartbeat\n\n"); err != nil {
		t.Fatalf("WriteRaw: %v", err)
	}
	if got, want := rec.Body.String(), ": heartbeat\n\n"; got != want {
		t.Fatalf("raw frame = %q, want %q", got, want)
	}
}
