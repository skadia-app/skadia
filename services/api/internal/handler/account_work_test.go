package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// The reply of the assistant is stored after the stream has ended, as the
// account of the request.
func TestSendChatMessageStoresTheReplyAsItsAccount(t *testing.T) {
	fixture := testdb.Open(t)
	userID := insertTestUser(t, fixture)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	h.Agent = agent.New(agent.Config{
		LLMResolver: agent.NewLLMResolver(fakeAIBrokerConfigStore{}, agent.LLMResolverConfig{}),
	})
	ctx := dbaccount.As(t.Context(), userID)
	session, err := h.DB.CreateSession(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, []byte(`{"message_id":"msg-1","message":"hello"}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req.WithContext(dbaccount.As(req.Context(), userID)))
	messages, err := h.DB.GetMessages(ctx, session.ID, 10)
	// No model is set up here: the stored reply is the error the stream ended with.
	if w.Code != http.StatusOK || err != nil || len(messages) != 2 || messages[1].Role != "assistant" {
		t.Fatalf("status %d, %d messages, %v", w.Code, len(messages), err)
	}
}

// A job that leaves its request counts as detached work until it ends and
// runs as the account of the request.
func TestDetachedJobCountsAndKeepsItsAccount(t *testing.T) {
	userID := insertTestUser(t, testdb.Open(t))
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	before := dbaccount.DetachedWork()
	release, owner := make(chan struct{}), make(chan string, 1)
	parent, gone := context.WithCancel(dbaccount.As(t.Context(), userID))
	h.goDetachedJob(parent, "", "activity_recompute", userID, func(ctx context.Context) {
		<-release
		var got string
		if err := pool.QueryRow(ctx, "SELECT current_setting('app.current_user_id')").Scan(&got); err != nil {
			got = err.Error()
		}
		owner <- got
	})
	gone()
	if got := dbaccount.DetachedWork() - before; got != 1 {
		t.Fatalf("%d pieces of detached work counted, want 1", got)
	}
	close(release)
	if got := <-owner; got != userID {
		t.Fatalf("job ran as %q", got)
	}
}
