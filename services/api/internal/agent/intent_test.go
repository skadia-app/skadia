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

func TestBuildToolPlanDoesNotExposeWritesForReadOnlyQuestion(t *testing.T) {
	profile := GetProfile("small", "", nil)
	plan := BuildToolPlan("Existiert ein Segment namens synthetischer Test?", &profile, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"create_gear", "create_tag", "delete_tag", "update_activity_metadata"},
	})
	for _, name := range plan.Tools {
		switch name {
		case "create_gear", "create_tag", "delete_tag", "update_activity_metadata":
			t.Fatalf("read-only plan exposed write tool %q: %#v", name, plan.Tools)
		}
	}
	if len(plan.Tools) > profile.MaxTools {
		t.Fatalf("tools = %#v, max %d", plan.Tools, profile.MaxTools)
	}
	for _, name := range []string{"create_gear", "create_tag", "delete_tag", "update_activity_metadata"} {
		if !hasToolOmission(plan.OmittedTools, name, "write_intent_not_requested") {
			t.Fatalf("omitted tools = %#v, want %s omitted because write intent was not requested", plan.OmittedTools, name)
		}
	}
}

func TestBuildToolPlanRoutesCapabilityQuestionToManifestOnly(t *testing.T) {
	profile := GetProfile("small", "", nil)
	plan := BuildToolPlan("Welche Tools und Funktionen stehen dir zur Verfuegung?", &profile, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"create_gear", "delete_tag", "bulk_tag_activities"},
	})
	if plan.Intent.Reason != "capability-question" {
		t.Fatalf("reason = %q, want capability-question; plan=%#v", plan.Intent.Reason, plan)
	}
	if len(plan.Tools) != 1 || plan.Tools[0] != "get_agent_capability_manifest" {
		t.Fatalf("tools = %#v, want manifest only", plan.Tools)
	}
}

func TestBuildToolPlanExposesOnlyRelevantWriteTools(t *testing.T) {
	profile := GetProfile("small", "", nil)
	plan := BuildToolPlan("Lege ein Fahrrad mit dem Namen TestGear an", &profile, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"create_gear", "create_tag", "delete_tag"},
	})
	if !containsToolName(plan.Tools, "create_gear") {
		t.Fatalf("tools = %#v, want create_gear", plan.Tools)
	}
	if containsToolName(plan.Tools, "create_tag") || containsToolName(plan.Tools, "delete_tag") {
		t.Fatalf("tools = %#v, did not want unrelated tag writes", plan.Tools)
	}
}

func TestBuildToolPlanUsesComponentToolForExistingGearComponent(t *testing.T) {
	profile := GetProfile("small", "", nil)
	plan := BuildToolPlan("Fuege meinem Test-Fahrrad eine neue Kette hinzu", &profile, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"create_gear", "add_gear_component", "create_chain_rotation"},
	})
	if !containsToolName(plan.Tools, "add_gear_component") {
		t.Fatalf("tools = %#v, want add_gear_component", plan.Tools)
	}
	if containsToolName(plan.Tools, "create_gear") {
		t.Fatalf("tools = %#v, did not want create_gear for a component on existing gear", plan.Tools)
	}
}

func TestBuildToolPlanIncludesSetupToolsForGearWithChainRotation(t *testing.T) {
	profile := GetProfile("small", "", nil)
	plan := BuildToolPlan("Erstelle ein neues Test-Rennrad mit zwei Ketten in Rotation", &profile, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"create_gear", "add_gear_component", "create_chain_rotation"},
	})
	for _, want := range []string{"create_gear", "add_gear_component", "create_chain_rotation"} {
		if !containsToolName(plan.Tools, want) {
			t.Fatalf("tools = %#v, want %s", plan.Tools, want)
		}
	}
}

func TestBuildToolPlanScopesUpdateWritesToEntity(t *testing.T) {
	profile := GetProfile("small", "", nil)
	plan := BuildToolPlan("Aendere die Metadaten meines Test-Fahrrads", &profile, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{
			"update_gear_metadata", "retire_gear", "update_gear_default_predicates",
			"update_tag", "merge_tags", "update_automation_rule", "rename_activity",
		},
	})
	if !containsToolName(plan.Tools, "update_gear_metadata") {
		t.Fatalf("tools = %#v, want update_gear_metadata", plan.Tools)
	}
	for _, reject := range []string{"retire_gear", "update_gear_default_predicates", "update_tag", "merge_tags", "update_automation_rule", "rename_activity"} {
		if containsToolName(plan.Tools, reject) {
			t.Fatalf("tools = %#v, did not want unrelated/destructive write %q", plan.Tools, reject)
		}
	}
}

func TestBuildToolPlanWiresAllNinePreviouslyUnreachableWriteTools(t *testing.T) {
	profile := GetProfile("small", "", nil)
	allNine := []string{
		"retire_gear",
		"batch_set_activity_gear",
		"record_health_metric",
		"merge_tags",
		"enable_automation_rule",
		"disable_automation_rule",
		"apply_automation_rule_retroactively",
		"update_gear_default_predicates",
		"start_recompute_activities",
		"update_gear_metadata",
		"create_automation_rule",
		"update_tag",
		"delete_tag",
	}
	prefs := &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: allNine,
	}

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
			plan := BuildToolPlan(tt.query, &profile, prefs)
			if !plan.Intent.WriteRequested {
				t.Fatalf("WriteRequested = false for %q; intent=%#v", tt.query, plan.Intent)
			}
			if !containsToolName(plan.Tools, tt.wantTool) {
				t.Fatalf("tools = %#v, want %q; intent=%#v", plan.Tools, tt.wantTool, plan.Intent)
			}
			for _, bad := range tt.reject {
				if containsToolName(plan.Tools, bad) {
					t.Fatalf("tools = %#v, unexpectedly included %q", plan.Tools, bad)
				}
			}
		})
	}
}

func TestBuildToolPlanBulkAndWriteClassificationEdgeCases(t *testing.T) {
	profile := GetProfile("small", "", nil)
	prefs := &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{
			"delete_tag", "delete_automation_rule", "create_automation_rule",
			"bulk_tag_activities", "batch_set_activity_gear", "update_gear_metadata",
			"record_health_metric", "apply_automation_rule_retroactively",
		},
	}

	// Bulk scope must NOT override IntentDelete.
	delTags := BuildToolPlan("Lösche alle alten Tags", &profile, prefs)
	if delTags.Intent.Operation != IntentDelete || !containsToolName(delTags.Tools, "delete_tag") {
		t.Fatalf("delete all tags = %#v tools=%#v, want IntentDelete + delete_tag", delTags.Intent, delTags.Tools)
	}
	if containsToolName(delTags.Tools, "bulk_tag_activities") {
		t.Fatalf("delete all tags unexpectedly included bulk_tag_activities: %#v", delTags.Tools)
	}

	// Bulk scope must NOT override IntentCreate + EntityRule.
	createRule := BuildToolPlan("Erstelle eine Regel, um alle Läufe über 15 km zu taggen", &profile, prefs)
	if createRule.Intent.Operation != IntentCreate || !containsToolName(createRule.Tools, "create_automation_rule") {
		t.Fatalf("create rule for all runs = %#v tools=%#v, want IntentCreate + create_automation_rule", createRule.Intent, createRule.Tools)
	}

	// Changing bike weight must target gear metadata, NOT health weight and NOT batch activity gear.
	bikeWeight := BuildToolPlan("Ändere das Gewicht meines Fahrrads auf 8,4 kg", &profile, prefs)
	if !containsToolName(bikeWeight.Tools, "update_gear_metadata") {
		t.Fatalf("bike weight tools = %#v, want update_gear_metadata", bikeWeight.Tools)
	}
	if containsToolName(bikeWeight.Tools, "record_health_metric") {
		t.Fatalf("bike weight unexpectedly included record_health_metric: %#v", bikeWeight.Tools)
	}

	// Setting weight on all bikes without activity context must NOT offer batch_set_activity_gear.
	allBikesWeight := BuildToolPlan("Setze bei allen Fahrrädern das Gewicht auf 9 kg", &profile, prefs)
	if containsToolName(allBikesWeight.Tools, "batch_set_activity_gear") {
		t.Fatalf("gear metadata bulk query unexpectedly included batch_set_activity_gear: %#v", allBikesWeight.Tools)
	}

	// preview_activity_selection must be added as a required read tool for bulk
	// activity updates even when write tools are disabled.
	disabledBulk := BuildToolPlan("Fuege Tag Kurz bei allen Radfahrten unter 10 km hinzu", &profile, &ChatPreferences{})
	if !containsToolName(disabledBulk.RequiredTools, "preview_activity_selection") {
		t.Fatalf("bulk activity update missing preview_activity_selection in required: %#v", disabledBulk.RequiredTools)
	}
	if hasToolOmission(disabledBulk.OmittedTools, "preview_activity_selection", "write_permission_disabled") {
		t.Fatalf("preview_activity_selection must not be omitted as a write tool: %#v", disabledBulk.OmittedTools)
	}

	// Retroactive rule apply uses dry_run_rule as preview, not preview_activity_selection.
	retroRule := BuildToolPlan("Wende die Regel Pendeln rückwirkend auf alle Aktivitäten an", &profile, prefs)
	if !containsToolName(retroRule.RequiredTools, "dry_run_rule") {
		t.Fatalf("retroactive rule apply missing dry_run_rule in required: %#v", retroRule.RequiredTools)
	}

	// Critic H3/M1/M2/L4 regressions:
	fullPrefs := &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{
			"enable_automation_rule", "disable_automation_rule", "create_automation_rule",
			"delete_automation_rule", "delete_tag", "merge_tags", "bulk_tag_activities",
			"tag_activity", "rename_activity", "update_activity_metadata",
		},
	}

	// H3a: enable/disable all rules must still offer enable/disable_automation_rule.
	enableAll := BuildToolPlan("Aktiviere alle meine Regeln", &profile, fullPrefs)
	if !containsToolName(enableAll.Tools, "enable_automation_rule") {
		t.Fatalf("enable all rules tools = %#v, want enable_automation_rule", enableAll.Tools)
	}
	disableEach := BuildToolPlan("Deaktiviere jede Regel", &profile, fullPrefs)
	if !containsToolName(disableEach.Tools, "disable_automation_rule") {
		t.Fatalf("disable each rule tools = %#v, want disable_automation_rule", disableEach.Tools)
	}

	// H3b: merge all tags must offer merge_tags, not bulk_tag_activities.
	mergeAll := BuildToolPlan("Führe alle Tags Pendeln und Commute zusammen", &profile, fullPrefs)
	if !containsToolName(mergeAll.Tools, "merge_tags") || containsToolName(mergeAll.Tools, "bulk_tag_activities") {
		t.Fatalf("merge all tags tools = %#v, want merge_tags only", mergeAll.Tools)
	}

	// H3c: quoted title containing "Alle" must stay rename_activity.
	renameQuoted := BuildToolPlan("Benenne meine letzte Aktivität in 'Alle Mann an Bord' um", &profile, fullPrefs)
	if !containsToolName(renameQuoted.Tools, "rename_activity") || renameQuoted.Intent.Operation != IntentUpdate {
		t.Fatalf("rename quoted title = %#v tools=%#v, want IntentUpdate + rename_activity", renameQuoted.Intent, renameQuoted.Tools)
	}

	// M1: create rule whose purpose contains remove/entfernen must stay IntentCreate + create_automation_rule.
	for _, q := range []string{
		"Create a rule to remove the tag Indoor from virtual rides",
		"Erstelle eine Regel zum Entfernen des Tags Indoor",
	} {
		p := BuildToolPlan(q, &profile, fullPrefs)
		if p.Intent.Operation != IntentCreate || !containsToolName(p.Tools, "create_automation_rule") {
			t.Fatalf("%q => op=%s tools=%#v, want IntentCreate + create_automation_rule", q, p.Intent.Operation, p.Tools)
		}
		if containsToolName(p.Tools, "delete_tag") || containsToolName(p.Tools, "delete_automation_rule") {
			t.Fatalf("%q unexpectedly exposed delete tools: %#v", q, p.Tools)
		}
	}

	// M2: deleting an activity from a calendar day must NOT offer delete_tag.
	for _, q := range []string{
		"Lösche die doppelte Aktivität vom selben Tag",
		"Lösche den Lauf von dem Tag, an dem es regnete",
	} {
		p := BuildToolPlan(q, &profile, fullPrefs)
		if containsToolName(p.Tools, "delete_tag") {
			t.Fatalf("%q unexpectedly exposed delete_tag: %#v", q, p.Tools)
		}
	}

	// L4: "wie jeden Dienstag" must stay single tag_activity, not bulk_tag_activities.
	weekdayTag := BuildToolPlan("Tagge meinen Lauf von heute mit Intervall, wie jeden Dienstag", &profile, fullPrefs)
	if !containsToolName(weekdayTag.Tools, "tag_activity") || containsToolName(weekdayTag.Tools, "bulk_tag_activities") {
		t.Fatalf("weekday tag tools = %#v, want tag_activity only", weekdayTag.Tools)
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

func TestBuildToolPlanCrossDomainAndLargeProfileBroadScope(t *testing.T) {
	small := GetProfile("small", "", nil)
	cross := BuildToolPlan("Wie waren mein HRV und meine Trainingsbelastung letzte Woche?", &small, &ChatPreferences{})
	if !containsToolName(cross.Tools, "get_health_status") || !containsToolName(cross.Tools, "get_training_load") {
		t.Fatalf("cross-domain health+training tools = %#v, want both get_health_status and get_training_load", cross.Tools)
	}

	large := GetProfile("large", "", nil)
	largePlan := BuildToolPlan("Wie viele Gipfel habe ich bestiegen?", &large, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"create_gear", "delete_tag"},
	})
	if !largePlan.BroadToolScope {
		t.Fatal("large profile (UseRouter=false) must set BroadToolScope=true")
	}
	if len(largePlan.Intent.Domains) > 2 {
		t.Fatalf("large Intent.Domains = %#v, want <= 2 scored domains for focused skill loading", largePlan.Intent.Domains)
	}
	if len(largePlan.Tools) != large.MaxTools {
		t.Fatalf("len(largePlan.Tools) = %d, want %d", len(largePlan.Tools), large.MaxTools)
	}
	for _, forbidden := range []string{"create_gear", "delete_tag"} {
		if containsToolName(largePlan.Tools, forbidden) {
			t.Fatalf("read-only large plan exposed write tool %q: %#v", forbidden, largePlan.Tools)
		}
	}
	// Core DB read tools must fill before capability-gated tools like get_isochrone.
	if containsToolName(largePlan.Tools, "get_isochrone") {
		t.Fatalf("capability-gated get_isochrone should not occupy first %d broad slots on non-routing query: %#v", large.MaxTools, largePlan.Tools)
	}
}

func hasToolOmission(values []ToolOmission, name, reason string) bool {
	for _, value := range values {
		if value.Name == name && value.Reason == reason {
			return true
		}
	}
	return false
}

func TestBuildToolPlanUsesBulkTagToolForBulkTagRequest(t *testing.T) {
	profile := GetProfile("small", "", nil)
	plan := BuildToolPlan("Fuege Tag Kurz bei allen Radfahrten unter 10 km hinzu", &profile, &ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"bulk_tag_activities", "delete_tag", "create_gear"},
	})
	if plan.Intent.Operation != IntentBulkUpdate {
		t.Fatalf("operation = %s, want bulk_update; intent=%#v", plan.Intent.Operation, plan.Intent)
	}
	if !containsToolName(plan.Tools, "bulk_tag_activities") {
		t.Fatalf("tools = %#v, want bulk_tag_activities", plan.Tools)
	}
	if containsToolName(plan.Tools, "delete_tag") || containsToolName(plan.Tools, "create_gear") {
		t.Fatalf("tools = %#v, did not want unrelated writes", plan.Tools)
	}
}

func TestBuildToolPlanKeepsRoutingRequiredToolsOverMaxTools(t *testing.T) {
	profile := GetProfile("small", "", map[string]any{"max_tools": 4})
	query := "Plane eine Route von synthetischem Startort zu synthetischem Zielort und nenne die Luftlinie."
	plan := BuildToolPlan(query, &profile, &ChatPreferences{})
	for _, want := range []string{"get_agent_service_status", "geocode_place", "resolve_user_location", "resolve_route_place", "analyze_route_points", "get_routing_coverage", "list_routing_profiles", "plan_route_between"} {
		if !containsToolName(plan.Tools, want) {
			t.Fatalf("tools = %#v, want required routing tool %q", plan.Tools, want)
		}
	}
}
