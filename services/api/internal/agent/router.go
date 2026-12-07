package agent

import (
	"sort"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type RouteResult struct {
	Domains    []string
	Confidence float64
}

type suffixRule struct {
	suffix   string
	minRunes int
	exclude  []string
}

type domainRuleSet struct {
	words    []string
	prefixes []string
	suffixes []suffixRule
	extra    func(normalizedQuery, rawQuery string) int
}

var domainRules = map[string]domainRuleSet{
	"activities": {
		words: []string{
			"lauf", "laufen", "läufe", "laeufe", "joggen", "gelaufen",
			"rad", "biken", "bike", "gefahren",
			"tour", "touren", "fahrt", "fahrten",
			"mtb", "gravel",
			"e-bike", "ebike", "e bike", "electric", "elektrisch",
			"indoor", "virtuell", "virtual", "commute",
			"trail", "trails",
			"wann war", "when was", "wie oft", "how often",
			"schnellste", "fastest", "längste", "laengste", "longest",
			"kürzeste", "kuerzeste", "shortest", "weiteste", "furthest",
			"record", "records",
			"trend", "trends", "pro jahr", "pro monat", "jahresvergleich",
			"regel", "regeln", "rule", "rules", "dry-run", "dry run", "vorschau", "preview",
			"run", "runs", "running", "ride", "rides", "hike", "hikes", "swim", "swims",
			"activity", "activities", "workout", "workouts",
			"training", "trainings",
			"job", "jobs", "auftrag", "background",
		},
		prefixes: []string{
			"aktivität", "aktivitaet", "radfahr", "radtour", "fahrrad",
			"mountainbike", "pendel", "zeitreihe", "bestwert",
			"automatisier", "automation", "wanderung", "schwimm",
		},
		extra: func(_ string, rawQuery string) int {
			if sport.QueryContainsKnownSport(rawQuery) {
				return 1
			}
			return 0
		},
	},
	"health": {
		words: []string{
			"hrv", "rmssd", "geschlafen", "schlafen", "erholt", "puls",
			"readiness", "bereitschaft",
			"müde", "muede", "erschöpft", "erschoepft",
			"krank", "erkältung", "erkaeltung", "infekt",
			"stress", "gestresst", "body battery", "spo2", "sauerstoff",
			"gewicht", "weight", "sleep", "resting hr", "health", "body fat", "body_fat",
		},
		prefixes: []string{
			"herzratenvariab", "herzfrequenzvariab", "schlaf", "erholung",
			"ruhepuls", "herzfrequenz", "müdigkeit", "muedigkeit",
			"körperfett", "koerperfett", "körpergewicht", "koerpergewicht", "gesundheit",
		},
	},
	"training": {
		words: []string{
			"ctl", "atl", "tsb", "tss", "form", "fitness",
			"ermüdung", "ermuedung", "tempo", "zone", "zonen",
			"acwr", "workload", "überlastet", "ueberlastet",
			"threshold", "ftp", "vo2max",
		},
		prefixes: []string{
			"belastung", "trainingsbelast", "trainingsplan", "trainingsform",
			"tagesform", "intervall", "tempolauf", "herzfrequenzzone",
			"periodisier", "übertraining", "uebertraining",
		},
	},
	"gear": {
		words: []string{
			"rad", "räder", "raeder", "rädern", "raedern", "bike", "bikes",
			"equipment", "gear", "verschleiß", "verschleiss", "abnutzung",
			"km-stand", "kilometerstand", "helm", "helme", "brille", "garmin",
			"batterie", "akku", "material", "reparatur",
			"fällig", "faellig", "überfällig", "ueberfaellig",
			"service", "ausgemustert", "retired", "eingelagert", "stored",
			"shoes", "shoe", "chain", "tire", "tires", "cassette",
		},
		prefixes: []string{
			"schuh", "laufschuh", "fahrrad", "fahrräd", "fahrraed",
			"rennrad", "rennräd", "rennraed", "gravelrad", "gravelräd", "gravelraed",
			"trekkingrad", "pendelrad", "stadtrad", "tourenrad", "crossrad", "lastenrad", "zeitfahrrad",
			"ausrüstung", "ausruestung", "wartung", "kette", "reifen", "kassette",
			"bremsbelag", "bremsbeläg", "bremsbelaeg", "komponent", "bauteil", "anbauteil",
			"fahrradhelm", "skihelm", "radhelm", "servicehistorie",
		},
		suffixes: []suffixRule{
			{suffix: "fahrrad", minRunes: 7},
			{suffix: "rennrad", minRunes: 7},
			{suffix: "gravelrad", minRunes: 9},
			{suffix: "bike", minRunes: 6},
			{suffix: "schuh", minRunes: 5},
			{suffix: "schuhe", minRunes: 6},
		},
		extra: func(q string, _ string) int {
			if hasGearWatchWord(q) {
				return 1
			}
			return 0
		},
	},
	"documents": {
		words: []string{
			"pdf", "ocr", "markdown", "textauszug", "extrahiert",
			"garantie", "handbuch", "manual", "anleitung",
			"invoice", "receipt", "document", "documents",
		},
		prefixes: []string{
			"dokument", "rechnung", "beleg", "quittung",
		},
	},
	"geo": {
		words: []string{
			"berg", "berge", "summit", "summits", "pass", "pässe", "paesse",
			"bestiegen", "fluss", "flüsse", "fluesse", "bach", "gewässer", "gewaesser",
			"forst", "alm", "alpen", "einkehr", "restaurant", "café", "cafe", "gasthaus",
			"höhe", "hoehe", "aufstieg", "route", "routen", "strecke",
			"ort", "orte", "orten", "region", "stadt", "karte",
			"poi", "pois", "brunnen", "trinkwasser", "wasserstelle",
			"terrain", "untergrund", "bodenbelag", "oberfläche", "oberflaeche",
		},
		prefixes: []string{
			"gipfel", "passüberquerung", "passueberquerung", "gebirgspass",
			"alpenpass", "bergpass", "besteigung", "wald", "wälder", "waelder",
			"hütte", "huette", "höhenmeter", "hoehenmeter", "bergtour",
			"startort", "zielort", "standort", "wohnort",
		},
		suffixes: []suffixRule{
			{suffix: "gipfel", minRunes: 6},
			{suffix: "hütte", minRunes: 5},
			{suffix: "huette", minRunes: 6},
			{suffix: "alm", minRunes: 6},
			{suffix: "berg", minRunes: 6},
		},
		extra: func(q string, _ string) int {
			if hasGermanLakeWord(q) {
				return 1
			}
			return 0
		},
	},
	"segments": {
		words: []string{
			"pr", "prs", "personal record", "rekord", "rekorde",
			"runde", "runden", "lap", "laps", "leaderboard", "rangliste",
			"effort", "efforts",
		},
		prefixes: []string{
			"segment", "bestzeit",
		},
	},
	"photos": {
		words: []string{
			"tier", "tiere", "tieren", "landschaft", "gesehen",
			"steinbock", "murmeltier", "panorama",
			"photo", "photos", "bild", "bilder", "bildern", "foto", "fotos",
		},
		prefixes: []string{
			"foto", "tierfoto", "wildtier",
		},
	},
	"routing": {
		words: []string{
			"route", "routen", "navigation", "wegpunkt", "wegpunkte", "waypoint", "waypoints",
			"plane", "planen", "geplant", "strecke", "strecken", "weg", "wege", "pfad", "pfade",
			"isochrone", "isochronen", "erreichbar", "erreichbarkeit", "reichweite", "einzugsgebiet",
			"wie weit", "entfernt", "distanz", "distance",
			"gps-punkt", "gps punkt", "luftlinie",
			"wie komme ich", "kürzester weg", "kuerzester weg", "direkter weg", "direkte route",
			"schönste route", "schoenste route", "round trip", "point to point",
			"hin und zurück", "hin und zurueck",
			"sac", "mtb skala", "steigung", "anstieg", "aufstieg", "ascent", "elevation",
			"s0", "s1", "s2", "s3", "s4", "s5", "t1", "t2", "t3", "t4", "t5", "t6",
			"asphalt", "schotter", "profil", "profile", "routing profile", "profilvariante",
			"gelände", "gelaende", "gravel", "trail",
			"wenig verkehr", "verkehrsarm", "viel wald",
			"river", "lake", "weather", "regen", "wind", "temperatur",
			"e-bike", "ebike", "e bike", "electric", "elektrisch",
			"indoor", "virtuell", "virtuelle", "virtual",
			"pendeln", "commute",
			"poi", "pois", "einkehr", "brunnen", "trinkwasser",
		},
		prefixes: []string{
			"routenplan", "routenprofil", "routingprofil", "routing",
			"wanderung planen", "radtour planen", "tour planen",
			"koordinate", "abdeckung", "zwischenpunkt",
			"rundtour", "rundroute", "rundkurs", "zielroute", "ziel route", "goal route",
			"schwierigkeit", "wald", "forstweg", "waldweg", "wanderweg", "radweg",
			"schotterweg", "rundweg", "wetter", "pendelroute",
			"standort", "startort", "zielort", "startpunkt", "zielpunkt",
			"schön", "schoen",
		},
		suffixes: []suffixRule{
			{suffix: "route", minRunes: 5},
			{suffix: "tour", minRunes: 6},
			{suffix: "weg", minRunes: 6, exclude: []string{"wegen", "bewegung", "bewegen", "abwegig", "überwiegend", "ueberwiegend"}},
			{suffix: "trail", minRunes: 5},
		},
		extra: func(q string, _ string) int {
			if hasGermanLakeWord(q) {
				return 1
			}
			return 0
		},
	},
}

var DomainTools = map[string][]string{
	"activities": {"query_activities", "preview_activity_selection", "aggregate_stats", "aggregate_time_series", "query_records", "compare_periods", "get_activity_detail", "get_gear_for_activity", "dry_run_rule", "resolve_entity", "get_background_job_status"},
	"health":     {"get_health_status", "get_analytics"},
	"training":   {"get_training_load", "aggregate_time_series", "compare_periods", "get_analytics"},
	"gear": {
		"find_gear", "get_gear_stats", "get_gear_for_activity", "get_gear_documents", "search_documents",
		"gear_list", "gear_component_detail", "gear_service_events", "gear_summary", "query_gear_maintenance",
	},
	"documents": {"search_documents", "get_gear_documents", "find_gear", "resolve_entity"},
	"geo": {
		"query_geo_features", "query_activity_geo_context", "search_routes",
		"search_pois_nearby", "search_trails_by_difficulty", "query_activity_terrain_summary",
		"resolve_entity",
	},
	"segments": {"query_segments", "resolve_entity"},
	"photos":   {"search_photos_by_content"},
	"routing": {
		"resolve_user_location", "geocode_place", "resolve_route_place", "resolve_route_feature",
		"get_agent_service_status", "get_routing_coverage", "analyze_route_points",
		"list_routing_profiles", "plan_route_between", "plan_route", "suggest_route_goal",
		"query_weather_at_point_time", "query_activity_terrain_summary",
		"search_pois_nearby", "search_trails_by_difficulty", "search_pois_on_route", "get_isochrone",
		"query_geo_features", "search_routes", "query_coverage", "resolve_entity",
	},
}

var GlobalTools = []string{"run_sql"}
var AllDomains = []string{"activities", "health", "training", "gear", "documents", "geo", "segments", "photos", "routing"}

func RouteQuery(query string, profile *ModelProfile) RouteResult {
	if profile == nil {
		p := GetProfile("small", "", nil)
		profile = &p
	}
	if !profile.UseRouter {
		return RouteResult{Domains: append([]string(nil), AllDomains...), Confidence: 1.0}
	}
	domains, confidence, _ := scoreDomains(query)
	return RouteResult{Domains: domains, Confidence: confidence}
}

func scoreDomains(query string) ([]string, float64, bool) {
	q := normalizeQuery(query)
	scores := make(map[string]int)
	for domain, rules := range domainRules {
		for _, w := range rules.words {
			if hasWord(q, w) {
				scores[domain]++
			}
		}
		for _, p := range rules.prefixes {
			if hasWordPrefix(q, p) {
				scores[domain]++
			}
		}
		for _, s := range rules.suffixes {
			if hasWordSuffix(q, s.suffix, s.minRunes, s.exclude...) {
				scores[domain]++
			}
		}
		if rules.extra != nil {
			if delta := rules.extra(q, query); delta > 0 {
				scores[domain] += delta
			}
		}
	}
	applyIntentBoosts(q, scores)

	if len(scores) == 0 && hasAnyWord(q, "letzte", "letzten", "letztes", "last", "latest", "recent") {
		scores["activities"]++
	}

	if len(scores) == 0 {
		return []string{"activities", "health"}, 0.3, true
	}

	domains := make([]string, 0, len(scores))
	for domain := range scores {
		domains = append(domains, domain)
	}
	sort.SliceStable(domains, func(i, j int) bool {
		if scores[domains[i]] == scores[domains[j]] {
			return domains[i] < domains[j]
		}
		return scores[domains[i]] > scores[domains[j]]
	})
	if len(domains) > 1 && domains[0] == "routing" && scores["routing"] >= scores[domains[1]]+3 {
		domains = domains[:1]
	}
	if len(domains) > 2 {
		domains = domains[:2]
	}
	confidence := 0.7
	if scores[domains[0]] >= 2 {
		confidence = 0.9
	}
	return domains, confidence, false
}

func applyIntentBoosts(q string, scores map[string]int) {
	if hasWordPrefix(q, "bestzeit") ||
		hasAnyWord(q, "pr", "personal record", "persönlicher rekord", "persoenlicher rekord", "schnellste zeit") {
		scores["segments"] += 5
	}
	if (hasAnyWord(q, "route", "routen", "tour", "touren", "strecke", "strecken") ||
		hasAnyWordPrefix(q, "radtour", "wanderung", "wanderroute", "radroute")) &&
		hasAnyWord(q, "von", "ab", "nach", "zu", "zum", "zur", "zwischen") {
		scores["routing"] += 2
	}
	if hasAnyWord(q, "wie weit", "entfernt", "distanz", "distance", "luftlinie") &&
		hasAnyWord(q, "von", "nach", "zu", "zum", "zur", "zwischen") &&
		!hasAnyWord(q, "nach distanz", "nach länge", "nach laenge", "nach zeit", "nach datum") {
		scores["routing"] += 4
	}
	if (hasAnyWord(q, "luftlinie", "gps-punkt", "gps punkt") ||
		hasAnyWordPrefix(q, "koordinate", "abdeckung", "routing-abdeckung")) &&
		(hasAnyWord(q, "ort", "orte", "route", "routen", "punkt", "gps") || hasAnyWordPrefix(q, "zwischenpunkt")) {
		scores["routing"] += 3
	}
	if (hasAnyWord(q, "weather", "regen", "wind", "temperatur") || hasWordPrefix(q, "wetter")) &&
		(hasAnyWord(q, "gps", "punkt", "route", "routen", "um") || hasAnyWordPrefix(q, "koordinate", "ort")) {
		scores["routing"] += 3
	}
	if (hasAnyWord(q, "direkt", "direkte", "direkter", "hin und zurück", "hin und zurueck") ||
		hasAnyWordPrefix(q, "rundtour", "rundroute", "rundkurs", "zielroute")) &&
		hasAnyWord(q, "plane", "planen", "route", "routen", "strecke", "tour") {
		scores["routing"] += 2
	}
	if isRoutePOIQuery(q) {
		scores["routing"] += 3
	}
}

func appendUniqueToolNames(base []string, names ...string) []string {
	for _, name := range names {
		if !containsToolName(base, name) {
			base = append(base, name)
		}
	}
	return base
}

func isPointToPointRoutingQuery(q string) bool {
	return (hasAnyWord(q, "wie weit", "entfernt", "distanz", "distance", "luftlinie", "route", "routen", "strecke", "plane", "planen") ||
		hasAnyWordPrefix(q, "radtour", "wanderung", "wanderroute", "radroute")) &&
		hasAnyWord(q, "von", "nach", "zu", "zum", "zur", "zwischen")
}

func isDistanceOnlyRoutingQuery(q string) bool {
	return hasAnyWord(q, "wie weit", "entfernt", "distanz", "distance", "luftlinie") &&
		hasAnyWord(q, "von", "nach", "zu", "zum", "zur", "zwischen") &&
		!hasAnyWord(q, "route", "routen", "plane", "planen", "strecke", "isochrone", "isochronen") &&
		!hasAnyWordPrefix(q, "routenplan", "rundtour", "rundroute", "radtour", "wanderung")
}

func isRoutingWeatherQuery(q string) bool {
	return hasAnyWord(q, "weather", "regen", "wind", "temperatur") || hasWordPrefix(q, "wetter")
}

func isRoutingCoverageQuery(q string) bool {
	if hasAnyWord(q, "abdeckung", "coverage", "rd5", "tiles", "osm", "höhenmodell", "hoehenmodell") ||
		hasAnyWordPrefix(q, "routing-abdeckung", "dem-daten", "dem-tiles") {
		return true
	}
	return hasWord(q, "dem") && hasAnyWord(q, "abdeckung", "coverage", "daten", "tiles", "höhe", "hoehe", "raster", "rd5", "routing")
}

func isRoutingGoalQuery(q string) bool {
	if hasAnyWord(q,
		"round trip", "ziel route", "goal route", "wald", "fluss", "flüsse", "fluesse",
		"sac", "mtb skala",
		"s0", "s1", "s2", "s3", "s4", "s5", "t1", "t2", "t3", "t4", "t5", "t6",
	) || hasAnyWordPrefix(q, "rundtour", "rundroute", "rundkurs", "zielroute", "wald") {
		return true
	}
	return hasGermanLakeWord(q)
}

func isIsochroneQuery(q string) bool {
	return hasAnyWord(q, "isochrone", "isochronen", "erreichbar", "erreichbarkeit", "reichweite", "einzugsgebiet")
}

func isRoutePOIQuery(q string) bool {
	hasPOI := hasAnyWord(q, "poi", "pois", "einkehr", "brunnen", "trinkwasser", "wasserstelle", "café", "cafe", "restaurant", "gasthaus", "alm") ||
		hasAnyWordPrefix(q, "hütte", "huette")
	if !hasPOI {
		return false
	}
	return hasAnyWord(q, "route", "routen", "strecke", "entlang", "unterwegs", "auf der route", "an der route") ||
		hasAnyWordPrefix(q, "routenplan", "rundtour", "rundroute")
}

func containsToolName(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
