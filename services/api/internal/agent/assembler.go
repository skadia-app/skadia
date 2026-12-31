package agent

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const systemPromptCompact = `You are a sports data assistant.

## Rules
Answer in the language of the user's current message. If unclear, use the user's interface language. Stay informal, brief, factual. No JSON, guesses, motivation, judgement, unsolicited tips or interpretation.
Use km, time, min/km, bpm, ascent (m). Use aggregates. Never sum truncated groups. Defaults: query_activities/aggregate_stats 30 days, aggregate_time_series/query_records 365 days. compare_periods needs two ranges. Time including pauses: total_duration (h), total_duration_s (s).
Classify on request only. HRV (RMSSD) vs personal 30/90d. TSB: <-30 overreached | -30..-10 productive | -10..+5 optimal | >+15 detraining.
When a tool offers 'sport_query', use canonical English keys or user wording. Never guess sport_type/sub_type.

## Multiple steps
Personal data: use matching tools first, in sequence as needed. Give results and gaps. Recheck/correction: requery correct target and scope. Clarify ambiguous targets/actions. Never invent causes/changes.
No match requires successful empty read. Separate errors, unknowns, omissions. Confirmation isn't execution. Reads prove nothing across topics.
Fresh claims require live success. Separate replay, past actions, user reports, lifetime estimates and configured intervals. Maintenance: query_gear_maintenance first. Summaries match filters at as_of despite limited details. Multiple matches: give totals, ask before individual attribution. Never sum pages or assume completeness across reads. Requery after changes. No intervals requires one clear target with components and complete zero count.`

const systemPromptStandardSuffix = `

## Unit conversion
- Pace (min/km) = (1000 / speed_ms) / 60
- Speed (km/h) = speed_ms × 3.6
- Distance (km) = distance_m / 1000
- Duration (h) = elapsed_time_s / 3600.0 (or total_duration_s / 3600.0)`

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
	Today          time.Time
	DayUnavailable bool
	// Locale is the user's interface language as a locale code (users.locale);
	// "" omits it. It is the default answer language.
	Locale string
}

// Prompt renders the turn context, or "" when there is nothing to say.
func (c TurnContext) Prompt() string {
	lines := []string{}
	if c.DayUnavailable {
		lines = append(lines, "Today is unknown: ask for dates, never guess or use defaults.")
	} else if !c.Today.IsZero() {
		lines = append(lines, "Today is "+c.Today.Format("Monday, 2006-01-02")+".", activityRanges(c.Today))
	}
	if locale := strings.TrimSpace(c.Locale); locale != "" {
		lines = append(lines, "The user's interface language is "+interfaceLanguageLabel(locale)+".")
	}
	if len(lines) == 0 {
		return ""
	}
	return "## Current context\n" + strings.Join(lines, "\n")
}

// Keep the order stable within a turn, including across tool calls.
func activityRanges(today time.Time) string {
	ranges := calendar.TurnRanges(calendar.Day(today))
	var b strings.Builder
	b.WriteString("Stats: copy inclusive dates, ask if missing. 1 year=1y. Starts through today:")
	for _, key := range []string{"30d", "90d", "6m", "1y", "thisYear", "thisWeek", "thisMonth"} {
		if r, ok := ranges[key]; ok {
			fmt.Fprintf(&b, " %s=%s", key, r.From)
		}
	}
	b.WriteString(". Completed:")
	if r, ok := ranges["yesterday"]; ok {
		fmt.Fprintf(&b, " yesterday=%s", r.From)
	}
	for _, key := range []string{"lastWeek", "lastMonth", "ly"} {
		if r, ok := ranges[key]; ok {
			label := key
			if key == "ly" {
				label = "lastYear"
			}
			fmt.Fprintf(&b, " %s=%s..%s", label, r.From, r.To)
		}
	}
	return b.String()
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
		limit := min(len(skill.FewShotExamples), 2)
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
