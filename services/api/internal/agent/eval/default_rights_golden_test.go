package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
)

// The files under testdata/default_rights pin what the model is offered while
// the user has not switched any data area off: the tool catalog, the first
// request of a turn and the capability manifest. A deliberate change of the
// tool offer regenerates them with -update.
var update = flag.Bool("update", false, "rewrite the files under testdata/default_rights")

const defaultRightsDir = "testdata/default_rights"

func compareGolden(t *testing.T, name string, got any) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(got); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(defaultRightsDir, name)
	if *update {
		if err := os.MkdirAll(defaultRightsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(want, buf.Bytes()) {
		return
	}
	wantLines, gotLines := strings.Split(string(want), "\n"), strings.Split(buf.String(), "\n")
	for i := range max(len(wantLines), len(gotLines)) {
		w, g := "<end>", "<end>"
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			t.Errorf("%s differs at line %d\n got: %s\nwant: %s\nAfter a deliberate change of the tool offer run: go test ./internal/agent/eval -run TestDefaultRights -update", path, i+1, g, w)
			return
		}
	}
}

// writeSettings are the default rights with the write settings a user can
// have, by name.
func writeSettings(reg *tools.Registry) map[string]agent.AccessSettings {
	all := writeToolNames(reg)
	with := func(enabled bool, names ...string) agent.AccessSettings {
		settings := agent.DefaultAccessSettings()
		settings.WriteEnabled, settings.AllowedWriteTools = enabled, names
		return settings
	}
	return map[string]agent.AccessSettings{
		"writes_off":           with(false),
		"writes_off_with_list": with(false, all...),
		"writes_on_none":       with(true),
		"writes_on_some":       with(true, "bulk_tag_activities", "create_tag", "save_planned_route"),
		"writes_on_all":        with(true, all...),
	}
}

func productionRuntime(reg *tools.Registry, settings agent.AccessSettings) *tools.AgentToolRuntime {
	return tools.NewAgentToolRuntime(tools.NewGateway(reg, &tools.Deps{Access: fixedAccess(settings)}))
}

var largeProfile = agent.ProfileResolution{BudgetProfile: "large", CapabilityProfile: "large"}

func TestDefaultRightsCatalog(t *testing.T) {
	reg := newFixtureRegistry()
	type toolEntry struct {
		Area     string   `json:"area"`
		Summary  string   `json:"summary"`
		Write    bool     `json:"write,omitempty"`
		Preview  bool     `json:"preview,omitempty"`
		NoReplay bool     `json:"no_replay,omitempty"`
		Requires []string `json:"requires,omitempty"`
	}
	type catalogCase struct {
		Visible        []string          `json:"visible"`
		Unavailable    map[string]string `json:"unavailable"`
		DisabledWrites int               `json:"disabled_writes"`
	}
	out := struct {
		Areas        []agent.ToolArea       `json:"areas"`
		Tools        map[string]toolEntry   `json:"tools"`
		ReadTools    []string               `json:"read_tools"`
		PreviewTools []string               `json:"preview_tools"`
		Cases        map[string]catalogCase `json:"cases"`
	}{Tools: map[string]toolEntry{}, Cases: map[string]catalogCase{}}
	for name, settings := range writeSettings(reg) {
		runtime := productionRuntime(reg, settings)
		for _, isAdmin := range []bool{false, true} {
			for _, sql := range []bool{false, true} {
				catalog := runtime.ToolCatalog(t.Context(), agent.ToolCatalogRequest{Profile: largeProfile, UserID: harnessUserID, IsAdmin: isAdmin, SQLEnabled: sql})
				entry := catalogCase{Visible: []string{}, Unavailable: catalog.Unavailable, DisabledWrites: catalog.DisabledWrites}
				for _, info := range catalog.Visible {
					entry.Visible = append(entry.Visible, info.Name)
					out.Tools[info.Name] = toolEntry{info.Area, info.Summary, info.Write, info.Preview, info.NoReplay, info.Requires}
				}
				out.Cases[fmt.Sprintf("%s admin=%t sql=%t", name, isAdmin, sql)] = entry
				out.Areas = catalog.Areas
				out.ReadTools, out.PreviewTools = trueKeys(catalog.ReadTools), trueKeys(catalog.PreviewTools)
			}
		}
	}
	compareGolden(t, "catalog.json", out)
}

func trueKeys(set map[string]bool) []string {
	out := []string{}
	for name, ok := range set {
		if ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// TestDefaultRightsFirstRequest pins the first model request of a turn in
// every exposure mode. Definitions equal to the ones in tool_definitions.json
// are listed by name; everything else is written out.
func TestDefaultRightsFirstRequest(t *testing.T) {
	reg := newFixtureRegistry()
	settings := writeSettings(reg)
	definitions := map[string]llmwire.ToolDefinition{}
	for _, def := range firstRequest(t, reg, agent.ExposureFull, settings["writes_on_all"]).Tools {
		definitions[def.Name] = def
	}
	compareGolden(t, "tool_definitions.json", definitions)

	for _, mode := range []string{agent.ExposureFull, agent.ExposureIndex, agent.ExposureDomains} {
		for _, writes := range []string{"writes_off", "writes_on_all"} {
			req := firstRequest(t, reg, mode, settings[writes])
			offer := make([]any, 0, len(req.Tools))
			for _, def := range req.Tools {
				known, _ := json.Marshal(definitions[def.Name])
				if raw, _ := json.Marshal(def); bytes.Equal(raw, known) {
					offer = append(offer, def.Name)
				} else {
					offer = append(offer, def)
				}
			}
			system := req.Messages[0]
			rest := req
			rest.Messages, rest.Tools = req.Messages[1:], nil
			compareGolden(t, "first_request_"+mode+"_"+writes+".json", struct {
				System       []string            `json:"system_stable"`
				SystemSuffix []string            `json:"system_per_turn"`
				Tools        []any               `json:"tools"`
				Rest         llmwire.ChatRequest `json:"rest"`
			}{
				strings.Split(system.Content[:system.StablePrefixLen], "\n"),
				strings.Split(system.Content[system.StablePrefixLen:], "\n"),
				offer, rest,
			})
		}
	}
}

// firstRequest runs a turn through the agent with the production tool runtime
// and returns the first request sent to the model.
func firstRequest(t *testing.T, reg *tools.Registry, mode string, settings agent.AccessSettings) llmwire.ChatRequest {
	return profileRequest(t, reg, mode, settings, "large", "", 1_000_000)
}

func TestWorkshopKeepsSmallRequestsUnchanged(t *testing.T) {
	full, previous := newFixtureRegistry(), tools.NewRegistry()
	for _, name := range full.Names() {
		if !agent.IsWorkshopRead(name) {
			tool, _ := full.Get(name)
			previous.Register(tool)
		}
	}
	for _, tc := range []struct {
		base, capability string
		window           int
	}{{"tiny", "", 1_000_000}, {"small", "", 1_000_000}, {"custom", "small", 1_000_000}, {"custom", "large", 12000}} {
		for _, mode := range []string{"auto", agent.ExposureDomains} {
			request := func(reg *tools.Registry) []byte {
				raw, err := json.Marshal(profileRequest(t, reg, mode, agent.DefaultAccessSettings(), tc.base, tc.capability, tc.window))
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			if !bytes.Equal(request(full), request(previous)) {
				t.Errorf("workshop changed first request for %+v in %s", tc, mode)
			}
		}
	}
}

func profileRequest(t *testing.T, reg *tools.Registry, mode string, settings agent.AccessSettings, base, capability string, window int) llmwire.ChatRequest {
	t.Helper()
	runtime := productionRuntime(reg, settings)
	setting, _ := json.Marshal(map[string]any{"base_profile": base, "capability_profile": capability, "overrides": map[string]any{"tool_exposure": mode}})
	var first llmwire.ChatRequest
	a := agent.New(agent.Config{
		LLMResolver:  harnessResolver(harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: window}),
		ProfileStore: fixtureProfileStore{setting: setting},
		Skills:       loadHarnessSkills(t),
		Tools:        runtime,
		Now:          func() time.Time { return time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC) },
		StreamChat: func(_ context.Context, _ agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
			if len(first.Messages) == 0 {
				first = params
			}
			return &sliceStream{events: []llmwire.ChatStreamEvent{{Delta: "ok", FinishReason: "stop"}}}
		},
	})
	request := agent.ChatRequest{
		UserID: harnessUserID, SessionID: harnessSessionID, MessageID: "m", Locale: "en", AccountZone: new("UTC"),
		Message: "What did I ride last week?", PreviousTurnTools: []string{"query_activities"},
	}
	if err := a.Stream(t.Context(), request, &captureSink{}); err != nil {
		t.Fatalf("%s: %v", mode, err)
	}
	if len(first.Messages) == 0 || first.Messages[0].Role != "system" {
		t.Fatalf("%s: no system message captured", mode)
	}
	return first
}

func TestDefaultRightsManifest(t *testing.T) {
	reg := newFixtureRegistry()
	out := map[string]any{}
	for name, settings := range writeSettings(reg) {
		runtime := productionRuntime(reg, settings)
		result, err := runtime.Execute(agent.WithProfileResolution(t.Context(), largeProfile), agent.ToolRuntimeRequest{
			UserID: harnessUserID, SessionID: harnessSessionID, ToolCallID: "c1",
			ToolName: "get_agent_capability_manifest", Args: json.RawMessage(`{}`),
		}, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = result.Result
	}
	// The manifest lists write tools whatever the write settings are.
	for name := range out {
		a, _ := json.Marshal(out[name])
		b, _ := json.Marshal(out["writes_on_all"])
		if !bytes.Equal(a, b) {
			t.Errorf("manifest depends on the write settings: %s", name)
		}
	}
	compareGolden(t, "manifest.json", out["writes_on_all"])
}
