package tools

import (
	"os"
	"regexp"
	"slices"
	"sort"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestWriteToolsSyncedAcrossRegistryCatalogAndFrontend(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)

	regWrites := map[string]bool{}
	for name, tool := range reg.tools {
		if tool.Permission != PermissionRead {
			regWrites[name] = true
		}
	}
	if len(regWrites) != 28 {
		t.Fatalf("registered write tool count = %d, want 28", len(regWrites))
	}

	// 1. Parse chatWriteToolCatalog from internal/handler/chat.go.
	chatSrc, err := os.ReadFile("../../handler/chat.go")
	if err != nil {
		t.Fatalf("read internal/handler/chat.go: %v", err)
	}
	catalogBlockRe := regexp.MustCompile(`(?s)var chatWriteToolCatalog = map\[string\]bool\{(.*?)\n\}`)
	catalogMatch := catalogBlockRe.FindSubmatch(chatSrc)
	if len(catalogMatch) < 2 {
		t.Fatal("chatWriteToolCatalog block not found in internal/handler/chat.go")
	}
	keyRe := regexp.MustCompile(`"([a-z0-9_]+)":\s*true`)
	catalogWrites := map[string]bool{}
	for _, m := range keyRe.FindAllSubmatch(catalogMatch[1], -1) {
		catalogWrites[string(m[1])] = true
	}
	assertExactStringSetMatch(t, "Registry vs chatWriteToolCatalog", regWrites, catalogWrites)

	// 2. Parse WRITE_TOOL_GROUPS from frontend/src/components/ChatWriteToolSettings.tsx.
	feSrc, err := os.ReadFile("../../../../../frontend/src/components/ChatWriteToolSettings.tsx")
	if err != nil {
		t.Fatalf("read ChatWriteToolSettings.tsx: %v", err)
	}
	groupsBlockRe := regexp.MustCompile(`(?s)export const WRITE_TOOL_GROUPS: ToolGroup\[\] = \[(.*?)\n\]`)
	groupsMatch := groupsBlockRe.FindSubmatch(feSrc)
	if len(groupsMatch) < 2 {
		t.Fatal("WRITE_TOOL_GROUPS block not found in ChatWriteToolSettings.tsx")
	}
	feIDRe := regexp.MustCompile(`id:\s*'([a-z0-9_]+)'`)
	feWrites := map[string]bool{}
	for _, m := range feIDRe.FindAllSubmatch(groupsMatch[1], -1) {
		feWrites[string(m[1])] = true
	}
	assertExactStringSetMatch(t, "Registry vs ChatWriteToolSettings.tsx", regWrites, feWrites)
}

func TestEveryRegisteredWriteToolIsReachableViaKeywordCandidates(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)

	allWrites := make([]string, 0, 28)
	for name, tool := range reg.tools {
		if tool.Permission != PermissionRead {
			allWrites = append(allWrites, name)
		}
	}
	sort.Strings(allWrites)

	profile := agent.GetProfile("small", "", nil)
	writePrompts := map[string]string{
		"add_gear_component":                  "Fuege meinem Test-Fahrrad eine neue Kette hinzu",
		"apply_automation_rule_retroactively": "Wende die Regel Pendeln rückwirkend auf alle Aktivitäten an",
		"batch_set_activity_gear":             "Weise allen Gravel-Fahrten im Mai mein Gravelbike zu",
		"bulk_tag_activities":                 "Fuege Tag Kurz bei allen Radfahrten unter 10 km hinzu",
		"create_automation_rule":              "Erstelle eine Regel, um alle Läufe über 15 km zu taggen",
		"create_chain_rotation":               "Erstelle ein neues Test-Rennrad mit zwei Ketten in Rotation",
		"create_gear":                         "Lege ein Fahrrad mit dem Namen TestGear an",
		"create_routing_profile_variant":      "Erstelle eine neue Routing-Profilvariante für verkehrsarmes Gravel",
		"create_tag":                          "Erstelle einen neuen Tag Tempolauf",
		"delete_automation_rule":              "Lösche meine Automatisierungsregel Pendeln",
		"delete_tag":                          "Lösche den Tag Alt von meinen Aktivitäten",
		"disable_automation_rule":             "Deaktiviere meine Pendel-Regel",
		"enable_automation_rule":              "Aktiviere meine Pendel-Regel",
		"merge_tags":                          "Führe die Tags Pendeln und Commute zusammen",
		"record_gear_service_event":           "Trage eine Wartung für meine Kette ein",
		"record_health_metric":                "Bitte trage heute mein Gewicht von 76,5 kg ein",
		"rename_activity":                     "Benenne meinen letzten Lauf um",
		"retire_gear":                         "Lege mein altes Rennrad still",
		"save_planned_route":                  "Speichere die geplante Route",
		"set_activity_gear":                   "Weise meinem letzten Lauf das Rennrad zu",
		"start_recompute_activities":          "Berechne die Ausrüstungsnutzung meiner Aktivitäten neu",
		"tag_activity":                        "Tagge meinen letzten Lauf mit Intervall",
		"update_activity_metadata":            "Aktualisiere meinen letzten Lauf von gestern",
		"update_automation_rule":              "Ändere meine Automatisierungsregel Pendeln",
		"update_gear_component_status":        "Ändere den Status meiner Kette auf retired",
		"update_gear_default_predicates":      "Setze mein Gravelbike als Standardausrüstung für Gravel-Fahrten",
		"update_gear_metadata":                "Ändere die Metadaten meines Fahrrads",
		"update_tag":                          "Benenne den Tag Pendeln um",
	}

	// Ensure our test prompt map covers every registered write tool (no omissions).
	promptSet := map[string]bool{}
	for name := range writePrompts {
		promptSet[name] = true
	}
	regWriteSet := map[string]bool{}
	for _, name := range allWrites {
		regWriteSet[name] = true
	}
	assertExactStringSetMatch(t, "registered write tools vs reachability prompts", regWriteSet, promptSet)

	destructiveWrites := map[string]bool{
		"delete_tag":                          true,
		"delete_automation_rule":              true,
		"merge_tags":                          true,
		"retire_gear":                         true,
		"apply_automation_rule_retroactively": true,
		"start_recompute_activities":          true,
	}

	for _, toolName := range allWrites {
		query := writePrompts[toolName]
		_, writes := agent.KeywordToolCandidates(query, &profile)
		if !slices.Contains(writes, toolName) {
			t.Errorf("write tool %q not reachable for query %q; got writes=%v", toolName, query, writes)
		}
		var offeredWrites []string
		for _, offered := range writes {
			if regWriteSet[offered] {
				offeredWrites = append(offeredWrites, offered)
				if destructiveWrites[offered] && offered != toolName {
					t.Errorf("prompt for %q (%q) unexpectedly exposed destructive write tool %q: %v", toolName, query, offered, writes)
				}
			}
		}
		maxWrites := 2
		if toolName == "create_chain_rotation" {
			// Full bike + components + rotation setup legitimately includes all 3 setup tools.
			maxWrites = 3
		}
		if len(offeredWrites) > maxWrites {
			t.Errorf("prompt for %q (%q) exposed %d write tools (%v), want <= %d", toolName, query, len(offeredWrites), offeredWrites, maxWrites)
		}
	}
}

func TestEveryRegisteredReadToolIsReachableViaKeywordCandidates(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)

	// Confirm legacy aliases are removed.
	for _, removed := range []string{"get_hrv_trend", "get_readiness"} {
		if _, exists := reg.Get(removed); exists {
			t.Fatalf("removed legacy alias %q is still registered", removed)
		}
	}

	readPrompts := map[string]string{
		"aggregate_stats":                "Wie viele Läufe bin ich insgesamt gelaufen?",
		"aggregate_time_series":          "Wie ist mein Lauftrend pro Monat?",
		"analyze_route_points":           "Wie weit ist Beispielort A von Beispielort B entfernt?",
		"compare_periods":                "Zeig mir meine Läufe im Vergleich zum Vorjahr",
		"dry_run_rule":                   "Teste meine Automatisierungsregel als Dry-Run",
		"find_gear":                      "Welches Fahrrad habe ich?",
		"gear_component_detail":          "Zeig mir Details zu meiner Kette",
		"gear_list":                      "Liste alle meine Fahrräder auf",
		"gear_service_events":            "Zeig mir die Servicehistorie meiner Kette",
		"gear_summary":                   "Gib mir eine Zusammenfassung meiner Ausrüstung",
		"geocode_place":                  "Wie weit ist Beispielort A von Beispielort B entfernt?",
		"get_activity_detail":            "Zeig mir Details zu meinem letzten Lauf",
		"get_agent_capability_manifest":  "Welche Tools und Funktionen stehen dir zur Verfügung?",
		"get_agent_service_status":       "Wie weit ist Beispielort A von Beispielort B entfernt?",
		"get_analytics":                  "Wie ist mein HRV und Readiness-Status?",
		"get_background_job_status":      "Wie ist der Status meines Background-Jobs?",
		"get_gear_documents":             "Zeig mir die Dokumente zu meinem Fahrrad",
		"get_gear_for_activity":          "Welches Fahrrad habe ich bei meiner letzten Radfahrt genutzt?",
		"get_gear_stats":                 "Wie viele km haben meine Schuhe?",
		"get_health_status":              "Wie war mein Schlaf diese Woche?",
		"get_isochrone":                  "Welche Orte sind als Isochrone erreichbar?",
		"get_routing_coverage":           "Prüfe die Routing-Abdeckung für diesen Ort",
		"get_training_load":              "Wie ist meine CTL und Trainingsbelastung?",
		"list_routing_profiles":          "Plane eine MTB-Route von Startort zu Zielort",
		"plan_route":                     "Plane eine Rundtour mit viel Wald",
		"plan_route_between":             "Plane eine MTB-Route von Startort zu Zielort",
		"preview_activity_selection":     "Fuege Tag Kurz bei allen Radfahrten unter 10 km hinzu",
		"query_activities":               "Wann war mein letzter Lauf?",
		"query_activity_geo_context":     "Welche Gipfel habe ich bestiegen?",
		"query_activity_terrain_summary": "Wie war der Untergrund meiner letzten Radfahrt?",
		"query_coverage":                 "Prüfe die Routing-Abdeckung für diesen Ort",
		"query_geo_features":             "Welche Gipfel gibt es in den Alpen?",
		"query_gear_maintenance":         "Welche Wartung ist bei meiner Ausrüstung fällig?",
		"query_records":                  "Was war mein längster Lauf?",
		"query_segments":                 "Was ist meine Bestzeit auf dem Segment?",
		"query_weather_at_point_time":    "Wie war das Wetter an diesem GPS-Punkt um 14 Uhr?",
		"resolve_entity":                 "Suche nach dem Segment Testberg",
		"resolve_route_feature":          "Plane eine Rundtour an einem See vorbei",
		"resolve_route_place":            "Wie weit ist Beispielort A von Beispielort B entfernt?",
		"resolve_user_location":          "Wie weit ist Beispielort A von Beispielort B entfernt?",
		"run_sql":                        "Vergleiche MTB vs Gravel nach Sportart",
		"search_documents":               "Suche in meinen Rechnungen nach Kette",
		"search_photos_by_content":       "Zeig mir Fotos mit Steinbock",
		"search_pois_nearby":             "Welche Hütten und Brunnen gibt es in den Alpen?",
		"search_pois_on_route":           "Welche Hütten und Trinkwasser-POIs liegen entlang der Route?",
		"search_routes":                  "Welche Berge und Routen habe ich im Geo-Archiv?",
		"search_trails_by_difficulty":    "Welche Trails mit Schwierigkeit SAC T3 gibt es in den Alpen?",
		"suggest_route_goal":             "Plane eine Rundtour mit viel Wald",
	}

	regReadSet := map[string]bool{}
	for name, tool := range reg.tools {
		if tool.Permission == PermissionRead {
			regReadSet[name] = true
		}
	}
	promptSet := map[string]bool{}
	for name := range readPrompts {
		promptSet[name] = true
	}
	assertExactStringSetMatch(t, "registered read tools vs reachability prompts", regReadSet, promptSet)

	profile := agent.GetProfile("small", "", nil)
	// Offered through the core set, not through keyword candidates.
	notKeywordRouted := map[string]bool{"get_agent_capability_manifest": true}
	for name, query := range readPrompts {
		if notKeywordRouted[name] {
			continue
		}
		reads, _ := agent.KeywordToolCandidates(query, &profile)
		if !slices.Contains(reads, name) {
			t.Errorf("read tool %q not reachable on small profile for query %q; got reads=%v", name, query, reads)
		}
	}
}

func TestDomainToolsContainsOnlyRegisteredReadTools(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)

	for domain, names := range agent.DomainTools {
		for _, name := range names {
			tool, ok := reg.Get(name)
			if !ok {
				t.Errorf("DomainTools[%q] references unregistered tool %q", domain, name)
				continue
			}
			if tool.Permission != PermissionRead {
				t.Errorf("DomainTools[%q] includes non-read tool %q (permission=%s)", domain, name, tool.Permission)
			}
		}
	}
}

func assertExactStringSetMatch(t *testing.T, label string, want, got map[string]bool) {
	t.Helper()
	var missing, extra []string
	for k := range want {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	for k := range got {
		if !want[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("%s mismatch: missing=%v extra=%v", label, missing, extra)
	}
}
