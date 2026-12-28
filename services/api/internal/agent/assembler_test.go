package agent

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestBaseSystemPromptCompactContainsRules(t *testing.T) {
	profile := GetProfile("small", "", nil)
	prompt := BaseSystemPrompt(profile)

	for _, want := range []string{
		"You are a sports data assistant.",
		"Answer in the language of the user's current message",
		"use the user's interface language",
		"When a tool offers 'sport_query'",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt does not contain %q\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Werkzeug-Auswahl") {
		t.Fatal("base prompt contains a keyword tool guide")
	}
	if strings.Contains(prompt, "## Sport keys") {
		t.Fatal("compact prompt contains the sport key list")
	}
}

func TestBaseSystemPromptsHaveNoNonEnglishAddressWords(t *testing.T) {
	words := regexp.MustCompile(`\b(du|tu|tú|Sie)\b`)
	for _, mode := range []string{"compact", "standard", "rich"} {
		prompt := BaseSystemPrompt(ModelProfile{SystemPromptMode: mode})
		if m := words.FindString(prompt); m != "" {
			t.Fatalf("%s base prompt contains the non-English word %q", mode, m)
		}
	}
}

func TestBaseSystemPromptListsSportKeysInLargerModes(t *testing.T) {
	for _, mode := range []string{"standard", "rich"} {
		prompt := BaseSystemPrompt(ModelProfile{SystemPromptMode: mode})
		if !strings.Contains(prompt, "## Sport keys") || !strings.Contains(prompt, "cycling") || !strings.Contains(prompt, "running") {
			t.Fatalf("%s prompt lacks the generated sport keys:\n%s", mode, prompt)
		}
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
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "6m=2025-09-09") {
		t.Fatalf("turn context = %q, want %q", got, want)
	}
	got = TurnContext{Today: time.Date(2026, 3, 8, 15, 0, 0, 0, time.UTC), Locale: "fr"}.Prompt()
	want = "The user's interface language is French (fr)."
	if !strings.HasSuffix(got, want) || !strings.Contains(got, "lastWeek=2026-02-23..2026-03-01") {
		t.Fatalf("turn context with locale = %q, want %q", got, want)
	}
}

func TestTurnContextPromptUnknownLocaleKeepsQuotedCode(t *testing.T) {
	got := TurnContext{Locale: "xx"}.Prompt()
	want := "## Current context\nThe user's interface language is \"xx\"."
	if got != want {
		t.Fatalf("turn context = %q, want %q", got, want)
	}
}

func TestTurnContextPromptNamesEverySupportedLocale(t *testing.T) {
	for _, locale := range model.SupportedUserLocales {
		name, ok := interfaceLanguageNames[locale]
		if !ok {
			t.Fatalf("interfaceLanguageNames has no entry for %q", locale)
		}
		got := TurnContext{Locale: locale}.Prompt()
		if !strings.Contains(got, name) || !strings.Contains(got, "("+locale+")") {
			t.Fatalf("turn context for %q = %q, want name %q and (%s)", locale, got, name, locale)
		}
	}
	if len(interfaceLanguageNames) != len(model.SupportedUserLocales) {
		t.Fatalf("interfaceLanguageNames has %d entries, want %d", len(interfaceLanguageNames), len(model.SupportedUserLocales))
	}
}

func TestBaseSystemPromptNamesNoInterfaceLanguage(t *testing.T) {
	for _, mode := range []string{"compact", "standard", "rich", ""} {
		prompt := BaseSystemPrompt(ModelProfile{SystemPromptMode: mode})
		// "English" in the sport rule names the language of the sport keys,
		// not an answer language.
		prompt = strings.ReplaceAll(prompt, "canonical English key", "canonical key")
		for _, name := range interfaceLanguageNames {
			if strings.Contains(prompt, name) {
				t.Fatalf("%q base prompt singles out the language %q:\n%s", mode, name, prompt)
			}
		}
	}
}

func TestBaseSystemPromptRichForLargeProfile(t *testing.T) {
	profile := GetProfile("large", "", nil)
	prompt := BaseSystemPrompt(profile)

	if !strings.Contains(prompt, "Base endurance") {
		t.Fatalf("large prompt missing rich section")
	}
	if strings.Contains(prompt, "## Examples") {
		t.Fatalf("base prompt contains examples")
	}
}

func TestTurnDayIsFrozenForTools(t *testing.T) {
	now := time.Date(2026, 12, 27, 22, 59, 59, 0, time.UTC)
	a := New(Config{Now: func() time.Time { return now }})
	req := ChatRequest{AccountZone: new("Europe/Berlin")}
	ctx, turn := a.turnContext(t.Context(), req)
	now = now.Add(time.Minute)
	nextCtx, next := a.turnContext(t.Context(), req)
	for _, tc := range []struct {
		turn TurnContext
		day  string
	}{{turn, "2026-12-27"}, {next, "2026-12-28"}} {
		if !strings.Contains(tc.turn.Prompt(), tc.day) || tc.turn.Today.Format(time.DateOnly) != tc.day {
			t.Error(tc)
		}
	}
	if day, ok := TurnDay(ctx); !ok || day != turn.Today {
		t.Error("original day moved")
	}
	if day, ok := TurnDay(nextCtx); !ok || day != next.Today {
		t.Error("new turn did not advance")
	}
	failed, unknown := a.turnContext(t.Context(), ChatRequest{})
	if day, ok := TurnDay(failed); !ok || !day.IsZero() || !strings.Contains(unknown.Prompt(), "Today is unknown") {
		t.Error("profile failure replaced by a date")
	}
}
