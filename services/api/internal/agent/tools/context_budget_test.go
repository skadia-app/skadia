package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

func TestPointToPointRoutingToolDefinitionsFitEightKContext(t *testing.T) {
	profile := agent.GetProfile("small", "", map[string]any{
		"max_context_tokens":  8000,
		"max_response_tokens": 2000,
	})
	query := "Wie weit ist es von Beispielort A nach Beispielort B? Kannst du mir eine MTB-Route planen?"
	reads, _ := agent.KeywordToolCandidates(query, &profile)

	reg := NewRegistry()
	RegisterAll(reg)
	defs := reg.Definitions(reads, &agent.ChatPreferences{})
	if len(defs) == 0 {
		t.Fatal("routing point-to-point query produced no tool definitions")
	}

	systemPrompt := systemPromptForTest(profile, nil, time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC))
	tokens := estimateChatRequestTokensForTest([]llmwire.ChatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: query},
	}, defs, 2000)
	if tokens > 8000 {
		t.Fatalf("estimated request tokens = %d, want <= 8000; tools = %#v", tokens, reads)
	}
}

func TestPointToPointRoutingToolDefinitionsFitFourKWithActiveRoutingSkill(t *testing.T) {
	profile := agent.GetProfile("small", "", map[string]any{
		"max_context_tokens":  4000,
		"max_response_tokens": 1000,
	})
	query := "Wie weit ist Beispielort A von Beispielort B entfernt?"
	reads, _ := agent.KeywordToolCandidates(query, &profile)
	domains := agent.ClassifyAgentIntent(query, &profile).Domains

	reg := NewRegistry()
	RegisterAll(reg)
	defs := reg.Definitions(reads, &agent.ChatPreferences{})
	if len(defs) == 0 {
		t.Fatal("routing point-to-point query produced no tool definitions")
	}

	skills, err := agent.LoadSkills("")
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}
	var activeSkills []*agent.Skill
	for _, domain := range domains {
		if skill := skills[domain]; skill != nil {
			activeSkills = append(activeSkills, skill)
		}
	}

	systemPrompt := systemPromptForTest(profile, activeSkills, time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC))
	tokens := estimateChatRequestTokensForTest([]llmwire.ChatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: query},
	}, defs, 750)
	if tokens > 4000 {
		t.Fatalf("estimated request tokens = %d, want <= 4000; domains = %#v tools = %#v", tokens, domains, reads)
	}
}

func TestCrossDomainAndLargeProfileFitContextBudgets(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	skills, err := agent.LoadSkills("")
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}

	cases := []struct {
		name          string
		profileName   string
		maxContext    int
		maxResponse   int
		responseToken int
		query         string
	}{
		{
			name:          "small 12k cross-domain health+training",
			profileName:   "small",
			maxContext:    12000,
			maxResponse:   2000,
			responseToken: 2000,
			query:         "Wie waren mein HRV und meine Trainingsbelastung letzte Woche?",
		},
		{
			name:          "small 12k worst-case combined routing+goal+POI+weather",
			profileName:   "small",
			maxContext:    12000,
			maxResponse:   2000,
			responseToken: 2000,
			query:         "Plane eine Rundtour von Startort nach Zielort mit Einkehr in einer Hütte und Wetter",
		},
		{
			name:          "large 16k broad tool scope with scored skills",
			profileName:   "large",
			maxContext:    16000,
			maxResponse:   4000,
			responseToken: 4000,
			query:         "Wie viele Gipfel habe ich in meinen letzten Läufen bestiegen?",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := agent.GetProfile(tc.profileName, "", map[string]any{
				"max_context_tokens":  tc.maxContext,
				"max_response_tokens": tc.maxResponse,
			})
			reads, _ := agent.KeywordToolCandidates(tc.query, &profile)
			domains := agent.ClassifyAgentIntent(tc.query, &profile).Domains
			defs := reg.Definitions(reads, &agent.ChatPreferences{})
			if len(defs) == 0 {
				t.Fatalf("no tool definitions for %s", tc.name)
			}
			var activeSkills []*agent.Skill
			for _, domain := range domains {
				if skill := skills[domain]; skill != nil {
					activeSkills = append(activeSkills, skill)
				}
			}
			systemPrompt := systemPromptForTest(profile, activeSkills, time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC))
			tokens := estimateChatRequestTokensForTest([]llmwire.ChatMessage{
				{Role: "system", Content: systemPrompt},
				{Role: "user", Content: tc.query},
			}, defs, tc.responseToken)
			if tokens > tc.maxContext {
				t.Fatalf("estimated request tokens = %d, want <= %d; domains=%#v tools=%#v", tokens, tc.maxContext, domains, reads)
			}
		})
	}
}

func estimateChatRequestTokensForTest(messages []llmwire.ChatMessage, tools []llmwire.ToolDefinition, maxTokens int) int {
	raw, _ := json.Marshal(struct {
		Messages []llmwire.ChatMessage    `json:"messages"`
		Tools    []llmwire.ToolDefinition `json:"tools,omitempty"`
	}{
		Messages: messages,
		Tools:    tools,
	})
	return (len(raw)+2)/3 + maxTokens
}

// systemPromptForTest builds the rules part of the system prompt, the turn
// context and the given skill texts, as the agent sends them for preselected
// areas.
func systemPromptForTest(profile agent.ModelProfile, skills []*agent.Skill, today time.Time) string {
	parts := []string{agent.BaseSystemPrompt(profile), agent.TurnContext{Today: today}.Prompt()}
	for _, skill := range skills {
		parts = append(parts, skill.ToContextString())
	}
	return strings.Join(parts, "\n\n")
}
