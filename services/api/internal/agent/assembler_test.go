package agent

import (
	"strings"
	"testing"
	"time"
)

func TestBaseSystemPromptCompactContainsRules(t *testing.T) {
	profile := GetProfile("small", "", nil)
	prompt := BaseSystemPrompt(profile)

	for _, want := range []string{
		"Du bist ein Sport-Datenassistent.",
		"Antworte in der Sprache der aktuellen Nutzerfrage",
		"Wenn ein Tool 'sport_query' anbietet",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt does not contain %q\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Werkzeug-Auswahl") {
		t.Fatal("base prompt contains a keyword tool guide")
	}
}

func TestBaseSystemPromptHasNoDate(t *testing.T) {
	for _, mode := range []string{"compact", "standard", "rich"} {
		prompt := BaseSystemPrompt(ModelProfile{SystemPromptMode: mode})
		if strings.Contains(prompt, "{today}") || strings.Contains(prompt, "Heute ist") || strings.Contains(prompt, "Today is") {
			t.Fatalf("%s base prompt contains a date:\n%s", mode, prompt)
		}
	}
}

func TestTurnContextPrompt(t *testing.T) {
	if got := (TurnContext{}).Prompt(); got != "" {
		t.Fatalf("empty turn context = %q, want empty", got)
	}
	got := TurnContext{Today: time.Date(2026, 3, 8, 15, 0, 0, 0, time.UTC)}.Prompt()
	want := "## Current context\nToday is Sunday, 2026-03-08."
	if got != want {
		t.Fatalf("turn context = %q, want %q", got, want)
	}
}

func TestBaseSystemPromptRichForLargeProfile(t *testing.T) {
	profile := GetProfile("large", "", nil)
	prompt := BaseSystemPrompt(profile)

	if !strings.Contains(prompt, "Grundlagenausdauer") {
		t.Fatalf("large prompt missing rich section")
	}
	if strings.Contains(prompt, "## Beispiele") {
		t.Fatalf("base prompt contains examples")
	}
}
