package agent

import "testing"

func TestClassifyAgentIntentReadOnlyQuestions(t *testing.T) {
	profile := GetProfile("small", "", nil)
	tests := []struct {
		name       string
		query      string
		wantDomain string
		wantOp     IntentOperation
	}{
		{name: "last activity english", query: "Can you tell me the name of my last activity?", wantDomain: "activities", wantOp: IntentRead},
		{name: "segment exists", query: "Existiert ein Segment mit einem frei gewaehlten Testnamen?", wantDomain: "segments", wantOp: IntentRead},
		{name: "weather status", query: "Welche Wetterdaten kannst du fuer einen Ort abfragen?", wantDomain: "routing", wantOp: IntentRead},
		{name: "place distance", query: "Wie weit ist synthetischer Ort A von synthetischer Ort B entfernt?", wantDomain: "routing", wantOp: IntentRead},
		{name: "when to change chain", query: "Wann sollte ich die Kette tauschen?", wantDomain: "gear", wantOp: IntentRead},
		{name: "english record question", query: "What's my record over 10k?", wantDomain: "activities", wantOp: IntentRead},
		{name: "shoes trage read question", query: "Welche Schuhe trage ich am meisten?", wantDomain: "gear", wantOp: IntentRead},
		{name: "weight read question", query: "Wie viel wiege ich?", wantDomain: "health", wantOp: IntentRead},
		{name: "how to delete tag question", query: "Wie kann ich den Tag Pendeln löschen?", wantDomain: "activities", wantOp: IntentRead},
		{name: "average calc not recompute", query: "Berechne den Durchschnitt meiner Läufe im März", wantDomain: "activities", wantOp: IntentRead},
		{name: "kilometers per day not tag", query: "Wie viele Kilometer laufe ich pro Tag?", wantDomain: "activities", wantOp: IntentRead},
		{name: "ordne sort not write", query: "Ordne alle meine Läufe nach Distanz", wantDomain: "activities", wantOp: IntentRead},
		{name: "english noun update not write", query: "Any update on my sleep?", wantDomain: "health", wantOp: IntentRead},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyAgentIntent(tt.query, &profile)
			if got.Operation != tt.wantOp {
				t.Fatalf("operation = %s, want %s; intent=%#v", got.Operation, tt.wantOp, got)
			}
			if !containsToolName(got.Domains, tt.wantDomain) {
				t.Fatalf("domains = %#v, want %q; intent=%#v", got.Domains, tt.wantDomain, got)
			}
			if got.WriteRequested {
				t.Fatalf("WriteRequested = true for read-only query %q", tt.query)
			}
		})
	}
	// Ensure "pro Tag" does not set EntityTag.
	dayIntent := ClassifyAgentIntent("Wie viele Kilometer laufe ich pro Tag?", &profile)
	if containsIntentEntity(dayIntent.Entities, EntityTag) {
		t.Fatalf("pro Tag unexpectedly set EntityTag: %#v", dayIntent.Entities)
	}
}

// keywordPreselection returns the frozen keyword candidates of a message.
func keywordPreselection(query string, profile ModelProfile) preselection {
	return buildPreselection(query, &profile, nil)
}

func TestKeywordPreselectionDoesNotOfferWritesForReadOnlyQuestion(t *testing.T) {
	profile := GetProfile("small", "", nil)
	pre := keywordPreselection("Existiert ein Segment namens synthetischer Test?", profile)
	if len(pre.KeywordWrites) != 0 {
		t.Fatalf("read-only question offered write candidates: %#v", pre.KeywordWrites)
	}
	if len(pre.KeywordReads) == 0 {
		t.Fatal("read-only question produced no read candidates")
	}
}

func TestKeywordPreselectionExposesOnlyRelevantWriteTools(t *testing.T) {
	profile := GetProfile("small", "", nil)
	pre := keywordPreselection("Lege ein Fahrrad mit dem Namen TestGear an", profile)
	if !containsToolName(pre.KeywordWrites, "create_gear") {
		t.Fatalf("writes = %#v, want create_gear", pre.KeywordWrites)
	}
	if containsToolName(pre.KeywordWrites, "create_tag") || containsToolName(pre.KeywordWrites, "delete_tag") {
		t.Fatalf("writes = %#v, did not want unrelated tag writes", pre.KeywordWrites)
	}
}

func TestKeywordPreselectionUsesComponentToolForExistingGearComponent(t *testing.T) {
	profile := GetProfile("small", "", nil)
	pre := keywordPreselection("Fuege meinem Test-Fahrrad eine neue Kette hinzu", profile)
	if !containsToolName(pre.KeywordWrites, "add_gear_component") {
		t.Fatalf("writes = %#v, want add_gear_component", pre.KeywordWrites)
	}
	if containsToolName(pre.KeywordWrites, "create_gear") {
		t.Fatalf("writes = %#v, did not want create_gear for a component on existing gear", pre.KeywordWrites)
	}
}

func TestKeywordPreselectionIncludesSetupToolsForGearWithChainRotation(t *testing.T) {
	profile := GetProfile("small", "", nil)
	pre := keywordPreselection("Erstelle ein neues Test-Rennrad mit zwei Ketten in Rotation", profile)
	for _, want := range []string{"create_gear", "add_gear_component", "create_chain_rotation"} {
		if !containsToolName(pre.KeywordWrites, want) {
			t.Fatalf("writes = %#v, want %s", pre.KeywordWrites, want)
		}
	}
}

func TestKeywordPreselectionScopesUpdateWritesToEntity(t *testing.T) {
	profile := GetProfile("small", "", nil)
	pre := keywordPreselection("Aendere die Metadaten meines Test-Fahrrads", profile)
	if !containsToolName(pre.KeywordWrites, "update_gear_metadata") {
		t.Fatalf("writes = %#v, want update_gear_metadata", pre.KeywordWrites)
	}
	for _, reject := range []string{"retire_gear", "update_gear_default_predicates", "update_tag", "merge_tags", "update_automation_rule", "rename_activity"} {
		if containsToolName(pre.KeywordWrites, reject) {
			t.Fatalf("writes = %#v, did not want unrelated/destructive write %q", pre.KeywordWrites, reject)
		}
	}
}

func TestKeywordPreselectionWiresAllPreviouslyUnreachableWriteTools(t *testing.T) {
	profile := GetProfile("small", "", nil)
	tests := []struct {
		name     string
		query    string
		wantTool string
		reject   []string
	}{
		{
			name:     "retire gear via lege still",
			query:    "Lege mein altes Rennrad still",
			wantTool: "retire_gear",
			reject:   []string{"create_gear", "update_gear_metadata"},
		},
		{
			name:     "batch set activity gear",
			query:    "Weise allen Gravel-Fahrten im Mai mein Gravelbike zu",
			wantTool: "batch_set_activity_gear",
			reject:   []string{"retire_gear", "update_gear_metadata"},
		},
		{
			name:     "record health metric weight",
			query:    "Bitte trage heute mein Gewicht von 76,5 kg ein",
			wantTool: "record_health_metric",
			reject:   []string{"update_gear_metadata"},
		},
		{
			name:     "record health metric english imperative",
			query:    "Please record my weight of 75 kg today",
			wantTool: "record_health_metric",
			reject:   []string{"update_gear_metadata"},
		},
		{
			name:     "merge tags",
			query:    "Führe die Tags Pendeln und Commute zusammen",
			wantTool: "merge_tags",
			reject:   []string{"update_tag", "delete_tag"},
		},
		{
			name:     "enable automation rule",
			query:    "Aktiviere meine Pendel-Regel",
			wantTool: "enable_automation_rule",
			reject:   []string{"disable_automation_rule", "apply_automation_rule_retroactively"},
		},
		{
			name:     "disable automation rule",
			query:    "Deaktiviere meine Pendel-Regel",
			wantTool: "disable_automation_rule",
			reject:   []string{"enable_automation_rule", "apply_automation_rule_retroactively"},
		},
		{
			name:     "apply automation rule retroactively",
			query:    "Wende die Regel Pendeln rückwirkend auf alle Aktivitäten an",
			wantTool: "apply_automation_rule_retroactively",
			reject:   []string{"enable_automation_rule", "disable_automation_rule"},
		},
		{
			name:     "update gear default predicates",
			query:    "Setze mein Gravelbike als Standardausrüstung für Gravel-Fahrten",
			wantTool: "update_gear_default_predicates",
			reject:   []string{"retire_gear", "batch_set_activity_gear"},
		},
		{
			name:     "start recompute activities",
			query:    "Berechne die Ausrüstungsnutzung meiner Aktivitäten neu",
			wantTool: "start_recompute_activities",
			reject:   []string{"retire_gear", "update_gear_metadata"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			intent := ClassifyAgentIntent(tt.query, &profile)
			if !intent.WriteRequested {
				t.Fatalf("WriteRequested = false for %q; intent=%#v", tt.query, intent)
			}
			pre := keywordPreselection(tt.query, profile)
			if !containsToolName(pre.KeywordWrites, tt.wantTool) {
				t.Fatalf("writes = %#v, want %q; intent=%#v", pre.KeywordWrites, tt.wantTool, intent)
			}
			for _, bad := range tt.reject {
				if containsToolName(pre.KeywordWrites, bad) {
					t.Fatalf("writes = %#v, unexpectedly included %q", pre.KeywordWrites, bad)
				}
			}
		})
	}
}

func TestKeywordPreselectionBulkAndWriteClassificationEdgeCases(t *testing.T) {
	profile := GetProfile("small", "", nil)

	// Bulk scope must NOT override IntentDelete.
	// This query scores no domain (IsFallback), which buildPreselection skips,
	// so the frozen write candidate list is checked directly.
	delTagsQuery := "Lösche alle alten Tags"
	delTagsIntent := ClassifyAgentIntent(delTagsQuery, &profile)
	delTags := writeToolCandidatesForIntent(delTagsQuery, delTagsIntent)
	if delTagsIntent.Operation != IntentDelete || !containsToolName(delTags, "delete_tag") {
		t.Fatalf("delete all tags op=%s writes=%#v, want IntentDelete + delete_tag", delTagsIntent.Operation, delTags)
	}
	if containsToolName(delTags, "bulk_tag_activities") {
		t.Fatalf("delete all tags unexpectedly included bulk_tag_activities: %#v", delTags)
	}

	// Bulk scope must NOT override IntentCreate + EntityRule.
	createRuleQuery := "Erstelle eine Regel, um alle Läufe über 15 km zu taggen"
	createRule := keywordPreselection(createRuleQuery, profile)
	if op := ClassifyAgentIntent(createRuleQuery, &profile).Operation; op != IntentCreate || !containsToolName(createRule.KeywordWrites, "create_automation_rule") {
		t.Fatalf("create rule for all runs op=%s writes=%#v, want IntentCreate + create_automation_rule", op, createRule.KeywordWrites)
	}

	// Changing bike weight must target gear metadata, NOT health weight and NOT batch activity gear.
	bikeWeight := keywordPreselection("Ändere das Gewicht meines Fahrrads auf 8,4 kg", profile)
	if !containsToolName(bikeWeight.KeywordWrites, "update_gear_metadata") {
		t.Fatalf("bike weight writes = %#v, want update_gear_metadata", bikeWeight.KeywordWrites)
	}
	if containsToolName(bikeWeight.KeywordWrites, "record_health_metric") {
		t.Fatalf("bike weight unexpectedly included record_health_metric: %#v", bikeWeight.KeywordWrites)
	}

	// Setting weight on all bikes without activity context must NOT offer batch_set_activity_gear.
	allBikesWeight := keywordPreselection("Setze bei allen Fahrrädern das Gewicht auf 9 kg", profile)
	if containsToolName(allBikesWeight.KeywordWrites, "batch_set_activity_gear") {
		t.Fatalf("gear metadata bulk query unexpectedly included batch_set_activity_gear: %#v", allBikesWeight.KeywordWrites)
	}

	// H3a: enable/disable all rules must still offer enable/disable_automation_rule.
	enableAll := keywordPreselection("Aktiviere alle meine Regeln", profile)
	if !containsToolName(enableAll.KeywordWrites, "enable_automation_rule") {
		t.Fatalf("enable all rules writes = %#v, want enable_automation_rule", enableAll.KeywordWrites)
	}
	disableEach := keywordPreselection("Deaktiviere jede Regel", profile)
	if !containsToolName(disableEach.KeywordWrites, "disable_automation_rule") {
		t.Fatalf("disable each rule writes = %#v, want disable_automation_rule", disableEach.KeywordWrites)
	}

	// H3b: merge all tags must offer merge_tags, not bulk_tag_activities.
	mergeAll := keywordPreselection("Führe alle Tags Pendeln und Commute zusammen", profile)
	if !containsToolName(mergeAll.KeywordWrites, "merge_tags") || containsToolName(mergeAll.KeywordWrites, "bulk_tag_activities") {
		t.Fatalf("merge all tags writes = %#v, want merge_tags only", mergeAll.KeywordWrites)
	}

	// H3c: quoted title containing "Alle" must stay rename_activity.
	renameQuery := "Benenne meine letzte Aktivität in 'Alle Mann an Bord' um"
	renameQuoted := keywordPreselection(renameQuery, profile)
	if op := ClassifyAgentIntent(renameQuery, &profile).Operation; !containsToolName(renameQuoted.KeywordWrites, "rename_activity") || op != IntentUpdate {
		t.Fatalf("rename quoted title op=%s writes=%#v, want IntentUpdate + rename_activity", op, renameQuoted.KeywordWrites)
	}

	// M1: create rule whose purpose contains remove/entfernen must stay IntentCreate + create_automation_rule.
	for _, q := range []string{
		"Create a rule to remove the tag Indoor from virtual rides",
		"Erstelle eine Regel zum Entfernen des Tags Indoor",
	} {
		p := keywordPreselection(q, profile)
		if op := ClassifyAgentIntent(q, &profile).Operation; op != IntentCreate || !containsToolName(p.KeywordWrites, "create_automation_rule") {
			t.Fatalf("%q => op=%s writes=%#v, want IntentCreate + create_automation_rule", q, op, p.KeywordWrites)
		}
		if containsToolName(p.KeywordWrites, "delete_tag") || containsToolName(p.KeywordWrites, "delete_automation_rule") {
			t.Fatalf("%q unexpectedly offered delete tools: %#v", q, p.KeywordWrites)
		}
	}

	// M2: deleting an activity from a calendar day must NOT offer delete_tag.
	for _, q := range []string{
		"Lösche die doppelte Aktivität vom selben Tag",
		"Lösche den Lauf von dem Tag, an dem es regnete",
	} {
		p := keywordPreselection(q, profile)
		if containsToolName(p.KeywordWrites, "delete_tag") {
			t.Fatalf("%q unexpectedly offered delete_tag: %#v", q, p.KeywordWrites)
		}
	}

	// L4: "wie jeden Dienstag" must stay single tag_activity, not bulk_tag_activities.
	weekdayTag := keywordPreselection("Tagge meinen Lauf von heute mit Intervall, wie jeden Dienstag", profile)
	if !containsToolName(weekdayTag.KeywordWrites, "tag_activity") || containsToolName(weekdayTag.KeywordWrites, "bulk_tag_activities") {
		t.Fatalf("weekday tag writes = %#v, want tag_activity only", weekdayTag.KeywordWrites)
	}

	// L2: Schlafsack is not health; im Rahmen / Tageslicht / Motorrad are not gear components.
	if containsIntentEntity(ClassifyAgentIntent("Wie viel wiegt mein Schlafsack?", &profile).Entities, EntityHealth) {
		t.Fatal("Schlafsack must not set EntityHealth")
	}
	for _, q := range []string{
		"Was habe ich im Rahmen meines Trainings gemacht?",
		"Wann bin ich bei Tageslicht gelaufen?",
		"War das eine Fahrt mit dem Motorrad?",
	} {
		if containsIntentEntity(ClassifyAgentIntent(q, &profile).Entities, EntityGearPart) {
			t.Fatalf("%q unexpectedly set EntityGearPart", q)
		}
	}
}

func TestKeywordPreselectionCrossDomainAndLargeProfile(t *testing.T) {
	small := GetProfile("small", "", nil)
	cross := keywordPreselection("Wie waren mein HRV und meine Trainingsbelastung letzte Woche?", small)
	if !containsToolName(cross.KeywordReads, "get_health_status") || !containsToolName(cross.KeywordReads, "get_training_load") {
		t.Fatalf("cross-domain health+training reads = %#v, want both get_health_status and get_training_load", cross.KeywordReads)
	}

	large := GetProfile("large", "", nil)
	query := "Wie viele Gipfel habe ich bestiegen?"
	intent := ClassifyAgentIntent(query, &large)
	if len(intent.Domains) > 2 {
		t.Fatalf("large Intent.Domains = %#v, want <= 2 scored domains for focused skill loading", intent.Domains)
	}
	largePre := keywordPreselection(query, large)
	if len(largePre.KeywordWrites) != 0 {
		t.Fatalf("read-only large query offered write candidates: %#v", largePre.KeywordWrites)
	}
}

func TestKeywordPreselectionUsesBulkTagToolForBulkTagRequest(t *testing.T) {
	profile := GetProfile("small", "", nil)
	query := "Fuege Tag Kurz bei allen Radfahrten unter 10 km hinzu"
	if op := ClassifyAgentIntent(query, &profile).Operation; op != IntentBulkUpdate {
		t.Fatalf("operation = %s, want bulk_update", op)
	}
	pre := keywordPreselection(query, profile)
	if !containsToolName(pre.KeywordWrites, "bulk_tag_activities") {
		t.Fatalf("writes = %#v, want bulk_tag_activities", pre.KeywordWrites)
	}
	if containsToolName(pre.KeywordWrites, "delete_tag") || containsToolName(pre.KeywordWrites, "create_gear") {
		t.Fatalf("writes = %#v, did not want unrelated writes", pre.KeywordWrites)
	}
}

func TestKeywordPreselectionKeepsAllRoutingRequiredTools(t *testing.T) {
	profile := GetProfile("small", "", map[string]any{"max_tools": 4})
	query := "Plane eine Route von synthetischem Startort zu synthetischem Zielort und nenne die Luftlinie."
	pre := keywordPreselection(query, profile)
	for _, want := range []string{"get_agent_service_status", "geocode_place", "resolve_user_location", "resolve_route_place", "analyze_route_points", "get_routing_coverage", "list_routing_profiles", "plan_route_between"} {
		if !containsToolName(pre.KeywordReads, want) {
			t.Fatalf("reads = %#v, want required routing tool %q", pre.KeywordReads, want)
		}
	}
}
