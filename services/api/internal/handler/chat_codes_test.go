package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

func TestChatPersistSinkStoresErrorCodeAfterPartialAnswer(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	_ = sink.Send(agent.SSEEvent{Type: agent.EventChunk, ID: "m1", Delta: "Partial answer"})
	info := agent.ChatErrorFor(&llmwire.UpstreamHTTPError{Status: 429, RetryAfter: 30 * time.Second, Body: "provider detail"})
	_ = sink.Send(info.Event("m1"))

	snap := sink.snapshot()
	if !snap.isError {
		t.Fatal("isError = false, want true")
	}
	if want := "Partial answer\n\n" + info.Text; snap.content != want {
		t.Fatalf("content = %q, want %q", snap.content, want)
	}
	var meta persistedChatMetadata
	if err := json.Unmarshal(snap.metadataJSON(), &meta); err != nil {
		t.Fatalf("metadata JSON: %v", err)
	}
	if meta.Code != agent.CodeRateLimited || meta.CodeText != info.Text {
		t.Fatalf("metadata = %+v, want rate_limited with code_text %q", meta, info.Text)
	}
	if got, ok := meta.Params[agent.ParamRetryAfterS].(float64); !ok || got != 30 {
		t.Fatalf("params = %v, want retry_after_s 30", meta.Params)
	}
	if !strings.HasSuffix(snap.content, meta.CodeText) {
		t.Fatalf("content %q does not end with code_text %q", snap.content, meta.CodeText)
	}
	if strings.Contains(snap.content, "provider detail") || strings.Contains(rec.Body.String(), "provider detail") {
		t.Fatal("provider text reached the stored content or the stream")
	}
	if !strings.Contains(rec.Body.String(), `"code":"rate_limited","params":{"retry_after_s":30}`) {
		t.Fatalf("SSE body missing code and params: %s", rec.Body.String())
	}
}

func TestChatPersistSinkStoresQuestionCodeAfterPartialAnswer(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	question := "The tag does not exist yet. Should I create it first?"
	_ = sink.Send(agent.SSEEvent{Type: agent.EventChunk, ID: "m1", Delta: "Looking at it."})
	_ = sink.Send(agent.SSEEvent{
		Type:     agent.EventUserQuestion,
		ID:       "m1",
		Code:     agent.CodeCreateMissingObject,
		Params:   map[string]any{agent.ParamObject: agent.MissingObjectTag},
		Question: question,
	})
	snap := sink.snapshot()
	if snap.isError || snap.content != "Looking at it.\n\n"+question {
		t.Fatalf("snapshot = %+v, want partial answer and question without error", snap)
	}
	var meta persistedChatMetadata
	if err := json.Unmarshal(snap.metadataJSON(), &meta); err != nil {
		t.Fatalf("metadata JSON: %v", err)
	}
	if meta.Code != agent.CodeCreateMissingObject || meta.Params[agent.ParamObject] != agent.MissingObjectTag || meta.CodeText != question {
		t.Fatalf("metadata = %+v, want create_missing_object with the question as code_text", meta)
	}
}

func TestChatPersistSinkErrorWithoutCodeStoresNoMetadata(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	_ = sink.Send(agent.SSEEvent{Type: agent.EventError, ID: "m1", Error: "plain"})
	if raw := sink.snapshot().metadataJSON(); raw != nil {
		t.Fatalf("metadata = %s, want nil without a code", raw)
	}
}
