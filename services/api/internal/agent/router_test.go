package agent

import (
	"reflect"
	"testing"
)

func TestRouteQueryMatchesPythonRouterCases(t *testing.T) {
	small := GetProfile("small", "", nil)
	tests := []struct {
		query      string
		wantDomain string
	}{
		{"Wie viele Gipfel habe ich bestiegen?", "geo"},
		{"Wie ist mein HRV-Trend?", "health"},
		{"Wann war mein letzter Lauf?", "activities"},
		{"When was my last swim?", "activities"},
		{"Wie viele km haben meine Schuhe?", "gear"},
		{"Wie ist meine CTL?", "training"},
		{"Was ist meine Bestzeit auf dem Segment?", "segments"},
		{"Plane mir eine E-Bike Route", "routing"},
		{"Zeig mir Fotos mit Steinbock", "photos"},
		{"Suche in meinen Rechnungen nach GX Kette", "documents"},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			got := RouteQuery(tt.query, &small)
			if !containsString(got.Domains, tt.wantDomain) {
				t.Fatalf("domains = %#v, want %q", got.Domains, tt.wantDomain)
			}
			if len(got.Domains) > 2 {
				t.Fatalf("domains = %#v, want max 2", got.Domains)
			}
		})
	}
}

func TestRouteQueryAvoidsSubstringFalsePositives(t *testing.T) {
	small := GetProfile("small", "", nil)
	tests := []struct {
		name         string
		query        string
		rejectDomain string
	}{
		{"pr inside April", "Wie viel bin ich im April gelaufen?", "segments"},
		{"ort inside Sport", "Welcher Sport hat die meisten Kilometer?", "geo"},
		{"rad inside Marathon", "Wann war mein letzter Marathon?", "gear"},
		{"uhr as clock time", "Wie war das Wetter an diesem GPS-Punkt um 14 Uhr?", "gear"},
		{"english see not german lake", "Can I see my last run?", "geo"},
		{"english seen not german lake", "Have you seen my recent activities?", "routing"},
		{"german dem not DEM coverage", "Was ist meine Bestzeit auf dem Segment?", "routing"},
		{"german wegen not weg", "Wie viele Läufe habe ich wegen Krankheit verpasst?", "routing"},
		{"past tour huts not routing POI", "Welche Hütten habe ich auf meiner Tour besucht?", "routing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RouteQuery(tt.query, &small)
			if containsString(got.Domains, tt.rejectDomain) {
				t.Fatalf("RouteQuery(%q) = %#v, unexpectedly matched %q", tt.query, got.Domains, tt.rejectDomain)
			}
		})
	}
	if isRoutingCoverageQuery(normalizeQuery("Was ist meine Bestzeit auf dem Segment?")) {
		t.Fatal("German article 'dem' must not trigger isRoutingCoverageQuery")
	}
	if !isRoutingCoverageQuery(normalizeQuery("Haben wir DEM-Daten und Routing-Abdeckung für diese Region?")) {
		t.Fatal("explicit DEM coverage query should trigger isRoutingCoverageQuery")
	}
}

func TestRouteQueryMatchesSubjectiveRoutingPhrases(t *testing.T) {
	small := GetProfile("small", "", nil)
	tests := []string{
		"Plane mir eine schoene Gravel-Runde mit wenig Verkehr",
		"Ich brauche eine Pendeln-Route",
		"Finde eine Trail-Route mit viel Wald",
		"Plane eine Radtour von Startort nach Zielort an einem See vorbei",
		"Ich brauche eine direkte Route von Dorf A zum Waldsee",
		"Finde eine Rundtour mit Fluss, Wald und moderatem Anstieg",
	}
	for _, query := range tests {
		t.Run(query, func(t *testing.T) {
			got := RouteQuery(query, &small)
			if !containsString(got.Domains, "routing") {
				t.Fatalf("domains = %#v, want routing", got.Domains)
			}
		})
	}
}

func TestRouteQueryMatchesRoutingDiagnosticsAndExternalLookupPhrases(t *testing.T) {
	small := GetProfile("small", "", nil)
	tests := []string{
		"Plane eine Rundtour ab meinem gespeicherten Standort mit hohem Waldanteil",
		"Finde die Koordinaten für einen unbekannten Ort und prüfe die Routing-Abdeckung",
		"Wie weit ist es Luftlinie von einem Startpunkt zu einem Zielpunkt?",
		"Plane eine Route mit maximal S2 und SAC T3",
		"Wie war das Wetter an diesem GPS-Punkt um 14 Uhr?",
		"Plane eine Route nach Berlin, aber sag mir wenn Zwischenpunkte nötig sind",
	}
	for _, query := range tests {
		t.Run(query, func(t *testing.T) {
			got := RouteQuery(query, &small)
			if !containsString(got.Domains, "routing") {
				t.Fatalf("domains = %#v, want routing", got.Domains)
			}
		})
	}
}

func TestRoutingPlanIncludesPlanningToolsWithoutWrites(t *testing.T) {
	small := GetProfile("small", "", nil)
	plan := keywordPreselection("Plane eine direkte Wanderroute von Startort zu einem See", small)
	if len(plan.KeywordDomains) == 0 || plan.KeywordDomains[0] != "routing" {
		t.Fatalf("domains = %#v, want routing first", plan.KeywordDomains)
	}
	for _, want := range []string{
		"get_agent_service_status",
		"geocode_place",
		"resolve_user_location",
		"resolve_route_place",
		"resolve_route_feature",
		"get_routing_coverage",
		"analyze_route_points",
		"list_routing_profiles",
		"plan_route_between",
		"suggest_route_goal",
	} {
		if !containsString(plan.KeywordReads, want) {
			t.Fatalf("tools = %#v, want %q", plan.KeywordReads, want)
		}
	}
	if len(plan.KeywordWrites) != 0 {
		t.Fatalf("writes = %#v, did not want write candidates for a planning question", plan.KeywordWrites)
	}
}

func TestKeywordPreselectionNarrowsPointToPointRouting(t *testing.T) {
	small := GetProfile("small", "", nil)
	query := "Wie weit ist die Strecke von einem Startpunkt zu einem Zielpunkt, und kannst du eine MTB-Route planen?"
	plan := keywordPreselection(query, small)
	if len(plan.KeywordDomains) == 0 || plan.KeywordDomains[0] != "routing" {
		t.Fatalf("domains = %#v, want routing first", plan.KeywordDomains)
	}
	for _, want := range []string{
		"get_agent_service_status",
		"geocode_place",
		"resolve_user_location",
		"resolve_route_place",
		"get_routing_coverage",
		"analyze_route_points",
		"list_routing_profiles",
		"plan_route_between",
	} {
		if !containsString(plan.KeywordReads, want) {
			t.Fatalf("tools = %#v, want %q", plan.KeywordReads, want)
		}
	}
	for _, reject := range []string{
		"query_activities",
		"run_sql",
		"query_weather_at_point_time",
		"search_pois_nearby",
		"resolve_entity",
	} {
		if containsString(plan.KeywordReads, reject) {
			t.Fatalf("tools = %#v, did not want %q for point-to-point routing", plan.KeywordReads, reject)
		}
	}
}

func TestKeywordPreselectionNarrowsPlainPlaceDistanceQuestion(t *testing.T) {
	small := GetProfile("small", "", nil)
	query := "Wie weit ist Beispielort A von Beispielort B entfernt?"
	plan := keywordPreselection(query, small)
	if len(plan.KeywordDomains) == 0 || plan.KeywordDomains[0] != "routing" {
		t.Fatalf("domains = %#v, want routing first", plan.KeywordDomains)
	}
	for _, want := range []string{
		"get_agent_service_status",
		"geocode_place",
		"resolve_user_location",
		"resolve_route_place",
		"analyze_route_points",
	} {
		if !containsString(plan.KeywordReads, want) {
			t.Fatalf("tools = %#v, want %q", plan.KeywordReads, want)
		}
	}
	for _, reject := range []string{"get_routing_coverage", "list_routing_profiles", "plan_route_between", "resolve_route_feature"} {
		if containsString(plan.KeywordReads, reject) {
			t.Fatalf("tools = %#v, did not want %q for a distance-only question", plan.KeywordReads, reject)
		}
	}
	if len(plan.KeywordReads) != 5 {
		t.Fatalf("tools = %#v, want exactly 5 compact tools for distance-only question", plan.KeywordReads)
	}
}

func TestKeywordPreselectionKeepsWeatherToolForMixedRoutingWeatherIntent(t *testing.T) {
	small := GetProfile("small", "", nil)
	query := "Plane eine MTB-Route von einem Startpunkt zu einem Zielpunkt und prüfe das Wetter am Ziel."
	plan := keywordPreselection(query, small)

	for _, want := range []string{"plan_route_between", "query_weather_at_point_time"} {
		if !containsString(plan.KeywordReads, want) {
			t.Fatalf("tools = %#v, want mixed-intent tool %q", plan.KeywordReads, want)
		}
	}
}

func TestKeywordPreselectionKeepsGoalToolsAlongsidePointToPoint(t *testing.T) {
	small := GetProfile("small", "", nil)
	query := "Plane eine Rundtour von einem Startpunkt zu einem Zielpunkt mit viel Wald und See."
	plan := keywordPreselection(query, small)

	for _, want := range []string{"suggest_route_goal", "resolve_route_feature", "plan_route_between"} {
		if !containsString(plan.KeywordReads, want) {
			t.Fatalf("tools = %#v, want routing goal/point tool %q", plan.KeywordReads, want)
		}
	}
}

func TestRouteQueryPrioritizesSegmentBestzeitOverActivityTitleSearch(t *testing.T) {
	small := GetProfile("small", "", nil)
	plan := keywordPreselection("Wann bin ich meine Bestzeit auf dem Forsttrail gefahren?", small)
	if len(plan.KeywordDomains) == 0 || plan.KeywordDomains[0] != "segments" {
		t.Fatalf("domains = %#v, want segments first", plan.KeywordDomains)
	}
	if len(plan.KeywordReads) == 0 || plan.KeywordReads[0] != "query_segments" {
		t.Fatalf("tools = %#v, want query_segments first", plan.KeywordReads)
	}
}

func TestRouteQueryPrioritizesSegmentPROverRoutingKeywords(t *testing.T) {
	small := GetProfile("small", "", nil)
	plan := keywordPreselection("Habe ich einen Segment PR auf der direkten Route am Waldsee?", small)
	if len(plan.KeywordDomains) == 0 || plan.KeywordDomains[0] != "segments" {
		t.Fatalf("domains = %#v, want segments first", plan.KeywordDomains)
	}
	if len(plan.KeywordReads) == 0 || plan.KeywordReads[0] != "query_segments" {
		t.Fatalf("tools = %#v, want query_segments first", plan.KeywordReads)
	}
}

func TestRouteQueryFallbackAndLargeProfile(t *testing.T) {
	small := GetProfile("small", "", nil)
	if got := RouteQuery("Hallo", &small); !reflect.DeepEqual(got.Domains, []string{"activities", "health"}) || got.Confidence != 0.3 {
		t.Fatalf("fallback = %+v", got)
	}

	large := GetProfile("large", "", nil)
	got := RouteQuery("Wie viele Gipfel?", &large)
	if !reflect.DeepEqual(got.Domains, AllDomains) || got.Confidence != 1.0 {
		t.Fatalf("large route = %+v, want all domains", got)
	}
}

func TestKeywordPreselectionAddsRunSQLOnlyWhenEnabled(t *testing.T) {
	small := GetProfile("small", "", nil)
	plan := keywordPreselection("Vergleiche MTB vs Gravel nach Sportart", small)
	if !containsString(plan.KeywordReads, "run_sql") {
		t.Fatalf("tools = %#v, want run_sql for analytical query on small", plan.KeywordReads)
	}

	tiny := GetProfile("tiny", "", nil)
	plan = keywordPreselection("Vergleiche MTB vs Gravel nach Sportart", tiny)
	if containsString(plan.KeywordReads, "run_sql") {
		t.Fatalf("tools = %#v, did not want run_sql when EnableSQLAgent is false", plan.KeywordReads)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
