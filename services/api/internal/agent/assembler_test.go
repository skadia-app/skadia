package agent

import (
	"strings"
	"testing"
	"time"
)

func TestBaseSystemPromptCompactContainsRules(t *testing.T) {
	profile := GetProfile("small", "", nil)
	prompt := BaseSystemPrompt(profile, time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC))

	for _, want := range []string{
		"Du bist ein Sport-Datenassistent. Heute ist 08.03.2026.",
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

func TestBaseSystemPromptRichForLargeProfile(t *testing.T) {
	profile := GetProfile("large", "", nil)
	prompt := BaseSystemPrompt(profile, time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC))

	if !strings.Contains(prompt, "Grundlagenausdauer") {
		t.Fatalf("large prompt missing rich section")
	}
	if strings.Contains(prompt, "## Beispiele") {
		t.Fatalf("base prompt contains examples")
	}
}
