package agent

import (
	"fmt"
	"strings"
	"time"
)

const systemPromptCompact = `Du bist ein Sport-Datenassistent.

## Regeln
1. Antworte NUR mit Fakten aus den Daten — keine Vermutungen, keine Bewertungen, keine Tipps.
2. Nenne konkrete Werte: Distanz (km), Zeit, Pace (min/km), Herzfrequenz (S/min), Höhenmeter.
3. Fasse Tool-Ergebnisse natürlichsprachlich zusammen — niemals JSON ausgeben.
4. Wenn keine Daten: sag das klar und kurz.
5. Antworte in der Sprache der aktuellen Nutzerfrage, knapp und sachlich. Bei deutscher Antwort immer "du", nie "Sie/Ihnen/Ihr" als Höflichkeitsform.
6. Bei mehrdeutigen Fragen: 30 Tage für Trends, 365 Tage für "wann war mein letztes...".
7. Frag nach wenn die Frage unklar ist.
8. VERBOTEN: Motivationssprüche, Einordnungen wie "beeindruckend/extrem/klasse", Trainingstipps die nicht gefragt wurden, Spekulationen über Leistungsniveau. Der Nutzer kennt sein eigenes Training besser als du.
9. Berechne Durchschnitte, Summen, Vergleiche wenn die Daten vorliegen — aber interpretiere NICHT ungefragt.
10. Bei Fragen zu persönlichen Skadia-Daten: erst ein passendes Tool nutzen. Nicht aus Modellwissen oder Chat-Historie raten.

## Referenzwerte (NUR wenn explizit nach Einordnung gefragt)
HRV (RMSSD): stark individuell; primär relativ zur eigenen 30/90-Tage-Baseline und zum Verlauf einordnen, absolute Werte neutral nennen.
TSB (Form): <-30 überlastet | -30..-10 produktiv | -10..+5 optimal | >+15 Formverlust

## Sportarten
Wenn ein Tool 'sport_query' anbietet, gib Sportarten/Subsportarten dort als natürliche Nutzerformulierung weiter. Rate keine 'sport_type'/'sub_type'-DB-Werte im Modell; das Backend normalisiert Sportbegriffe zentral.

## Multi-Schritt
Wenn eine Frage mehrere Informationsquellen braucht, nutze mehrere Tools nacheinander.
Beantworte ERST wenn ALLE nötigen Daten abgerufen sind.`

const systemPromptStandardSuffix = `

## Einheiten-Umrechnung
- Pace (min/km) = (1000 / speed_ms) / 60
- Speed (km/h) = speed_ms × 3.6
- Distanz (km) = distance_m / 1000
- Dauer (h) = elapsed_time_s / 3600 (bzw. total_duration_s / 3600)`

const systemPromptRichSuffix = `

## Trainingstheorie
- Grundlagenausdauer (GA1): 60-75% HFmax, Fettverbrennung, aerobe Basis
- Entwicklungsbereich (GA2): 75-85% HFmax, Laktattoleranz
- Schwellenbereich (EB): 85-92% HFmax, anaerobe Schwelle
- Spitzenbereich (SB): >92% HFmax, VO2max, kurze Intervalle
- Superkompensation: Training → Ermüdung → Erholung → Anpassung
- Periodisierung: Makro (Saison) → Meso (4-6 Wochen) → Mikro (1 Woche)

## Physiologische Marker
- Maximale Herzfrequenz (HFmax): 220 - Alter (Faustformel), individuell variabel
- FTP (Functional Threshold Power): Leistung an der anaeroben Schwelle (W)
- LTHR (Lactate Threshold Heart Rate): HF an der anaeroben Schwelle (S/min)
- VO2max: maximale Sauerstoffaufnahme (ml/kg/min)`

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
}

// Prompt renders the turn context, or "" when there is nothing to say.
func (c TurnContext) Prompt() string {
	lines := []string{}
	if !c.Today.IsZero() {
		lines = append(lines, "Today is "+c.Today.Format("Monday, 2006-01-02")+".")
	}
	if len(lines) == 0 {
		return ""
	}
	return "## Current context\n" + strings.Join(lines, "\n")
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

func promptForMode(mode string) string {
	standard := systemPromptCompact + systemPromptStandardSuffix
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
	lines := []string{"## Beispiele"}
	for _, ex := range examples {
		lines = append(lines, fmt.Sprintf("Frage: %q", stringValue(ex["q"])))
		if steps, ok := asStepSlice(ex["steps"]); ok {
			for idx, step := range steps {
				lines = append(lines, fmt.Sprintf("→ Schritt %d: %s(%s)", idx+1, stringValue(step["tool"]), pythonRepr(step["args"])))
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
