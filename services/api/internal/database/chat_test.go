package database

import (
	"context"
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
