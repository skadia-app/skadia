package eval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

func isochroneRuntime(ring orb.Ring, truncated bool) *tools.AgentToolRuntime {
	runtime := productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings())
	runtime.Deps.Isochrone = func(_ context.Context, req routing.IsochroneRequest) (*routing.Isochrone, error) {
		return &routing.Isochrone{Bands: []routing.IsochroneBand{{Minutes: req.Minutes[0], Ring: ring}}, Truncated: truncated}, nil
	}
	return runtime
}

// The smallest reply budget holds the whole result, never the size alone.
func TestIsochroneReplyBudget(t *testing.T) {
	triangle := orb.Ring{{8, 47}, {8.1, 47}, {8, 47.1}, {8, 47}}
	for name, tc := range map[string]struct {
		ring orb.Ring
		want string
	}{
		"area":           {triangle, `"status":"ok"`},
		"no area":        {nil, `"area_km2":null`},
		"not measurable": {orb.Ring{{0, 0}, {2, 2}, {2, 0}, {0, 1}, {0, 0}}, `"status":"not_measurable"`},
	} {
		reply, event := activityReply(t, isochroneRuntime(tc.ring, true), harnessUserID, "get_isochrone", `{"lat":47,"lng":8,"time_minutes":180}`, 1)
		if event.Outcome != agent.OutcomeSucceeded || utf8.RuneCountInString(reply) > 200 {
			t.Errorf("%s: %s", name, reply)
		}
		for _, part := range []string{tc.want, `"area_km2":`, `"profile":"hiking"`, `"time_minutes":180`, `"truncated":true`} {
			if !strings.Contains(reply, part) {
				t.Errorf("%s: %s is missing in %s", name, part, reply)
			}
		}
	}
}

// The definition and its companions need a little more than the smallest
// window. There the tool is reported as not loaded, just above it both
// results of a repeated call stay complete.
func TestIsochroneTinyWindow(t *testing.T) {
	triangle := orb.Ring{{8, 47}, {8.1, 47}, {8, 47.1}, {8, 47}}
	load := []scriptedCall{{agent.MetaToolLoadTools, json.RawMessage(`{"names":["get_isochrone"]}`)}}
	call := func(minutes string) []scriptedCall {
		return []scriptedCall{{"get_isochrone", json.RawMessage(`{"lat":47,"lng":8,"time_minutes":` + minutes + `}`)}}
	}
	for _, locale := range model.SupportedUserLocales {
		requests := func(window int, script ...[]scriptedCall) []modelRequest {
			m := newScriptedModel(script, "…")
			conn := titleConnection
			conn.ContextWindow = window
			a := agent.New(agent.Config{
				LLMResolver: harnessResolver(conn), ProfileStore: fixtureProfileStore{setting: profileSetting("tiny")},
				Skills: loadHarnessSkills(t), Tools: isochroneRuntime(triangle, false), StreamChat: m.stream, Now: scenarioDay,
			})
			err := a.Stream(t.Context(), agent.ChatRequest{UserID: harnessUserID, SessionID: uuid.NewString(), MessageID: "m", Message: "47, 8: 30 min?", Locale: locale}, &captureSink{})
			if err != nil || !m.completed() || len(m.requests) <= len(script) {
				t.Fatalf("%s: %d requests, missing %v, %v", locale, len(m.requests), m.missing, err)
			}
			return m.requests
		}
		smallest := requests(presetContextWindow(t, "tiny"), load)
		if got := lastCatalogResult(t, smallest[1]); !strings.Contains(got, `"not_loaded_for_budget":["get_isochrone"`) {
			t.Errorf("%s: smallest window: %s", locale, got)
		}
		last := requests(4500, load, call("30"), call("60"))[3].Results
		for i, minutes := range []string{`"time_minutes":30`, `"time_minutes":60`} {
			result := last[len(last)-2+i]
			if !strings.Contains(result, minutes) || !strings.Contains(result, `"area_km2":`) || !strings.Contains(result, `"status":"ok"`) {
				t.Errorf("%s: result %d is %s", locale, i, result)
			}
		}
	}
}
