package database

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGetRecentMessagesReturnsNewestInChronologicalOrder(t *testing.T) {
	db, userID := chatPrefsTestDB(t)
	ctx := context.Background()

	session, err := db.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	for i := 1; i <= 25; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		if _, err := db.CreateMessage(ctx, &model.ChatMessage{
			SessionID: session.ID,
			Role:      role,
			Content:   fmt.Sprintf("msg-%02d", i),
		}); err != nil {
			t.Fatalf("CreateMessage %d: %v", i, err)
		}
	}

	recent, err := db.GetRecentMessages(ctx, session.ID, 10)
	if err != nil {
		t.Fatalf("GetRecentMessages: %v", err)
	}
	if len(recent) != 10 {
		t.Fatalf("len(recent) = %d, want 10", len(recent))
	}
	for i, msg := range recent {
		want := fmt.Sprintf("msg-%02d", 16+i)
		if msg.Content != want {
			t.Fatalf("recent[%d].Content = %q, want %q", i, msg.Content, want)
		}
	}
}

func TestChatMessageStructuredMetadataAndErrorRoundTrip(t *testing.T) {
	db, userID := chatPrefsTestDB(t)
	ctx := context.Background()

	session, err := db.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Empty json.RawMessage{} must be stored as SQL NULL without error.
	plain, err := db.CreateMessage(ctx, &model.ChatMessage{
		SessionID: session.ID,
		Role:      "user",
		Content:   "Hallo",
		ToolCalls: json.RawMessage{},
		Sources:   json.RawMessage("   "),
		Metadata:  json.RawMessage{},
	})
	if err != nil {
		t.Fatalf("CreateMessage plain: %v", err)
	}
	if plain.IsError || len(plain.ToolCalls) != 0 || len(plain.Metadata) != 0 {
		t.Fatalf("unexpected plain roundtrip: %+v", plain)
	}

	// Full structured metadata + tool_calls + is_error round-trip.
	rich, err := db.CreateMessage(ctx, &model.ChatMessage{
		SessionID: session.ID,
		Role:      "assistant",
		Content:   "Zeitlimit überschritten.",
		ToolCalls: json.RawMessage(`[{"id":"tc-1","tool":"query_activities","result":"ok"}]`),
		Sources:   json.RawMessage(`["llm"]`),
		Metadata:  json.RawMessage(`{"hops":2,"context_window":32768,"usage":{"prompt_tokens":2000,"completion_tokens":300,"total_tokens":2300},"context_usage":{"prompt_tokens":1200,"completion_tokens":150,"total_tokens":1350}}`),
		IsError:   true,
	})
	if err != nil {
		t.Fatalf("CreateMessage rich: %v", err)
	}
	if !rich.IsError || len(rich.Metadata) == 0 || len(rich.ToolCalls) == 0 {
		t.Fatalf("unexpected rich return: %+v", rich)
	}

	for _, fetch := range []struct {
		name string
		fn   func() ([]*model.ChatMessage, error)
	}{
		{"GetMessages", func() ([]*model.ChatMessage, error) { return db.GetMessages(ctx, session.ID, 10) }},
		{"GetRecentMessages", func() ([]*model.ChatMessage, error) { return db.GetRecentMessages(ctx, session.ID, 10) }},
	} {
		msgs, err := fetch.fn()
		if err != nil {
			t.Fatalf("%s: %v", fetch.name, err)
		}
		if len(msgs) != 2 {
			t.Fatalf("%s len = %d, want 2", fetch.name, len(msgs))
		}
		got := msgs[1]
		if !got.IsError {
			t.Fatalf("%s IsError = false, want true", fetch.name)
		}
		var meta map[string]any
		if err := json.Unmarshal(got.Metadata, &meta); err != nil {
			t.Fatalf("%s unmarshal metadata: %v", fetch.name, err)
		}
		if meta["hops"] != float64(2) || meta["context_window"] != float64(32768) {
			t.Fatalf("%s metadata = %#v", fetch.name, meta)
		}
	}
}
