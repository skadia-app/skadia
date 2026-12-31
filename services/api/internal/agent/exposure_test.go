package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// testCatalog builds a catalog of read tools per area plus some write tools,
// each definition padded to roughly defBytes bytes.
func testCatalog(defBytes int) ToolCatalog {
	catalog := ToolCatalog{Unavailable: map[string]string{"run_sql": ToolUnavailableDisabledByUser}, DisabledWrites: 2}
	for _, area := range []string{"activities", "gear", "routing", "other"} {
		catalog.Areas = append(catalog.Areas, ToolArea{Name: area, Description: area + " tools"})
	}
	add := func(name, area string, write bool, requires ...string) {
		desc := name + " does things. " + strings.Repeat("x", defBytes)
		catalog.Visible = append(catalog.Visible, ToolInfo{
			Name: name, Area: area, Summary: name + " does things.", Write: write, Requires: requires,
			Definition: llmwire.ToolDefinition{Name: name, Description: desc, InputSchema: json.RawMessage(`{"type":"object"}`)},
		})
	}
	add("resolve_entity", "other", false)
	for i := range 8 {
		add(fmt.Sprintf("activity_read_%d", i), "activities", false)
		add(fmt.Sprintf("gear_read_%d", i), "gear", false)
	}
	add("preview_activity_selection", "activities", false)
	add("bulk_tag_activities", "activities", true, "preview_activity_selection")
	add("update_gear_metadata", "gear", true)
	slices.SortFunc(catalog.Visible, func(a, b ToolInfo) int { return strings.Compare(a.Name, b.Name) })
	return catalog
}

func testProfile(maxTools int) *ModelProfile {
	p := defaultProfiles["small"]
	p.MaxTools = maxTools
	p.FewShotCount = 0
	return &p
}

func TestSelectExposureFollowsBudgetEquation(t *testing.T) {
	catalog := testCatalog(1200)
	base := strings.Repeat("rule ", 100)
	profile := testProfile(10)

	full, err := selectExposure(catalog, nil, profile, 64000, base, TurnContext{}, FirstStepTool)
	if err != nil || full.mode != ExposureFull {
		t.Fatalf("64k: mode %v err %v, want full", full, err)
	}
	if full.forceFirstTool {
		t.Error("full mode must not force a first tool call")
	}
	if len(full.allowedNames()) != len(catalog.Visible) {
		t.Errorf("full offers %d of %d visible tools", len(full.allowedNames()), len(catalog.Visible))
	}

	index, err := selectExposure(catalog, nil, profile, 12000, base, TurnContext{}, FirstStepTool)
	if err != nil || index.mode != ExposureIndex {
		t.Fatalf("12k: mode %+v err %v, want index", index, err)
	}
	// Each mode's requirement equals F + P_min + R + V.
	want := index.requiredTokens(ExposureIndex, FirstStepTool)
	if want > 12000 {
		t.Errorf("index requires %d > window", want)
	}
	if full.requiredTokens(ExposureFull, FirstStepNone) <= 12000 {
		t.Error("full should not fit 12000")
	}

	_, err = selectExposure(catalog, nil, profile, 1500, base, TurnContext{}, FirstStepTool)
	var tooSmall *ContextWindowTooSmallError
	if !errors.As(err, &tooSmall) || tooSmall.Configured != 1500 || tooSmall.Required <= 1500 {
		t.Fatalf("1500: err %v, want ContextWindowTooSmallError", err)
	}
}

func TestSelectExposureExplicitModeFallsBackToAuto(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(10)
	profile.ToolExposure = ExposureFull
	state, err := selectExposure(catalog, nil, profile, 12000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	if state.mode == ExposureFull || state.reason != "profile_setting_does_not_fit" {
		t.Errorf("mode %s reason %s, want auto fallback with reason", state.mode, state.reason)
	}
	profile.ToolExposure = ExposureDomains
	state, err = selectExposure(catalog, nil, profile, 64000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureDomains || state.reason != "profile_setting" {
		t.Errorf("explicit domains: %+v %v", state, err)
	}
}

func TestPreselectOrderAndWriteRule(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(6)
	state, err := selectExposure(catalog, nil, profile, 12000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode == ExposureFull {
		t.Fatalf("want index/domains, got %+v %v", state, err)
	}
	state.preselect(preselection{
		PreviousTurn: []string{"bulk_tag_activities", "gear_read_1"},
		CoreFill:     []string{"activity_read_0", "update_gear_metadata", "activity_read_1", "activity_read_2", "activity_read_3"},
	})
	got := state.allowedNames()
	if got[0] != "resolve_entity" {
		t.Errorf("basic kit first, got %v", got)
	}
	for _, name := range []string{"bulk_tag_activities", "preview_activity_selection"} {
		if state.source[name] != ToolSourcePreviousTurn {
			t.Errorf("%s source %q, want previous_turn (with Requires)", name, state.source[name])
		}
	}
	if state.source["gear_read_1"] != ToolSourcePreviousTurn {
		t.Errorf("gear_read_1 source %q, want previous_turn", state.source["gear_read_1"])
	}
	// The previous turn touched the gear area, so its follow-up write tool is
	// preloaded, before the core fill.
	if state.source["update_gear_metadata"] != ToolSourceFollowUp {
		t.Errorf("update_gear_metadata source %q, want follow_up", state.source["update_gear_metadata"])
	}
	if slices.Index(got, "update_gear_metadata") > slices.Index(got, "activity_read_0") {
		t.Errorf("follow-up write after the core fill: %v", got)
	}
	if len(got) > profile.MaxTools {
		t.Errorf("loaded %d tools, max_tools %d", len(got), profile.MaxTools)
	}

	// Without a previous turn in its area a write tool is never preloaded,
	// not even when the core fill names it.
	other, err := selectExposure(catalog, nil, profile, 12000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	other.preselect(preselection{
		PreviousTurn: []string{"activity_read_4"},
		CoreFill:     []string{"update_gear_metadata", "bulk_tag_activities", "activity_read_0"},
	})
	for _, name := range other.allowedNames() {
		if info, _ := catalog.lookup(name); info.Write {
			t.Errorf("write tool %s preloaded without a previous turn in its area", name)
		}
	}
}

// TestFollowUpWritesNeedEnabledTools checks that follow-up write tools come
// only from the catalog: a write tool the user has not enabled is not visible
// and is not preloaded.
func TestFollowUpWritesNeedEnabledTools(t *testing.T) {
	catalog := testCatalog(200)
	catalog.Visible = slices.DeleteFunc(catalog.Visible, func(info ToolInfo) bool { return info.Name == "update_gear_metadata" })
	profile := testProfile(6)
	profile.ToolExposure = ExposureIndex
	state, err := selectExposure(catalog, nil, profile, 12000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureIndex {
		t.Fatalf("err %v, want index mode", err)
	}
	state.preselect(preselection{PreviousTurn: []string{"gear_read_1"}})
	if slices.Contains(state.allowedNames(), "update_gear_metadata") {
		t.Error("disabled write tool preloaded as follow-up")
	}
}

func TestLoadToolsEvictsLeastRecentlyUsedUnprotected(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(4)
	state, err := selectExposure(catalog, nil, profile, 12000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	state.preselect(preselection{CoreFill: []string{"activity_read_0", "activity_read_1", "activity_read_2"}})
	if len(state.loaded) != 4 {
		t.Fatalf("loaded %v", state.loaded)
	}
	state.markCalled("activity_read_0")
	result := state.loadTools(`{"names":["gear_read_5"]}`)
	if !slices.Contains(result.Loaded, "gear_read_5") {
		t.Fatalf("gear_read_5 not loaded: %+v", result)
	}
	// The core fill goes first, last loaded first: it is ordered by
	// importance, so its tail is worth least.
	if !slices.Equal(result.Evicted, []string{"activity_read_2"}) {
		t.Errorf("evicted %v, want the last unprotected core-fill tool", result.Evicted)
	}
	for _, kept := range []string{"resolve_entity", "activity_read_0"} {
		if !slices.Contains(state.loaded, kept) {
			t.Errorf("protected tool %s evicted", kept)
		}
	}

	result = state.loadTools(`{"names":["run_sql","nope","gear_read_6"]}`)
	reasons := map[string]string{}
	for _, u := range result.Unavailable {
		reasons[u.Name] = u.Reason
	}
	if reasons["run_sql"] != ToolUnavailableDisabledByUser || reasons["nope"] != ToolUnavailableUnknown {
		t.Errorf("unavailable reasons %v", reasons)
	}
}

// TestEvictionKeepsPreviousTurnToolsOverCoreFill checks the eviction order:
// core fill first, then the least recently used of the other tools.
func TestEvictionKeepsPreviousTurnToolsOverCoreFill(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(5)
	state, err := selectExposure(catalog, nil, profile, 12000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	state.preselect(preselection{
		PreviousTurn: []string{"activity_read_6", "activity_read_7"},
		CoreFill:     []string{"activity_read_0", "activity_read_1"},
	})
	if len(state.loaded) != 5 {
		t.Fatalf("loaded %v", state.loaded)
	}
	want := []string{"activity_read_1", "activity_read_0", "activity_read_6", "activity_read_7"}
	got := []string{}
	for range want {
		name, ok := state.evictOne()
		if !ok {
			break
		}
		got = append(got, name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("eviction order %v, want %v", got, want)
	}
	if _, ok := state.evictOne(); ok {
		t.Error("basic kit evicted")
	}
}

// TestToolChoiceStepOffersOnlyMetaTools checks the route policy: the choice
// step offers the two meta tools, the directory tells the model about it, and
// full mode is not affected.
func TestToolChoiceStepOffersOnlyMetaTools(t *testing.T) {
	catalog := testCatalog(200)
	for _, mode := range []string{ExposureIndex, ExposureDomains} {
		profile := testProfile(6)
		profile.ToolExposure = mode
		state, err := selectExposure(catalog, nil, profile, 30000, "rules", TurnContext{}, FirstStepRoute)
		if err != nil || state.mode != mode {
			t.Fatalf("mode %v err %v, want %s", state, err, mode)
		}
		if !state.routeFirst || !state.forceFirstTool || state.firstStep() != FirstStepRoute {
			t.Errorf("%s: routeFirst %v forceFirstTool %v", mode, state.routeFirst, state.forceFirstTool)
		}
		if got := toolDefinitionNames(state.choiceDefs()); !slices.Equal(got, []string{MetaToolLoadTools, MetaToolAnswerWithoutTools}) {
			t.Errorf("%s: choice step without a previous answer offers %v", mode, got)
		}
		// Tools carried over from the previous answer are offered in the
		// choice step; the core fill is not.
		state.preselect(preselection{PreviousTurn: []string{"gear_read_1"}, CoreFill: []string{"activity_read_0"}})
		want := []string{MetaToolLoadTools, MetaToolAnswerWithoutTools, "gear_read_1", "update_gear_metadata"}
		if got := toolDefinitionNames(state.choiceDefs()); !slices.Equal(got, want) {
			t.Errorf("%s: choice step after a gear answer offers %v, want %v", mode, got, want)
		}
		if !strings.Contains(state.fixedPrompt(), "Your first step in every answer") {
			t.Errorf("%s: directory does not describe the choice step", mode)
		}
		plain, err := selectExposure(catalog, nil, profile, 30000, "rules", TurnContext{}, FirstStepTool)
		if err != nil {
			t.Fatal(err)
		}
		if plain.routeFirst || strings.Contains(plain.fixedPrompt(), "Your first step in every answer") {
			t.Errorf("%s: tool policy describes a choice step", mode)
		}
	}
	profile := testProfile(6)
	full, err := selectExposure(catalog, nil, profile, 64000, "rules", TurnContext{}, FirstStepRoute)
	if err != nil || full.mode != ExposureFull {
		t.Fatalf("mode %v err %v, want full", full, err)
	}
	if full.routeFirst || full.forceFirstTool {
		t.Error("full mode must not get a choice step")
	}
}

func TestLoadToolsFailureKeepsOffer(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(3)
	state, err := selectExposure(catalog, nil, profile, 12000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	state.preselect(preselection{CoreFill: []string{"activity_read_0", "activity_read_1"}})
	state.markCalled("activity_read_0")
	state.markCalled("activity_read_1")
	before := slices.Clone(state.loaded)
	// bulk_tag_activities brings preview_activity_selection: two new tools,
	// but only protected tools are loaded and max_tools is 3.
	result := state.loadTools(`{"names":["bulk_tag_activities"]}`)
	if len(result.Loaded) != 0 || !slices.Contains(result.NotLoadedForBudget, "bulk_tag_activities") {
		t.Fatalf("result %+v", result)
	}
	if !slices.Equal(state.loaded, before) || len(result.Evicted) != 0 {
		t.Errorf("failed load changed the offer: %v -> %v evicted %v", before, state.loaded, result.Evicted)
	}
}

func TestLoadToolsAreasAndCallLimit(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(30)
	state, err := selectExposure(catalog, map[string]*Skill{"gear": {Name: "gear", Description: "gear skill"}}, profile, 30000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	state.mode = ExposureDomains
	result := state.loadTools(`{"areas":["gear"]}`)
	if len(result.Areas) != 1 || len(result.Areas[0].Tools) != 9 {
		t.Fatalf("area result %+v", result.Areas)
	}
	if result.Areas[0].Skill == "" || result.Areas[0].Skill == "omitted_for_budget" {
		t.Errorf("gear skill text missing: %q", result.Areas[0].Skill)
	}
	if !slices.Contains(state.loaded, "update_gear_metadata") {
		t.Error("area load must include enabled write tools")
	}
	state.loadTools(`{"names":["activity_read_0"]}`)
	state.loadTools(`{"names":["activity_read_1"]}`)
	over := state.loadTools(`{"names":["activity_read_2"]}`)
	if over.Error == "" || len(over.Loaded) != 0 {
		t.Errorf("fourth load_tools call: %+v, want an error and nothing loaded", over)
	}
	// The definition stays in the offer so the tool list is stable in a turn.
	offered := false
	for _, def := range state.activeDefs() {
		offered = offered || def.Name == MetaToolLoadTools
	}
	if !offered {
		t.Error("load_tools definition dropped after the call limit")
	}
}

func TestDisabledWritesHintInEveryMode(t *testing.T) {
	catalog := testCatalog(1200)
	for _, window := range []int{64000, 12000} {
		state, err := selectExposure(catalog, nil, testProfile(10), window, "rules", TurnContext{}, FirstStepTool)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(state.systemPrompt(), "2 write tools are disabled") {
			t.Errorf("%s mode prompt lacks the disabled write tools hint", state.mode)
		}
	}
	state, _ := selectExposure(catalog, nil, testProfile(10), 12000, "rules", TurnContext{}, FirstStepTool)
	prompt := state.systemPrompt()
	if !strings.Contains(prompt, "- update_gear_metadata [write]: update_gear_metadata does things.") {
		t.Errorf("index directory lacks marked write line:\n%s", prompt)
	}
}

func TestClosedAreasHint(t *testing.T) {
	const (
		closed      = "## Switched-off data areas"
		unavailable = "## User settings unavailable"
	)
	for _, window := range []int{64000, 12000} {
		prompt := func(change func(*ToolCatalog)) string {
			t.Helper()
			catalog := testCatalog(1200)
			change(&catalog)
			state, err := selectExposure(catalog, nil, testProfile(10), window, "rules", TurnContext{}, FirstStepTool)
			if err != nil {
				t.Fatal(err)
			}
			return state.systemPrompt()
		}
		if got := prompt(func(*ToolCatalog) {}); strings.Contains(got, closed) || strings.Contains(got, unavailable) {
			t.Errorf("hint although nothing is switched off:\n%s", got)
		}
		got := prompt(func(c *ToolCatalog) { c.DisabledAreas = []ReadScope{ScopeHealth, ScopeTags} })
		for _, want := range []string{closed, "\n- health: ", "\n- tags: ", "chat settings", "do not claim that the data does not exist"} {
			if !strings.Contains(got, want) {
				t.Errorf("prompt lacks %q:\n%s", want, got)
			}
		}
		if strings.Contains(got, "\n- gear: ") || strings.Contains(got, unavailable) {
			t.Errorf("prompt names more than what is switched off:\n%s", got)
		}
		got = prompt(func(c *ToolCatalog) { c.RightsUnavailable = true })
		if !strings.Contains(got, unavailable) || !strings.Contains(got, "temporary problem") || strings.Contains(got, closed) {
			t.Errorf("prompt for unreadable settings:\n%s", got)
		}
	}
	for _, scope := range ReadScopes() {
		if (scope.Kind == ScopeKindArea) != (scope.Summary != "") {
			t.Errorf("%s: only areas need a summary for the hint, got %q", scope.ID, scope.Summary)
		}
	}
}

func TestEverySkillFileBelongsToExactlyOneArea(t *testing.T) {
	skills, err := LoadSkills("")
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) == 0 {
		t.Fatal("no skills loaded")
	}
	for name := range skills {
		areas := []string{}
		for area, names := range areaSkills {
			if slices.Contains(names, name) {
				areas = append(areas, area)
			}
		}
		if len(areas) != 1 {
			t.Errorf("skill %s belongs to areas %v, want exactly one", name, areas)
		}
	}
	for area, names := range areaSkills {
		for _, name := range names {
			if skills[name] == nil {
				t.Errorf("area %s names missing skill %s", area, name)
			}
		}
	}
}

func TestSwitchToIndexKeepsCalledTools(t *testing.T) {
	catalog := testCatalog(1200)
	state, err := selectExposure(catalog, nil, testProfile(5), 64000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureFull {
		t.Fatalf("%+v %v", state, err)
	}
	state.markCalled("gear_read_3")
	state.pre = preselection{CoreFill: []string{"activity_read_0"}}
	state.switchToIndex()
	if state.mode != ExposureIndex || !slices.Contains(state.loaded, "gear_read_3") || !slices.Contains(state.loaded, "resolve_entity") {
		t.Errorf("after switch: mode %s loaded %v", state.mode, state.loaded)
	}
}

// TestLoadToolsKeepsToolsOfTheSameCall checks that a group loaded by a
// load_tools call is not evicted by a later group of the same call: tools
// that no longer fit are reported, and every reported tool is loaded.
func TestLoadToolsKeepsToolsOfTheSameCall(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(4)
	profile.ToolExposure = ExposureDomains
	state, err := selectExposure(catalog, nil, profile, 30000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureDomains {
		t.Fatalf("mode %v err %v, want domains", state, err)
	}
	result := state.loadTools(`{"areas":["gear"]}`)
	if len(state.loaded) > 4 {
		t.Fatalf("loaded %d tools, max_tools 4: %v", len(state.loaded), state.loaded)
	}
	for _, name := range result.Loaded {
		if !slices.Contains(state.loaded, name) {
			t.Errorf("%s reported as loaded but not in the offer %v", name, state.loaded)
		}
		if slices.Contains(result.Evicted, name) {
			t.Errorf("%s reported as loaded and evicted", name)
		}
	}
	if !slices.Contains(result.Loaded, "gear_read_0") {
		t.Errorf("first read tool of the area not loaded: %+v", result)
	}
	if !slices.Contains(result.NotLoadedForBudget, "update_gear_metadata") {
		t.Errorf("write tool after the reads should not fit max_tools: %+v", result)
	}
	if state.protected["gear_read_0"] {
		t.Error("call protection must end with the call")
	}
}

// TestLoadAnswerAgreesWithFittedOffer checks that a tool which gives way to the
// conversation is not reported as loaded. Only the newest answers may change.
func TestLoadAnswerAgreesWithFittedOffer(t *testing.T) {
	catalog := testCatalog(1200)
	profile := testProfile(8)
	profile.ToolExposure = ExposureIndex
	const window = 12000
	for _, used := range []int{0, 14000, 16000, 18000, 20000, 22000} {
		state, err := selectExposure(catalog, nil, profile, window, "rules", TurnContext{}, FirstStepTool)
		if err != nil || state.mode != ExposureIndex {
			t.Fatalf("mode %v err %v, want index", state, err)
		}
		load := func(id string, names ...string) conversationMessage {
			args, _ := json.Marshal(map[string]any{"names": names})
			content, _, _ := state.handleMetaCall(pendingToolCall{ID: id, Name: MetaToolLoadTools, Args: string(args)})
			return conversationMessage{Role: "tool", ToolCallID: id, Content: content, IsMeta: true}
		}
		call := conversationMessage{Role: "assistant", ToolCalls: []pendingToolCall{{ID: "a", Name: MetaToolLoadTools}, {ID: "b", Name: MetaToolLoadTools}}}
		earlier := conversationMessage{Role: "tool", ToolCallID: "a", Content: `{"loaded":["gear_read_7"]}`, IsMeta: true}
		messages := []conversationMessage{
			state.systemMessage(), {Role: "user", Content: strings.Repeat("q", used)}, call, earlier,
			call, load("a", "gear_read_0", "gear_read_1"), load("a", "gear_read_2", "nope"),
		}
		fit, ok := fitRequest(messages, profile, window, state.activeDefs, state)
		if !ok {
			t.Fatalf("%d: request does not fit", used)
		}
		offered := toolDefinitionNames(fit.Tools)
		if fit.Messages[3].Content != earlier.Content {
			t.Errorf("%d: earlier answer changed: %s", used, fit.Messages[3].Content)
		}
		refused := 0
		for i, names := range [][]string{{"gear_read_0", "gear_read_1"}, {"gear_read_2"}} {
			var result loadToolsResult
			if err := json.Unmarshal([]byte(fit.Messages[5+i].Content), &result); err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				available := slices.Contains(offered, name)
				if slices.Contains(result.Loaded, name) != available || slices.Contains(result.NotLoadedForBudget, name) == available {
					t.Errorf("%d: %s offered %t, answer %+v", used, name, available, result)
				}
				if !available {
					refused++
				}
			}
			if i == 1 && (len(result.Unavailable) != 1 || result.Unavailable[0].Name != "nope") {
				t.Errorf("%d: unknown tool lost: %+v", used, result)
			}
		}
		if used == 0 && refused != 0 || used == 22000 && refused == 0 {
			t.Errorf("%d: %d tools gave way", used, refused)
		}
	}
}

// TestLoadToolsGroupMayExceedMaxTools checks that a tool whose Requires make
// the group larger than max_tools still loads when the token budget allows.
func TestLoadToolsGroupMayExceedMaxTools(t *testing.T) {
	catalog := testCatalog(200)
	profile := testProfile(2)
	profile.ToolExposure = ExposureIndex
	state, err := selectExposure(catalog, nil, profile, 30000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureIndex {
		t.Fatalf("mode %v err %v, want index", state, err)
	}
	result := state.loadTools(`{"names":["bulk_tag_activities"]}`)
	for _, want := range []string{"bulk_tag_activities", "preview_activity_selection", "resolve_entity"} {
		if !slices.Contains(state.loaded, want) {
			t.Errorf("%s missing after loading a group larger than max_tools: %+v, offer %v", want, result, state.loaded)
		}
	}
}

// TestLoadToolsSkillTextsCountTowardTheBudget checks that skill texts
// admitted by load_tools add up across areas and calls.
func TestLoadToolsSkillTextsCountTowardTheBudget(t *testing.T) {
	catalog := testCatalog(200)
	profile := testProfile(30)
	skills := map[string]*Skill{
		"gear":       {Name: "gear", Description: "gear skill", DomainKnowledge: strings.Repeat("g", 3000)},
		"activities": {Name: "activities", Description: "activities skill", DomainKnowledge: strings.Repeat("a", 3000)},
	}
	profile.ToolExposure = ExposureDomains
	state, err := selectExposure(catalog, skills, profile, 30000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureDomains {
		t.Fatalf("mode %v err %v, want domains", state, err)
	}
	before := state.currentTokens()
	first := state.loadTools(`{"areas":["gear"]}`)
	if first.Areas[0].Skill == "" || first.Areas[0].Skill == "omitted_for_budget" {
		t.Fatalf("gear skill not admitted: %+v", first.Areas)
	}
	if state.skillTokens < 1000 || state.currentTokens() < before+state.skillTokens {
		t.Errorf("admitted skill text not counted: skillTokens %d, tokens %d -> %d", state.skillTokens, before, state.currentTokens())
	}
	// Leave no room for a second skill text of the same size.
	state.skillTokens += state.window
	second := state.loadTools(`{"areas":["activities"]}`)
	if len(second.Areas) != 1 || second.Areas[0].Skill != "omitted_for_budget" {
		t.Errorf("second skill text admitted although earlier texts fill the window: %+v", second.Areas)
	}
}

// TestCoreFillHasItsOwnSource checks that preselected language-neutral read
// tools are reported as core fill, not as the always-included basic kit.
func TestCoreFillHasItsOwnSource(t *testing.T) {
	catalog := testCatalog(200)
	profile := testProfile(6)
	profile.ToolExposure = ExposureIndex
	state, err := selectExposure(catalog, nil, profile, 30000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureIndex {
		t.Fatalf("mode %v err %v, want index", state, err)
	}
	state.preselect(preselection{CoreFill: []string{"activity_read_0"}})
	if state.source["activity_read_0"] != ToolSourceCoreFill || state.source["resolve_entity"] != ToolSourceCore {
		t.Errorf("sources %v, want core_fill for the core fill and core for the basic kit", state.source)
	}
}

// TestResolvedEntityLoadsItsReadTools checks that resolve_entity for a type
// loads that type's read tools, as the least important core fill makes room,
// and that full mode and unknown types change nothing.
func TestResolvedEntityLoadsItsReadTools(t *testing.T) {
	catalog := testCatalog(1200)
	for _, name := range []string{"get_gear_stats", "gear_component_detail", "query_gear_maintenance"} {
		catalog.Visible = append(catalog.Visible, ToolInfo{
			Name: name, Area: "gear", Summary: name + ".",
			Definition: llmwire.ToolDefinition{Name: name, Description: name + ". " + strings.Repeat("x", 1200), InputSchema: json.RawMessage(`{"type":"object"}`)},
		})
	}
	slices.SortFunc(catalog.Visible, func(a, b ToolInfo) int { return strings.Compare(a.Name, b.Name) })
	profile := testProfile(5)
	profile.ToolExposure = ExposureIndex
	state, err := selectExposure(catalog, nil, profile, 30000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || state.mode != ExposureIndex {
		t.Fatalf("mode %v err %v, want index", state, err)
	}
	state.preselect(preselection{CoreFill: []string{"activity_read_0", "activity_read_1", "activity_read_2", "activity_read_3"}})
	state.markCalled("resolve_entity")
	before := slices.Clone(state.loaded)
	state.loadForEntity(`{"entity_type":"gear","query":"Nothing"}`, `{"entity_type":"gear","matches":[],"count":0}`)
	if !slices.Equal(before, state.loaded) {
		t.Errorf("offer changed for a lookup without matches: %v", state.loaded)
	}
	found := `{"entity_type":"gear","matches":[{"id":"g1","name":"Aero One"}],"count":1}`
	state.loadForEntity(`{"entity_type":"gear","query":"Aero One"}`, found)
	for _, name := range []string{"get_gear_stats", "gear_component_detail", "query_gear_maintenance"} {
		if state.source[name] != ToolSourceEntity {
			t.Errorf("%s source %q, want entity", name, state.source[name])
		}
	}
	if len(state.loaded) > profile.MaxTools {
		t.Errorf("loaded %d tools, max_tools %d", len(state.loaded), profile.MaxTools)
	}
	if !slices.Contains(state.loaded, "resolve_entity") || !slices.Contains(state.loaded, "activity_read_0") {
		t.Errorf("loaded %v: basic kit and the first core fill must stay", state.loaded)
	}

	before = slices.Clone(state.loaded)
	state.loadForEntity(`{"entity_type":"tag","query":"x"}`, found)
	state.loadForEntity(`not json`, found)
	if !slices.Equal(before, state.loaded) {
		t.Errorf("offer changed for an entity type without read tools: %v", state.loaded)
	}

	// Without core fill to replace, the entity load leaves the offer alone:
	// it never evicts a tool the previous answer or the model chose.
	tight, err := selectExposure(catalog, nil, profile, 30000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	tight.preselect(preselection{PreviousTurn: []string{"activity_read_0", "activity_read_1", "activity_read_2", "activity_read_3"}})
	before = slices.Clone(tight.loaded)
	tight.loadForEntity(`{"entity_type":"gear","query":"Aero One"}`, found)
	if !slices.Equal(before, tight.loaded) {
		t.Errorf("entity load without core fill changed the offer %v to %v", before, tight.loaded)
	}

	profile = testProfile(5)
	full, err := selectExposure(catalog, nil, profile, 64000, "rules", TurnContext{}, FirstStepTool)
	if err != nil || full.mode != ExposureFull {
		t.Fatalf("mode %v err %v, want full", full, err)
	}
	all := slices.Clone(full.loaded)
	full.loadForEntity(`{"entity_type":"gear","query":"Aero One"}`, found)
	if !slices.Equal(all, full.loaded) {
		t.Error("full mode offer changed")
	}
}

// TestToolChoiceStepFallsBackWhenItDoesNotFit checks that a window that fits
// a mode only without the choice-step instruction keeps that mode with the
// plain required first call instead of failing or dropping to a smaller mode.
func TestToolChoiceStepFallsBackWhenItDoesNotFit(t *testing.T) {
	catalog := testCatalog(200)
	for _, mode := range []string{ExposureIndex, ExposureDomains} {
		profile := testProfile(6)
		profile.ToolExposure = mode
		fallbacks := 0
		for window := 1000; window <= 8000; window++ {
			plain, err := selectExposure(catalog, nil, profile, window, "rules", TurnContext{}, FirstStepTool)
			if err != nil || plain.mode != mode {
				continue // the mode does not fit even without the choice step
			}
			routed, err := selectExposure(catalog, nil, profile, window, "rules", TurnContext{}, FirstStepRoute)
			if err != nil || routed.mode != mode {
				t.Fatalf("%s window %d: route gives %v, %v; without it the mode fits", mode, window, routed, err)
			}
			if routed.firstStep() == FirstStepTool {
				fallbacks++
			} else if routed.firstStep() != FirstStepRoute {
				t.Fatalf("%s window %d: first step %s", mode, window, routed.firstStep())
			}
		}
		if fallbacks == 0 {
			t.Errorf("%s: no window fits only without the choice step", mode)
		}
	}
}

// TestLoadingACoreFillToolKeepsIt checks that a core-fill tool the model asks
// for with load_tools takes the load_tools source, so it is no longer the
// first tool evicted.
func TestLoadingACoreFillToolKeepsIt(t *testing.T) {
	profile := testProfile(6)
	profile.ToolExposure = ExposureIndex
	state, err := selectExposure(testCatalog(10), nil, profile, 64000, "rules", TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	state.preselect(preselection{CoreFill: []string{"activity_read_0", "activity_read_1", "activity_read_2"}})
	state.loadGroup([]string{"activity_read_2"}, ToolSourceLoadTools)
	if got := state.source["activity_read_2"]; got != ToolSourceLoadTools {
		t.Fatalf("source %q after load_tools, want %q", got, ToolSourceLoadTools)
	}
	victim, ok := state.evictOne()
	if !ok || victim == "activity_read_2" {
		t.Fatalf("evicted %q, want an unrequested core-fill tool", victim)
	}
}
