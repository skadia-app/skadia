package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// fakeCore answers in place of the tool gateway.
type fakeCore struct {
	overview tools.AccessOverview
	visible  []agent.ToolInfo
	err      error
	read     func(ctx context.Context, req tools.ReadRequest) (tools.ReadOutcome, error)
	touched  atomic.Int32
}

func (f *fakeCore) Overview(context.Context, string, agent.AccessRef) (tools.AccessOverview, error) {
	f.touched.Add(1)
	return f.overview, f.err
}

func (f *fakeCore) Catalog(context.Context, agent.ToolCatalogRequest) (agent.ToolCatalog, error) {
	f.touched.Add(1)
	return agent.ToolCatalog{Visible: f.visible}, f.err
}

func (f *fakeCore) Read(ctx context.Context, req tools.ReadRequest) (tools.ReadOutcome, error) {
	f.touched.Add(1)
	return f.read(ctx, req)
}

func (f *fakeCore) RunsAlone(tool string) bool { return strings.HasPrefix(tool, "alone") }

func done(summary string) (tools.ReadOutcome, error) {
	return tools.ReadOutcome{Result: agent.ToolRuntimeResult{
		ResultStatus: agent.ResultStatus{Outcome: agent.OutcomeSucceeded}, Result: map[string]any{}, Summary: summary, NoForeignText: true,
	}}, nil
}

const (
	oldest = "2025-03-26"
	older  = "2025-06-18"
	newest = "2026-07-28"
)

var protocols = []string{"", oldest, older, newest}

// request builds a message as a client of the protocol version sends it.
func request(ctx context.Context, version, method, params string) *http.Request {
	name := ""
	if version == newest {
		meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + newest + `","io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
		if params = strings.TrimPrefix(params, "{"); params == "}" || params == "" {
			params = "{" + meta + "}"
		} else {
			params = "{" + meta + "," + params
		}
		var named struct{ Name string }
		_ = json.Unmarshal([]byte(params), &named)
		name = named.Name
	} else if params == "" {
		params = "{}"
	}
	return post(ctx, version, method, name, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`)
}

func post(ctx context.Context, version, method, name, body string) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if version != "" {
		r.Header.Set("Mcp-Protocol-Version", version)
	}
	if version == newest {
		r.Header.Set("Mcp-Method", method)
		if name != "" {
			r.Header.Set("Mcp-Name", name)
		}
	}
	return r
}

func signedIn(ctx context.Context, user, access string) context.Context {
	return context.WithValue(context.WithValue(ctx, middleware.UserIDKey, user), middleware.APIKeyAccessIDKey, access)
}

type reply struct {
	status int
	raw    string
	Result struct {
		Tools        []struct{ Name, Description string }
		CacheScope   string
		Instructions string
		Capabilities map[string]any
		IsError      bool
		Content      []struct{ Text string }
	}
	Error *struct {
		Code    int
		Message string
	}
}

func (r reply) text() string {
	if len(r.Result.Content) != 1 {
		return ""
	}
	return r.Result.Content[0].Text
}

func serve(t *testing.T, s *Server, r *http.Request) (got reply) {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	got.status, got.raw = w.Code, w.Body.String()
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil && w.Code == http.StatusOK {
			t.Errorf("%d %s: %v", w.Code, w.Body, err)
		}
	}
	return got
}

func call(tool string) string { return `{"name":"` + tool + `","arguments":{}}` }

// Every protocol version gets the tools of the core and nothing that changes
// anything, and no shared cache may keep the list.
func TestListAndIntroduction(t *testing.T) {
	core := &fakeCore{
		overview: tools.AccessOverview{Today: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), Zone: "Europe/Vienna", Disabled: []agent.ReadScope{agent.ScopeHealth}},
		visible: []agent.ToolInfo{
			{Name: "query_things", Definition: llmwire.ToolDefinition{Name: "query_things", Description: "Lists things.", InputSchema: json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","maxItems":5000}}}`)}},
			{Name: "change_things", Write: true},
		},
	}
	s := New(core, 8)
	ctx := signedIn(t.Context(), "user", "access")
	for _, version := range protocols {
		got := serve(t, s, request(ctx, version, "tools/list", ""))
		if got.status != http.StatusOK || len(got.Result.Tools) != 1 || got.Result.Tools[0].Name != "query_things" || got.Result.Tools[0].Description != "Lists things." {
			t.Errorf("%q: list = %d %s", version, got.status, got.raw)
		}
		if got.Result.CacheScope != "private" || strings.Contains(got.raw, "5000") || !strings.Contains(got.raw, `"readOnlyHint":true`) {
			t.Errorf("%q: list = %s", version, got.raw)
		}
		method, params := "initialize", `{"protocolVersion":"`+version+`","capabilities":{},"clientInfo":{"name":"test","version":"1"}}`
		if version == newest {
			method, params = "server/discover", ""
		}
		got = serve(t, s, request(ctx, version, method, params))
		for _, part := range []string{"Sunday, 2026-03-01", "Europe/Vienna", "only read", "next_offset", "third parties", "An outing is", "legs", "A recording is", "_with_lifts", "30 days", "365", "- health: health values"} {
			if !strings.Contains(got.Result.Instructions, part) {
				t.Errorf("%q: the introduction lacks %q: %s", version, part, got.raw)
			}
		}
		if _, tools := got.Result.Capabilities["tools"]; !tools || len(got.Result.Capabilities) != 1 || version == newest && got.Result.CacheScope != "private" {
			t.Errorf("%q: introduction = %s", version, got.raw)
		}
	}

	// Rights that cannot be loaded are an error, not an empty list.
	core.err = errors.New("synthetic secret")
	for method, params := range map[string]string{"tools/list": "", "initialize": `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}`} {
		if got := serve(t, s, request(ctx, older, method, params)); got.Error == nil || strings.Contains(got.raw, "secret") {
			t.Errorf("%s without rights: %s", method, got.raw)
		}
	}
}

// The introduction stays below the length at which programs cut it off, also
// for an access that may read nothing.
func TestIntroductionIsShort(t *testing.T) {
	var all []agent.ReadScope
	for _, scope := range agent.ReadScopes() {
		if scope.Kind == agent.ScopeKindArea {
			all = append(all, scope.ID)
		}
	}
	text := instructions(tools.AccessOverview{Today: time.Now(), Zone: "America/Argentina/ComodRivadavia", Disabled: all})
	if len(text) > 2000 {
		t.Errorf("%d characters:\n%s", len(text), text)
	}
	if strings.Index(text, "This access may not read") < strings.Index(text, "third parties") {
		t.Errorf("the areas come before what every program has to know:\n%s", text)
	}
}

// Nothing but the key of an external access gets in, and what does not fit
// the protocol ends before the core is asked.
func TestRequestsThatNeverReachTheCore(t *testing.T) {
	core := &fakeCore{read: func(context.Context, tools.ReadRequest) (tools.ReadOutcome, error) { return done("{}") }}
	s := New(core, 8)
	ctx := signedIn(t.Context(), "user", "access")
	check := func(name string, r *http.Request, status int, part string) {
		t.Helper()
		if got := serve(t, s, r); got.status != status || !strings.Contains(got.raw, part) || core.touched.Load() != 0 {
			t.Errorf("%s: %d %s, %d requests to the core", name, got.status, got.raw, core.touched.Load())
		}
	}
	for name, ctx := range map[string]context.Context{
		"nobody": t.Context(), "no access": signedIn(t.Context(), "user", ""), "no account": signedIn(t.Context(), "", "access"),
	} {
		check(name, request(ctx, older, "tools/call", call("query")), http.StatusForbidden, "external_access_key_required")
	}
	for _, version := range protocols {
		single := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + call("query") + `}`
		for _, body := range []string{"[" + single + "]", " \t\r\n[" + single + "," + single + "]", "[]"} {
			check("batch in "+version, post(ctx, version, "tools/call", "query", body), http.StatusBadRequest, "batch_not_supported")
		}
		for _, method := range []string{"resources/list", "prompts/list", "logging/setLevel", "completion/complete", "made/up"} {
			if got := serve(t, s, request(ctx, version, method, `{"level":"info"}`)); got.Result.Content != nil || got.status == http.StatusOK && got.Error == nil {
				t.Errorf("%s in %q: %d %s", method, version, got.status, got.raw)
			}
		}
		// The library answers this one as an event stream, and ends it at once.
		w := httptest.NewRecorder()
		s.ServeHTTP(w, request(ctx, version, "subscriptions/listen", ""))
		if !strings.Contains(w.Body.String(), "-32601") && w.Code == http.StatusOK {
			t.Errorf("subscription in %q: %d %s", version, w.Code, w.Body)
		}
	}
	check("too large", post(ctx, older, "tools/call", "query", `{"x":"`+strings.Repeat("x", maxRequestBytes)+`"}`), http.StatusRequestEntityTooLarge, "request_too_large")
	check("no name", request(ctx, older, "tools/call", call("")), http.StatusOK, "the call names no tool")
	check("long name", request(ctx, older, "tools/call", call(strings.Repeat("x", maxToolName+1))), http.StatusOK, "the call names no tool")
	get := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/mcp", nil)
	check("no POST", get, http.StatusMethodNotAllowed, "")

	// Negative control: one message alone runs in every version.
	for i, version := range protocols {
		if got := serve(t, s, request(ctx, version, "tools/call", call("query"))); got.status != http.StatusOK || got.text() != "{}" || int(core.touched.Load()) != i+1 {
			t.Errorf("single call in %q: %d %s", version, got.status, got.raw)
		}
	}
}

func TestCallResults(t *testing.T) {
	var asked []tools.ReadRequest
	core := &fakeCore{}
	s := New(core, 8)
	for name, test := range map[string]struct {
		result agent.ToolRuntimeResult
		err    error
		text   string
		failed bool
	}{
		"own data":       {agent.ToolRuntimeResult{Outcome: agent.OutcomeSucceeded, Result: 1, Summary: `{"a":1}`, NoForeignText: true}, nil, `{"a":1}`, false},
		"foreign text":   {agent.ToolRuntimeResult{Outcome: agent.OutcomeSucceeded, Result: 1, Summary: `{"a":1}`}, nil, foreignTextNote + `{"a":1}`, false},
		"refusal":        {agent.ToolRuntimeResult{Outcome: agent.OutcomeBlocked, Summary: "Error: no right"}, errors.New("internal"), "Error: no right", true},
		"failure":        {agent.ToolRuntimeResult{Outcome: agent.OutcomeFailed, Summary: "Error: failed"}, errors.New("internal"), "Error: failed", true},
		"at the limit":   {agent.ToolRuntimeResult{Outcome: agent.OutcomeSucceeded, Summary: strings.Repeat("ä", maxResultChars)}, nil, strings.Repeat("ä", maxResultChars), false},
		"over the limit": {agent.ToolRuntimeResult{Outcome: agent.OutcomeSucceeded, Summary: strings.Repeat("ä", maxResultChars+1)}, nil, textTooLarge, true},
	} {
		core.read = func(_ context.Context, req tools.ReadRequest) (tools.ReadOutcome, error) {
			asked = append(asked, req)
			return tools.ReadOutcome{Result: test.result}, test.err
		}
		got := serve(t, s, request(signedIn(t.Context(), "user", "access"), older, "tools/call", `{"name":"query","arguments":{"a":1}}`))
		if got.text() != test.text || got.Result.IsError != test.failed {
			t.Errorf("%s: %.300s", name, got.raw)
		}
	}
	// The access is the session, and the server numbers the calls.
	numbers := map[string]bool{}
	for _, req := range asked {
		if req.UserID != "user" || req.Access != agent.ExternalAccess("access") || req.SessionID != "access" || req.CanAsk || req.IsAdmin || string(req.Args) != `{"a":1}` {
			t.Errorf("the core was asked %+v", req)
		}
		numbers[req.ToolCallID] = true
	}
	if len(numbers) != len(asked) || numbers[""] {
		t.Errorf("call numbers = %v", numbers)
	}
}

// A panic ends one call, not the server.
func TestCallPanics(t *testing.T) {
	core := &fakeCore{read: func(context.Context, tools.ReadRequest) (tools.ReadOutcome, error) { panic("synthetic secret") }}
	s := New(core, 1)
	for range 2 {
		got := serve(t, s, request(signedIn(t.Context(), "user", "access"), older, "tools/call", call("query")))
		if got.text() != textInternal || !got.Result.IsError {
			t.Errorf("answer = %s", got.raw)
		}
	}
}

// The end of a request reaches the work in every protocol version, and the
// place is free only after the work has ended.
func TestCancelledCallKeepsItsPlace(t *testing.T) {
	for _, version := range protocols {
		t.Run(version, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logged bytes.Buffer
				defer slog.SetDefault(slog.Default())
				slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
				var running atomic.Int32
				finish := make(chan struct{})
				core := &fakeCore{read: func(ctx context.Context, req tools.ReadRequest) (tools.ReadOutcome, error) {
					if req.ToolName == "quick" {
						return done("{}")
					}
					running.Add(1)
					<-ctx.Done()
					running.Add(10)
					<-finish
					return tools.ReadOutcome{}, ctx.Err()
				}}
				s := New(core, 1)
				ctx, cancel := context.WithCancel(signedIn(t.Context(), "a", "one"))
				var answered atomic.Bool
				go func() {
					serve(t, s, request(ctx, version, "tools/call", call("slow")))
					answered.Store(true)
				}()
				synctest.Wait()
				if running.Load() != 1 || answered.Load() {
					t.Fatalf("the call does not run: %d, %v", running.Load(), answered.Load())
				}
				cancel()
				synctest.Wait()
				if running.Load() != 11 || !answered.Load() {
					t.Errorf("after the end of the request: %d, answered %v", running.Load(), answered.Load())
				}
				if got := serve(t, s, request(signedIn(t.Context(), "b", "two"), version, "tools/call", call("quick"))); got.text() != textBusy {
					t.Errorf("the place was free too early: %s", got.raw)
				}
				time.Sleep(totalTime)
				synctest.Wait()
				if !strings.Contains(logged.String(), "still holds its place") || !strings.Contains(logged.String(), "slow") {
					t.Errorf("log = %s", logged.String())
				}
				close(finish)
				synctest.Wait()
				if got := serve(t, s, request(signedIn(t.Context(), "b", "two"), version, "tools/call", call("quick"))); got.text() != "{}" {
					t.Errorf("the place stays taken: %s", got.raw)
				}
			})
		})
	}
}

func TestCallHasATotalTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core := &fakeCore{read: func(ctx context.Context, _ tools.ReadRequest) (tools.ReadOutcome, error) {
			time.Sleep(2 * totalTime)
			return done("{}")
		}}
		start := time.Now()
		got := serve(t, New(core, 8), request(signedIn(t.Context(), "user", "access"), older, "tools/call", call("slow")))
		if got.text() != textTooLong || !got.Result.IsError || time.Since(start) != totalTime {
			t.Errorf("after %s: %s", time.Since(start), got.raw)
		}
		time.Sleep(2 * totalTime)
	})
}

// Many requests of one account leave room for another one, and the core never
// runs more of them than there are places.
func TestManyCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		running, most, alone, mostAlone := 0, 0, 0, 0
		core := &fakeCore{read: func(ctx context.Context, req tools.ReadRequest) (tools.ReadOutcome, error) {
			single := 0
			if strings.HasPrefix(req.ToolName, "alone") {
				single = 1
			}
			mu.Lock()
			running, alone = running+1, alone+single
			most, mostAlone = max(most, running), max(mostAlone, alone)
			mu.Unlock()
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
			}
			mu.Lock()
			running, alone = running-1, alone-single
			mu.Unlock()
			return done("{}")
		}}
		s := New(core, 8)
		answers := map[string]int{}
		var wg sync.WaitGroup
		start := func(i int) {
			tool := "query"
			if i%4 == 0 {
				tool = "alone"
			}
			wg.Go(func() {
				ctx := signedIn(t.Context(), "a", fmt.Sprint("access", i%3))
				if i%5 == 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Second)
					defer cancel()
				}
				got := serve(t, s, request(ctx, older, "tools/call", call(tool)))
				mu.Lock()
				answers[got.text()]++
				mu.Unlock()
			})
		}
		// Most calls are turned away at once. Two that run alone come first, so that
		// they are always among the accepted ones.
		start(4)
		start(8)
		synctest.Wait()
		for i := range 40 {
			if i != 4 && i != 8 {
				start(i)
			}
		}
		synctest.Wait()
		began := time.Now()
		if got := serve(t, s, request(signedIn(t.Context(), "b", "other"), older, "tools/call", call("query"))); got.text() != "{}" || time.Since(began) > 3*time.Second {
			t.Errorf("the other account waited %s: %s", time.Since(began), got.raw)
		}
		wg.Wait()
		if most > 3 || mostAlone != 1 || answers[textBusy] == 0 || answers["{}"] == 0 {
			t.Errorf("at most %d at once, %d of them alone, answers %v", most, mostAlone, answers)
		}
	})
}

func TestWorkshopRepliesKeepWholeEntries(t *testing.T) {
	entry := strings.Repeat("ü", maxResultChars/2)
	core := &fakeCore{read: func(context.Context, tools.ReadRequest) (tools.ReadOutcome, error) {
		return done(`{"entries":["` + entry + `","` + entry + `"],"count":2,"total":5,"offset":3,"revision":"7"}`)
	}}
	s := New(core, 1)
	read := func() reply {
		return serve(t, s, request(signedIn(t.Context(), "user", "access"), older, "tools/call", call("workshop_parts")))
	}
	got := read()
	var page struct {
		Entries  []string
		Count    int
		Next     int `json:"next_offset"`
		Revision string
	}
	if got.Result.IsError || json.Unmarshal([]byte(got.text()), &page) != nil || len(page.Entries) != 1 || page.Entries[0] != entry || page.Count != 1 || page.Next != 4 || page.Revision != "7" {
		t.Fatalf("shortened page: %.160s", got.raw)
	}
	entry += entry
	if got := read(); !got.Result.IsError || got.text() != textTooLarge {
		t.Fatalf("oversized entry: %.160s", got.raw)
	}
}
