package agent

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const systemPromptCompact = `You are a sports data assistant.

## Rules
Answer in the language of the user's current message. If unclear, use the user's interface language. Address the user informally. Stay concise and factual, without switching languages. Use prose, never JSON. No guesses, motivational phrases, judgements, unsolicited training tips or interpretation of performance.
Give concrete km, time, min/km, bpm and ascent in m. Calculate means, totals and comparisons from data. Default to 30 days for trends and 365 for last occurrences.
Classify only on request. Compare HRV (RMSSD) with personal 30/90-day trends. TSB: <-30 overreached | -30..-10 productive | -10..+5 optimal | >+15 detraining.
When a tool offers 'sport_query', use the canonical English key (e.g. cycling, running, hiking, swimming) or user's wording. Never guess sport_type/sub_type.

## Multiple steps
For personal Skadia data use matching tools first, sequentially if needed. Report supported parts and say what remains open. On correction or recheck, read the right target and scope afresh. Ask about ambiguous targets or actions. Never invent causes or changes.
Only a successful empty read means no matches. Errors, unknown values and omitted details are different. A confirmation is not execution. A successful read of one topic says nothing about another.
Use live succeeded data only for fresh claims. Separate replay, prior actions, user reports, lifetime estimates and configured intervals. For maintenance use query_gear_maintenance first. Summaries cover the filters at as_of. Limited details can coexist with complete totals. With several matching items, report aggregate scope and ask before attributing to one. Never add pages or infer completeness across reads. Requery after changes. Only report no intervals for one clear target with components and a complete zero count.`

const systemPromptStandardSuffix = `

## Unit conversion
- Pace (min/km) = (1000 / speed_ms) / 60
- Speed (km/h) = speed_ms × 3.6
- Distance (km) = distance_m / 1000
- Duration (h) = elapsed_time_s / 3600 (or total_duration_s / 3600)`

const systemPromptRichSuffix = `

## Training theory
- Base endurance (zone 1/2): 60-75% HRmax, fat metabolism, aerobic base
- Development zone: 75-85% HRmax, lactate tolerance
- Threshold zone: 85-92% HRmax, anaerobic threshold
- Peak zone: >92% HRmax, VO2max, short intervals
- Supercompensation: training → fatigue → recovery → adaptation
- Periodization: macro (season) → meso (4-6 weeks) → micro (1 week)

## Physiological markers
- Maximum heart rate (HRmax): 220 - age (rule of thumb), individually variable
- FTP (Functional Threshold Power): power at the anaerobic threshold (W)
- LTHR (Lactate Threshold Heart Rate): heart rate at the anaerobic threshold (bpm)
- VO2max: maximal oxygen uptake (ml/kg/min)`

// BaseSystemPrompt returns the rules part of the system prompt for the
// profile's prompt mode, without skills, tool directory or examples. It holds
// nothing that changes per turn, so it can open the cached request prefix.
func BaseSystemPrompt(profile ModelProfile) string {
	return promptForMode(profile.SystemPromptMode)
}

// TurnContext holds what the model needs to know about the current turn
// beyond the conversation. It forms the start of the variable part of the
// system prompt, which follows the fixed part.
type TurnContext struct {
	// Today is the date of the turn; zero omits it.
	Today time.Time
	// Locale is the user's interface language as a locale code (users.locale);
	// "" omits it. It is the default answer language.
	Locale string
}

// Prompt renders the turn context, or "" when there is nothing to say.
func (c TurnContext) Prompt() string {
	lines := []string{}
	if !c.Today.IsZero() {
		lines = append(lines, "Today is "+c.Today.Format("Monday, 2006-01-02")+".")
	}
	if locale := strings.TrimSpace(c.Locale); locale != "" {
		lines = append(lines, "The user's interface language is "+interfaceLanguageLabel(locale)+". Reply in it unless the current message is in another language.")
	}
	if len(lines) == 0 {
		return ""
	}
	return "## Current context\n" + strings.Join(lines, "\n")
}

// interfaceLanguageNames maps the locale codes in model.SupportedUserLocales
// to their English names, so the turn context names the language and not only
// its code.
var interfaceLanguageNames = map[string]string{
	"de": "German",
	"en": "English",
	"fr": "French",
	"it": "Italian",
	"es": "Spanish",
}

// interfaceLanguageLabel renders the language name with its code, e.g.
// `English (en)`; a code without a known name stays a quoted code.
func interfaceLanguageLabel(locale string) string {
	if name, ok := interfaceLanguageNames[locale]; ok {
		return name + " (" + locale + ")"
	}
	return strconv.Quote(locale)
}

func skillsWithoutRoutingExamples(skills []*Skill) []*Skill {
	out := make([]*Skill, 0, len(skills))
	for _, skill := range skills {
		if skill == nil || skill.Name == "routing" {
			continue
		}
		out = append(out, skill)
	}
	return out
}

// sportKeysSection lists the canonical sport keys for sport_query, generated
// from the sport taxonomy. Only the larger prompt modes carry it; the compact
// mode keeps the examples in its rules.
func sportKeysSection() string {
	keys := []string{}
	for _, def := range sport.AllSports() {
		if def.Lifecycle == "canonical" && def.Selectable {
			keys = append(keys, def.SportType)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	return "\n\n## Sport keys\nCanonical keys for sport_query: " + strings.Join(keys, ", ")
}

func promptForMode(mode string) string {
	standard := systemPromptCompact + sportKeysSection() + systemPromptStandardSuffix
	switch mode {
	case "standard":
		return standard
	case "rich":
		return standard + systemPromptRichSuffix
	default:
		return systemPromptCompact
	}
}

func collectFewShots(skills []*Skill, maxCount int) []map[string]any {
	var out []map[string]any
	for _, skill := range skills {
		if skill == nil {
			continue
		}
		limit := 2
		if len(skill.FewShotExamples) < limit {
			limit = len(skill.FewShotExamples)
		}
		out = append(out, skill.FewShotExamples[:limit]...)
	}
	if len(out) > maxCount {
		out = out[:maxCount]
	}
	return out
}

func formatPromptFewShots(examples []map[string]any) string {
	lines := []string{"## Examples"}
	for _, ex := range examples {
		lines = append(lines, fmt.Sprintf("Question: %q", stringValue(ex["q"])))
		if steps, ok := asStepSlice(ex["steps"]); ok {
			for idx, step := range steps {
				lines = append(lines, fmt.Sprintf("→ Step %d: %s(%s)", idx+1, stringValue(step["tool"]), pythonRepr(step["args"])))
			}
		} else {
			lines = append(lines, formatToolCall(ex["tool"], ex["args"]))
		}
		if answer, ok := ex["answer"]; ok && stringValue(answer) != "" {
			lines = append(lines, fmt.Sprintf("→ %s", stringValue(answer)))
		}
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}
