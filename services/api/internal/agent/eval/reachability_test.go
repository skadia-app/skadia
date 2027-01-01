package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
)

// reachabilityMessages carry no keyword for the write tool the test loads.
var reachabilityMessages = []string{
	"Hallo, was geht?",
	"Hello there",
	"Bonjour, ça va ?",
	"Ciao, come va?",
	"Hola, ¿qué tal?",
	"xq zz 42",
}

// TestReachableToolsIndependentOfMessage checks that every tool visible to
// the user is reachable in every exposure mode, whatever the message says:
// offered directly (full), listed in the tool directory (index) or in a listed
// area (domains), and loadable and callable through load_tools.
func TestReachableToolsIndependentOfMessage(t *testing.T) {
	reg := newFixtureRegistry()
	access := allWrites(reg)
	catalog := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), IsAdmin: true, SQLEnabled: true}, agent.NewAccessRights(access), nil)
	if len(catalog.Visible) == 0 {
		t.Fatal("empty catalog")
	}
	const target = "update_gear_metadata"
	targetArgs := json.RawMessage(`{"gear_id":"11111111-1111-1111-1111-000000000001","fields":{"name":"Aero One"}}`)

	for _, mode := range []string{agent.ExposureFull, agent.ExposureIndex, agent.ExposureDomains} {
		for _, message := range reachabilityMessages {
			name := fmt.Sprintf("%s/%s", mode, message)
			setting, _ := json.Marshal(map[string]any{"base_profile": "custom", "overrides": map[string]any{"tool_exposure": mode, "max_tools": 6}})
			var first llmwire.ChatRequest
			calls := 0
			stream := func(_ context.Context, _ agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
				calls++
				offered := map[string]bool{}
				for _, def := range params.Tools {
					offered[def.Name] = true
				}
				if calls == 1 {
					first = params
				}
				var call llmwire.ToolCallDelta
				switch {
				case offered[target] && calls <= 3:
					call = llmwire.ToolCallDelta{ID: fmt.Sprintf("c%d", calls), Name: target, Args: string(targetArgs)}
				case offered[agent.MetaToolLoadTools] && calls == 1:
					call = llmwire.ToolCallDelta{ID: "c1", Name: agent.MetaToolLoadTools, Args: `{"names":["` + target + `"]}`}
				default:
					return &sliceStream{events: []llmwire.ChatStreamEvent{{Delta: "ok", FinishReason: "stop"}}}
				}
				return &sliceStream{events: []llmwire.ChatStreamEvent{{ToolCalls: []llmwire.ToolCallDelta{call}, FinishReason: "tool_calls"}}}
			}
			runtime := newFixtureToolRuntime(reg, nil)
			run := harnessRun{
				Connection:  harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: 1_000_000},
				ProfileJSON: setting,
				Access:      access,
				IsAdmin:     true,
				Skills:      loadHarnessSkills(t),
				Runtime:     runtime,
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := newHarnessAgent(run, stream).Stream(ctx, agent.ChatRequest{UserID: "u", SessionID: "s", MessageID: "m", Message: message}, &captureSink{})
			cancel()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if len(first.Messages) == 0 {
				t.Fatalf("%s: model not called", name)
			}
			system := first.Messages[0].Content
			offered := []string{}
			for _, def := range first.Tools {
				offered = append(offered, def.Name)
			}
			for _, info := range catalog.Visible {
				switch mode {
				case agent.ExposureFull:
					if !slices.Contains(offered, info.Name) {
						t.Errorf("%s: %s not offered", name, info.Name)
					}
				case agent.ExposureIndex:
					if !slices.Contains(offered, info.Name) && !strings.Contains(system, "- "+info.Name+" ") && !strings.Contains(system, "- "+info.Name+":") {
						t.Errorf("%s: %s neither offered nor in the tool directory", name, info.Name)
					}
				case agent.ExposureDomains:
					if !slices.Contains(offered, info.Name) && !strings.Contains(system, "- "+info.Area+": ") {
						t.Errorf("%s: area %s of %s not in the area directory", name, info.Area, info.Name)
					}
				}
			}
			if mode != agent.ExposureFull && !slices.Contains(offered, agent.MetaToolLoadTools) {
				t.Errorf("%s: load_tools not offered", name)
			}
			admitted := false
			for _, call := range runtime.calls {
				admitted = admitted || (call.Tool == target && call.Admitted)
			}
			if !admitted {
				t.Errorf("%s: write tool %s was not executed (calls %+v)", name, target, runtime.calls)
			}
		}
	}
}

// TestToolGroupsLoadUnderEveryPresetMaxTools checks that every visible tool
// with Requires can be loaded together with its Requires through load_tools
// in index and domains mode under the max_tools of every budget preset, even
// when the group is larger than max_tools.
func TestToolGroupsLoadUnderEveryPresetMaxTools(t *testing.T) {
	reg := newFixtureRegistry()
	access := allWrites(reg)
	catalog := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), IsAdmin: true, SQLEnabled: true}, agent.NewAccessRights(access), nil)
	groups := 0
	for _, info := range catalog.Visible {
		if len(info.Requires) == 0 {
			continue
		}
		groups++
		for _, maxTools := range []int{4, 6, 10, 20} {
			for _, mode := range []string{agent.ExposureIndex, agent.ExposureDomains} {
				name := fmt.Sprintf("%s/max_tools=%d/%s", info.Name, maxTools, mode)
				setting, _ := json.Marshal(map[string]any{"base_profile": "custom", "overrides": map[string]any{"tool_exposure": mode, "max_tools": maxTools}})
				var second []string
				calls := 0
				stream := func(_ context.Context, _ agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
					calls++
					if calls == 1 {
						call := llmwire.ToolCallDelta{ID: "c1", Name: agent.MetaToolLoadTools, Args: `{"names":["` + info.Name + `"]}`}
						return &sliceStream{events: []llmwire.ChatStreamEvent{{ToolCalls: []llmwire.ToolCallDelta{call}, FinishReason: "tool_calls"}}}
					}
					if calls == 2 {
						for _, def := range params.Tools {
							second = append(second, def.Name)
						}
					}
					return &sliceStream{events: []llmwire.ChatStreamEvent{{Delta: "ok", FinishReason: "stop"}}}
				}
				run := harnessRun{
					Connection:  harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: 1_000_000},
					ProfileJSON: setting,
					Access:      access,
					IsAdmin:     true,
					Skills:      loadHarnessSkills(t),
					Runtime:     newFixtureToolRuntime(reg, nil),
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				err := newHarnessAgent(run, stream).Stream(ctx, agent.ChatRequest{UserID: "u", SessionID: "s", MessageID: "m", Message: "x"}, &captureSink{})
				cancel()
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				for _, want := range append([]string{info.Name}, info.Requires...) {
					if !slices.Contains(second, want) {
						t.Errorf("%s: %s not offered after load_tools (offer %v)", name, want, second)
					}
				}
			}
		}
	}
	if groups == 0 {
		t.Fatal("no tool with Requires in the catalog")
	}
}

// TestFollowUpWriteToolsAreRegisteredWrites checks the follow-up lists against
// the registry: known areas, registered tools, and only tools that change
// data.
func TestFollowUpWriteToolsAreRegisteredWrites(t *testing.T) {
	reg := newFixtureRegistry()
	runtime := newFixtureToolRuntime(reg, nil)
	runtime.setAccess(allWrites(reg))
	catalog := runtime.ToolCatalog(context.Background(), agent.ToolCatalogRequest{})
	areas := map[string]bool{}
	for _, area := range catalog.Areas {
		areas[area.Name] = true
	}
	writes := map[string]bool{}
	for _, info := range catalog.Visible {
		writes[info.Name] = info.Write
	}
	lists := agent.FollowUpWriteTools()
	if len(lists) == 0 {
		t.Fatal("no follow-up write tools")
	}
	for area, names := range lists {
		if !areas[area] {
			t.Errorf("follow-up list for unknown area %q", area)
		}
		if len(names) == 0 || len(names) > 3 {
			t.Errorf("area %s: %d follow-up write tools, want 1 to 3", area, len(names))
		}
		for _, name := range names {
			if isWrite, ok := writes[name]; !ok || !isWrite {
				t.Errorf("area %s: %q is not a registered write tool", area, name)
			}
		}
	}
}

// TestEntityReadToolsMatchResolveEntity checks the entity lists against the
// registry: entity types resolve_entity accepts and registered read tools.
func TestEntityReadToolsMatchResolveEntity(t *testing.T) {
	reg := newFixtureRegistry()
	resolve, ok := reg.Get("resolve_entity")
	if !ok {
		t.Fatal("resolve_entity not registered")
	}
	var schema struct {
		Properties struct {
			EntityType struct {
				Enum []string `json:"enum"`
			} `json:"entity_type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(resolve.InputSchema, &schema); err != nil || len(schema.Properties.EntityType.Enum) == 0 {
		t.Fatalf("resolve_entity schema without entity types: %v", err)
	}
	for entity, names := range agent.EntityReadTools() {
		if !slices.Contains(schema.Properties.EntityType.Enum, entity) {
			t.Errorf("entity type %q is not accepted by resolve_entity", entity)
		}
		for _, name := range names {
			tool, ok := reg.Get(name)
			if !ok || tool.Permission != tools.PermissionRead {
				t.Errorf("entity %s: %q is not a registered read tool", entity, name)
			}
		}
	}
}
