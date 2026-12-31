package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	agenttools "github.com/skadia-app/skadia/services/api/internal/agent/tools"
)

const (
	agentRoutesPath     = "testdata/agent_routes.txt"
	agentRoutesOpenPath = "testdata/agent_routes_open.txt"
	agentRoutesHelp     = `How do agents reach this route? Write it, indented, below its answer in ` + agentRoutesPath + `:

  tool <name>        a tool of the assistant delivers or changes its data
  query <table>      the free queries read its data from this table
  none <reason>      deliberately not offered to agents
  planned <topic>    a planned package or topic brings it

Add a new answer line if none fits. "open" is only for the routes in
` + agentRoutesOpenPath + `, a list that must not grow; a renamed route is renamed there too.`
)

// TestAgentRoutes asks of every route outside the administration how agents
// reach it. TestRouteList keeps the list of the routes itself.
func TestAgentRoutes(t *testing.T) {
	registry := agenttools.NewRegistry()
	agenttools.RegisterAll(registry)
	for _, problem := range agentRouteProblems(readModeFile(t, agentRoutesPath), readModeFile(t, agentRoutesOpenPath),
		readModeRoutes(t), registry.Names(), slices.Collect(maps.Keys(agent.TableWhitelist))) {
		t.Error(problem)
	}
	if t.Failed() {
		t.Log(agentRoutesHelp)
	}
}

// agentRouteProblems checks the answers, and open as the list of the routes
// that may be open.
func agentRouteProblems(answers, open string, routes modeRoutes, tools, tables []string) []string {
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	mayBeOpen := map[string]bool{}
	for line := range strings.Lines(open) {
		if route := strings.Join(strings.Fields(line), " "); route != "" && !strings.HasPrefix(route, "#") {
			mayBeOpen[route] = true
		}
	}

	answered := map[string]string{} // the kind of the answer of each route
	kind, used, n := "", true, 0
	for line := range strings.Lines(answers) {
		n++
		text := strings.TrimSpace(line)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if strings.TrimLeft(line, " \t") == line {
			if !used {
				bad("%s:%d: the answer above has no route", agentRoutesPath, n)
			}
			var detail string
			kind, detail, _ = strings.Cut(text, " ")
			used = false
			names := map[string][]string{"tool": tools, "query": tables}[kind]
			switch kind {
			case "tool", "query":
				what := map[string]string{"tool": "tool", "query": "table of the free queries"}[kind]
				for name := range strings.SplitSeq(detail, ",") {
					name = strings.TrimSpace(name)
					switch {
					case name == "run_sql":
						bad("%s:%d: run_sql is the way to the free queries; write \"query\" and the tables", agentRoutesPath, n)
					case !slices.Contains(names, name):
						bad("%s:%d: there is no %s %q", agentRoutesPath, n, what, name)
					}
				}
			case "none", "planned":
				if len(detail) < 10 {
					bad("%s:%d: %q needs a reason or a topic", agentRoutesPath, n, kind)
				}
			case "open":
			default:
				bad("%s:%d: unknown answer %q", agentRoutesPath, n, kind)
			}
			continue
		}
		route := strings.Join(strings.Fields(text), " ")
		used = true
		access, exists := routes[route]
		switch {
		case !exists:
			bad("%s:%d: %s is no route any more; delete the line", agentRoutesPath, n, route)
		case strings.HasPrefix(access, "admin"):
			bad("%s:%d: %s belongs to the administration, which needs no answer; delete the line", agentRoutesPath, n, route)
		case answered[route] != "":
			bad("%s:%d: %s has two answers", agentRoutesPath, n, route)
		case kind == "open" && !mayBeOpen[route]:
			bad("%s:%d: %s may not be \"open\"; name a tool, a table, a reason or what is planned", agentRoutesPath, n, route)
		}
		answered[route] = kind
	}
	if !used {
		bad("%s: the last answer has no route", agentRoutesPath)
	}

	for _, route := range slices.Sorted(maps.Keys(routes)) {
		if !strings.HasPrefix(routes[route], "admin") && answered[route] == "" {
			bad("%s has no answer in %s", route, agentRoutesPath)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(mayBeOpen)) {
		switch _, exists := routes[route]; {
		case !exists:
			bad("%s is no route any more; delete it from %s", route, agentRoutesOpenPath)
		case answered[route] != "" && answered[route] != "open":
			bad("%s is not open any more; delete it from %s", route, agentRoutesOpenPath)
		}
	}
	return problems
}

func TestAgentRouteProblems(t *testing.T) {
	routes := modeRoutes{"GET /a": "required", "GET /b": "none", "GET /old": "required", "GET /admin": "admin", "PUT /admin": "admin+session"}
	const rest = "\nquery trips\n  GET /b\nopen\n  GET /old\n"
	for _, c := range []struct {
		name, answers, open string
		want                string // part of the only problem, "" for none
	}{
		{"tool", "tool list, show\n  GET    /a" + rest, "GET /old", ""},
		{"none", "none it is a health check\n  GET /a" + rest, "GET /old", ""},
		{"planned", "planned reading the workshop\n  GET /a" + rest, "# comment\nGET    /old\n", ""},
		{"new route without an answer", rest, "GET /old", "GET /a has no answer"},
		{"new route that is open", "open\n  GET /a" + rest, "GET /old", `GET /a may not be "open"`},
		{"route struck from the open list", "tool list\n  GET /a" + rest, "", `GET /old may not be "open"`},
		{"answered route still in the open list", "tool list\n  GET /a" + rest, "GET /a\nGET /old", "GET /a is not open any more"},
		{"unknown tool", "tool list, shwo\n  GET /a" + rest, "GET /old", `there is no tool "shwo"`},
		{"no tool", "tool\n  GET /a" + rest, "GET /old", `there is no tool ""`},
		{"unknown table", "query trips, users\n  GET /a" + rest, "GET /old", `there is no table of the free queries "users"`},
		{"tool as a table", "query list\n  GET /a" + rest, "GET /old", `there is no table of the free queries "list"`},
		{"no reason", "none\n  GET /a" + rest, "GET /old", `"none" needs a reason`},
		{"no topic", "planned soon\n  GET /a" + rest, "GET /old", `"planned" needs a reason or a topic`},
		{"unknown answer", "maybe later\n  GET /a" + rest, "GET /old", `unknown answer "maybe"`},
		{"entry without a route", "tool list\n  GET /a\n  GET /gone" + rest, "GET /old", "GET /gone is no route any more"},
		{"open list without a route", "tool list\n  GET /a" + rest, "GET /old\nGET /gone", "GET /gone is no route any more"},
		{"lost line of an open route", "tool list\n  GET /a\nquery trips\n  GET /b\n", "GET /old", "GET /old has no answer"},
		{"free queries as a tool", "tool run_sql\n  GET /a" + rest, "GET /old", "run_sql is the way to the free queries"},
		{"answer without a route", "tool list\n  GET /a\ntool show" + rest, "GET /old", "has no route"},
		{"last answer without a route", "tool list\n  GET /a" + rest + "tool show\n", "GET /old", "the last answer has no route"},
		{"two answers", "tool list\n  GET /a\n  GET /b" + rest, "GET /old", "GET /b has two answers"},
		{"no answer above", "  GET /a" + rest, "GET /old", "GET /a has no answer"},
		{"administration", "tool list\n  GET /a\n  GET /admin" + rest, "GET /old", "belongs to the administration"},
	} {
		t.Run(c.name, func(t *testing.T) {
			problems := agentRouteProblems(c.answers, c.open, routes, []string{"list", "run_sql", "show"}, []string{"trips"})
			if c.want == "" && len(problems) > 0 || c.want != "" && (len(problems) != 1 || !strings.Contains(problems[0], c.want)) {
				t.Errorf("got %q, want one problem with %q", problems, c.want)
			}
		})
	}
}
