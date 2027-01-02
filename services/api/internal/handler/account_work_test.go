package handler

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// One probe serves the streams of an administrator and of another account.
// It reads the queue once and each counter as its account: every stream
// gets the marks of its own lists and its own counts.
func TestJobStreamWatchKeepsAccountsApart(t *testing.T) {
	fixture := testdb.Open(t)
	unbound := &database.DB{Pool: fixture}
	admin, user := insertTestUser(t, fixture, WithIsAdmin(true)), insertTestUser(t, fixture)
	seedStreamJob(t, fixture, admin, "osm_import")
	seedStreamJob(t, fixture, user, "photo_clip_embed")
	seedStreamJob(t, fixture, database.SystemJobUserID, "osm_import")
	notificationProbeRows(t, fixture, admin, 2)
	notificationProbeRows(t, fixture, user, 1)
	execStreamSQL(t, fixture, `INSERT INTO activities (user_id, sport_type, started_at, enrichment_status) VALUES ($1, 'cycling', NOW(), 'pending')`, user)

	pool, sw := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: sw}
	subs := map[string]*jobStreamSubscription{}
	var w jobStreamWatch
	w.streams = map[*jobStreamSubscription]struct{}{}
	for _, id := range []string{admin, user} {
		subs[id] = &jobStreamSubscription{userID: id, isAdmin: id == admin, ready: make(chan struct{}, 1)}
		w.streams[subs[id]] = struct{}{}
	}
	w.probe(t.Context(), db, true)

	for id, want := range map[string][2]int{admin: {0, 2}, user: {1, 1}} {
		got := subs[id].take()
		listed, err := unbound.ListedJobMarks(t.Context(), []string{id}, id == admin, hiddenTaskKeys())
		if err != nil {
			t.Fatal(err)
		}
		marks := listed.For(id, id == admin)
		if !maps.Equal(got.marks, marks) || strings.Contains(marks[database.JobSourceBackground], "/") != (id == admin) {
			t.Errorf("marks of %s: %v, want %v", id, got.marks, marks)
		}
		c := got.counts
		if c.pendingEnrichments == nil || c.unreadNotifications == nil || *c.pendingEnrichments != want[0] || *c.unreadNotifications != want[1] {
			t.Errorf("counts of %s: %v, want %v", id, c, want)
		}
	}
}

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

type findingRuntime struct{ failedReadRuntime }

func (*findingRuntime) ResultHasForeignText(_ string, _ json.RawMessage, cleared bool) bool {
	return !cleared
}

// A chat is checked as a whole: a call counts although the messages since then
// fill the history that is loaded, and although its turn ended with an error.
func TestSendChatMessageChecksTheWholeSession(t *testing.T) {
	fixture := testdb.Open(t)
	userID := insertTestUser(t, fixture)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	store := agent.NewPostgresTrustStore(h.DB)
	h.Agent = agent.New(agent.Config{
		LLMResolver: agent.NewLLMResolver(readTestConfig{}, agent.LLMResolverConfig{}),
		Tools:       &findingRuntime{}, TrustStore: store,
		StreamChat: func(context.Context, agent.LLMConfig, llmwire.ChatRequest) agent.ChatStream {
			return &handlerFakeStream{events: []llmwire.ChatStreamEvent{{Delta: "OK.", FinishReason: "stop"}}}
		},
	})
	ctx := dbaccount.As(t.Context(), userID)
	for name, tc := range map[string]struct {
		calls  string
		failed bool
		want   bool
	}{
		"cleared":         {calls: `[{"tool":"gear_list","result":"1 row","no_foreign_text":true}]`},
		"without finding": {calls: `[{"tool":"gear_list","result":"1 row"}]`, want: true},
		"failed turn":     {calls: `[{"tool":"gear_list","result":"1 row"}]`, failed: true, want: true},
		"unreadable":      {calls: `{"tool":"gear_list"}`, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			session, err := h.DB.CreateSession(ctx, userID)
			if err != nil {
				t.Fatal(err)
			}
			first := &model.ChatMessage{SessionID: session.ID, Role: "assistant", Content: "first", ToolCalls: json.RawMessage(tc.calls), IsError: tc.failed}
			if _, err := h.DB.CreateMessage(ctx, first); err != nil {
				t.Fatal(err)
			}
			for range 101 {
				if _, err := h.DB.CreateMessage(ctx, &model.ChatMessage{SessionID: session.ID, Role: "user", Content: "more"}); err != nil {
					t.Fatal(err)
				}
			}
			req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, []byte(`{"message_id":"msg-1","message":"hello"}`))
			w := httptest.NewRecorder()
			h.ChatRoutes().ServeHTTP(w, req.WithContext(dbaccount.As(req.Context(), userID)))
			state, err := store.SessionState(ctx, userID, session.ID)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "OK.") || err != nil || (state.ForeignContentSeenAt != nil) != tc.want {
				t.Fatalf("status %d, %+v, %v: %s", w.Code, state, err, w.Body.String())
			}
		})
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

// The system status of an administrator shows the compression switch of the
// instance, which the account of the administrator may not read itself.
func TestSystemStatusReadsTheCompressionSwitchOfTheInstance(t *testing.T) {
	fixture := testdb.Open(t)
	admin := insertTestUser(t, fixture, WithIsAdmin(true))
	var stored bool
	if err := fixture.QueryRow(t.Context(), `SELECT COALESCE((SELECT value = 'true' FROM server_settings WHERE key = 'timescale.compression'), false)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored {
		execStreamSQL(t, fixture, `INSERT INTO server_settings (key, value) VALUES ('timescale.compression', 'true')
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`)
		t.Cleanup(func() {
			_, _ = fixture.Exec(context.Background(), `UPDATE server_settings SET value = 'false' WHERE key = 'timescale.compression'`)
		})
	}
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	if snap := h.collectCompressionSnapshot(dbaccount.As(t.Context(), admin)); !snap.SettingEnabled {
		t.Fatal("the compression switch of the instance reads as off")
	}
}

// The system status counts the jobs of every account and of the instance, not
// only those of the administrator who reads it.
func TestSystemStatusCountsTheJobsOfEveryAccount(t *testing.T) {
	fixture := testdb.Open(t)
	admin, user := insertTestUser(t, fixture, WithIsAdmin(true)), insertTestUser(t, fixture)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	ctx := dbaccount.As(t.Context(), admin)
	counts := func() [3]int {
		t.Helper()
		failed, err := strconv.Atoi(h.collectJobsComponent(ctx).Details["failed_last_24h_count"])
		if err != nil {
			t.Fatal(err)
		}
		bytes, err := strconv.Atoi(h.collectGDPRArtifactComponent(ctx).Details["staging_bytes"])
		if err != nil {
			t.Fatal(err)
		}
		return [3]int{failed, bytes, h.collectCompressionSnapshot(ctx).ToggleJobsFailed24h}
	}
	before := counts()
	t.Cleanup(func() {
		_, _ = fixture.Exec(context.Background(), `DELETE FROM background_jobs WHERE error = 'status-test' OR user_id = $1`, user)
	})
	execStreamSQL(t, fixture, `INSERT INTO background_jobs (user_id, job_type, entity_name, status, error, finished_at) VALUES
		($1, 'synthetic', 'synthetic', 'failed', 'status-test', NOW()), ($2, 'compression_toggle', 'synthetic', 'failed', 'status-test', NOW())`, user, database.SystemJobUserID)
	execStreamSQL(t, fixture, `WITH export AS (
			INSERT INTO background_jobs (user_id, job_type, entity_name, status, finished_at) VALUES ($1::text, 'gdpr_export', 'synthetic', 'completed', NOW()) RETURNING id)
		INSERT INTO gdpr_artifact_reservations (job_id, user_id, backend, kind, reserved_bytes, committed_bytes, expires_at)
		SELECT id, $1::uuid, 'local', 'export', 5000, 4242, NOW() + INTERVAL '1 hour' FROM export`, user)
	if after, want := counts(), [3]int{before[0] + 2, before[1] + 4242, before[2] + 1}; after != want {
		t.Fatalf("failed jobs, bytes of archives and failed switches: %v, want %v", after, want)
	}
}

// An administrator lists the jobs of the installation next to the own ones,
// another account only the own ones, and nobody those of the other.
func TestJobListShowsTheInstallationToAdministrators(t *testing.T) {
	fixture := testdb.Open(t)
	admin, user := insertTestUser(t, fixture, WithIsAdmin(true)), insertTestUser(t, fixture)
	seedStreamJob(t, fixture, admin, "photo_clip_embed")
	seedStreamJob(t, fixture, user, "photo_clip_embed")
	seedStreamJob(t, fixture, database.SystemJobUserID, "osm_import")
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	for id, want := range map[string]map[string]bool{admin: {admin: true, database.SystemJobUserID: true}, user: {user: true}} {
		ctx := dbaccount.As(t.Context(), id)
		jobs, err := h.DB.ListActiveJobs(ctx, database.JobSourceBackground, id, id == admin, nil)
		if err != nil {
			t.Fatal(err)
		}
		owners := map[string]bool{}
		for _, job := range jobs {
			owners[job.UserID] = true
		}
		marks, err := h.DB.ListedJobMarks(ctx, []string{id}, id == admin, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(owners, want) || len(marks) != len(want) {
			t.Errorf("owners of the jobs %v and marks %v, want %v", owners, marks, want)
		}
	}
}
