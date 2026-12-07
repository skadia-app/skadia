package agent

import (
	"strings"
	"unicode/utf8"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
)

type IntentOperation string

const (
	IntentRead       IntentOperation = "read"
	IntentCreate     IntentOperation = "create"
	IntentUpdate     IntentOperation = "update"
	IntentDelete     IntentOperation = "delete"
	IntentBulkUpdate IntentOperation = "bulk_update"
	IntentPlan       IntentOperation = "plan"
	IntentSave       IntentOperation = "save"
)

type IntentEntity string

const (
	EntityActivity IntentEntity = "activity"
	EntityHealth   IntentEntity = "health"
	EntityGear     IntentEntity = "gear"
	EntityGearPart IntentEntity = "gear_component"
	EntityGearSet  IntentEntity = "gear_setup"
	EntityTag      IntentEntity = "tag"
	EntityRule     IntentEntity = "automation_rule"
	EntitySegment  IntentEntity = "segment"
	EntityRoute    IntentEntity = "route"
	EntityWeather  IntentEntity = "weather"
	EntityDocument IntentEntity = "document"
	EntityPhoto    IntentEntity = "photo"
	EntityUnknown  IntentEntity = "unknown"
)

type AgentIntent struct {
	Operation      IntentOperation
	Domains        []string
	Entities       []IntentEntity
	WriteRequested bool
	IsBulk         bool
	IsFallback     bool
	ExpansionLevel int
	Reason         string
}

func (intent AgentIntent) DebugLabel() string {
	parts := []string{string(intent.Operation)}
	if len(intent.Domains) > 0 {
		parts = append(parts, strings.Join(intent.Domains, "+"))
	}
	if len(intent.Entities) > 0 {
		entities := make([]string, 0, len(intent.Entities))
		for _, entity := range intent.Entities {
			entities = append(entities, string(entity))
		}
		parts = append(parts, strings.Join(entities, "+"))
	}
	return strings.Join(parts, ":")
}

func ClassifyAgentIntent(query string, _ *ModelProfile) AgentIntent {
	// Always use scored domains (max 2) so skill loading stays focused even
	// when profile.UseRouter == false (large profile); broad tool selection is
	// controlled separately by ToolPlan.BroadToolScope.
	domains, _, isFallback := scoreDomains(query)
	if len(domains) == 0 {
		domains = []string{"activities"}
	}
	q := normalizeQuery(query)
	entities := inferIntentEntities(q, domains, isFallback)
	op, write, isBulk := classifyOperation(q, entities)

	return AgentIntent{
		Operation:      op,
		Domains:        domains,
		Entities:       entities,
		WriteRequested: write,
		IsBulk:         isBulk,
		IsFallback:     isFallback,
		Reason:         "intent-router",
	}
}

func isReadOnlyQuestion(q string) bool {
	first := firstWordOf(q)
	switch first {
	case "wann", "wie", "was", "welche", "welcher", "welches", "wo", "wer",
		"warum", "wieso", "weshalb", "wieviel", "wieviele",
		"what", "when", "where", "which", "how", "who", "why":
	default:
		return false
	}
	if hasAnyWord(q, "kannst du", "könntest du", "koenntest du", "bitte", "please", "can you", "could you") {
		return false
	}
	return true
}

func hasBulkScope(q string) bool {
	if hasAnyWord(q,
		"alle", "allen", "aller",
		"mehrere", "mehreren", "sämtliche", "saemtliche",
		"bulk", "batch",
		"rückwirkend", "rueckwirkend", "retroactive", "retroactively",
		"all", "every", "each",
	) {
		return true
	}
	// "jede"/"jeden"/"jeder" only signals bulk when not part of a recurring
	// calendar expression ("jeden Dienstag", "jeden Tag", "jede Woche").
	if hasAnyWord(q, "jede", "jeden", "jeder") &&
		!hasAnyWord(q,
			"wie jeden", "wie jede",
			"jeden tag", "jede woche", "jeden monat", "jedes jahr",
			"jeden montag", "jeden dienstag", "jeden mittwoch", "jeden donnerstag",
			"jeden freitag", "jeden samstag", "jeden sonntag",
			"jeden morgen", "jeden abend",
		) {
		return true
	}
	return false
}

func hasRecomputeContext(q string) bool {
	hasRecomputeVerb := hasAnyWord(q, "recompute", "neuberechnen", "neuberechnung") ||
		hasWord(q, "neu berechnen") ||
		(hasWord(q, "berechne") && hasWord(q, "neu"))
	if !hasRecomputeVerb {
		return false
	}
	return hasAnyWord(q, "gear", "fahrrad", "km-stand", "kilometer", "lift", "lifte", "skilift", "gear_usage", "lift_stats") ||
		hasAnyWordPrefix(q, "ausrüstung", "ausruestung", "schuh", "skitour", "ski", "nutzung", "aktivität", "aktivitaet")
}

func hasRecordImperative(q string, entities []IntentEntity) bool {
	if !hasWord(q, "record") {
		return false
	}
	if !containsIntentEntity(entities, EntityHealth) && !containsIntentEntity(entities, EntityGearPart) {
		return false
	}
	if hasAnyWord(q, "my record", "personal record", "best record", "new record", "fastest record", "longest record", "world record", "pr record") {
		return false
	}
	return strings.HasPrefix(q, "record ") ||
		hasAnyWord(q, "please record", "can you record", "could you record")
}

func earliestWordPos(q string, words ...string) int {
	best := -1
	for _, w := range words {
		if !hasWord(q, w) {
			continue
		}
		if idx := strings.Index(q, w); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}

func hasUpdateVerbEnglish(q string) bool {
	if !hasWord(q, "update") {
		return false
	}
	if hasAnyWord(q, "any update", "an update", "the update", "status update", "latest update", "recent update", "quick update", "new update") {
		return false
	}
	return true
}

func classifyOperation(q string, entities []IntentEntity) (IntentOperation, bool, bool) {
	if isReadOnlyQuestion(q) {
		if hasAnyWord(q, "plane", "planen", "route", "routen", "isochrone", "isochronen") ||
			hasAnyWordPrefix(q, "rundtour", "rundroute", "rundkurs") {
			return IntentPlan, false, false
		}
		return IntentRead, false, false
	}

	// Strip quoted user titles/labels (e.g. 'Alle Mann an Bord') before checking
	// write verbs and bulk modifiers.
	u := stripQuotedText(q)

	// Step A: Determine base operation (specificity order).
	op := IntentRead
	write := false

	isRetireLegeStill := hasWord(u, "lege") && hasWord(u, "still")
	deletePos := earliestWordPos(u, "lösche", "loesche", "löschen", "loeschen", "delete", "remove", "entferne", "entfernen")
	createPos := earliestWordPos(u,
		"lege", "anlegen", "erstelle", "erstellen", "create",
		"füge", "fuege", "hinzufügen", "hinzufuegen",
		"eintragen", "notiere", "notieren", "erfasse", "erfassen",
		"protokolliere", "protokollieren", "aufzeichnen", "logge",
	)
	isCreate := !isRetireLegeStill && (createPos >= 0 ||
		(hasWord(u, "trage") && hasWord(u, "ein")) ||
		hasRecordImperative(u, entities) ||
		(hasAnyWord(u, "speichere", "speichern", "save") && containsIntentEntity(entities, EntityHealth)))
	isDelete := deletePos >= 0

	// When both a create verb and a delete verb appear (e.g. "Create a rule to
	// remove the tag Indoor"), the leading imperative verb wins.
	createPrecedesDelete := isCreate && isDelete && createPos >= 0 && createPos < deletePos

	switch {
	case hasAnyWord(u, "speichere", "speichern", "save") &&
		(containsIntentEntity(entities, EntityRoute) || hasAnyWord(u, "route", "routen") || hasAnyWordPrefix(u, "rundtour", "rundroute")):
		op, write = IntentSave, true

	case isDelete && !createPrecedesDelete:
		op, write = IntentDelete, true

	case isCreate:
		op, write = IntentCreate, true

	case isRetireLegeStill ||
		hasUpdateVerbEnglish(u) ||
		hasAnyWord(u,
			"tagge", "taggen", "versehe", "setze", "setzen",
			"ändere", "aendere", "ändern", "aendern",
			"aktualisiere", "aktualisieren", "anpassen",
			"rename", "benenne", "umbenennen",
			"stilllegen", "still legen", "ausmustern", "mustere", "retire", "archivieren", "archiviere",
			"aktiviere", "aktivieren", "enable", "einschalten",
			"deaktiviere", "deaktivieren", "disable", "ausschalten", "pausiere", "pausieren",
			"zusammenführen", "zusammenfuehren", "verschmelze", "verschmelzen", "merge", "zusammenlegen",
			"zuweisen", "zuordnen", "hinterlege", "hinterlegen",
		) ||
		(hasWord(u, "passe") && hasWord(u, "an") && len(entities) > 0 && !containsIntentEntity(entities, EntityUnknown)) ||
		(hasWord(u, "schalte") && hasAnyWord(u, "ein", "aus") && containsIntentEntity(entities, EntityRule)) ||
		(hasAnyWord(u, "führe", "fuehre") && hasWord(u, "zusammen") && containsIntentEntity(entities, EntityTag)) ||
		((hasWord(u, "anwenden") || hasWord(u, "apply") || (hasWord(u, "wende") && hasWord(u, "an"))) && containsIntentEntity(entities, EntityRule)) ||
		hasRecomputeContext(u) ||
		((hasWord(u, "weise") || hasWord(u, "ordne")) && hasWord(u, "zu") && (containsIntentEntity(entities, EntityGear) || containsIntentEntity(entities, EntityActivity))):
		op, write = IntentUpdate, true

	case hasAnyWord(u, "plane", "planen", "route", "routen", "isochrone", "isochronen") ||
		hasAnyWordPrefix(u, "rundtour", "rundroute", "rundkurs"):
		op = IntentPlan
	}

	// Step B: Bulk as an orthogonal modifier.
	// NEVER override IntentDelete, IntentCreate + EntityRule, or targeted
	// single-purpose updates (enable/disable rule, merge tags, retire gear,
	// default predicates, rename activity).
	if !write || !hasBulkScope(u) {
		return op, write, false
	}
	if op == IntentDelete {
		return op, write, false
	}
	if op == IntentCreate && containsIntentEntity(entities, EntityRule) {
		return op, write, false
	}
	if op == IntentUpdate && (isRuleEnableVerb(u) || isRuleDisableVerb(u) || isTagMergeVerb(u) ||
		isGearRetireVerb(u) || hasGearDefaultPredicateContext(u) || hasAnyWord(u, "rename", "benenne", "umbenennen")) {
		return op, write, false
	}
	hasBulkTarget := containsIntentEntity(entities, EntityActivity) ||
		containsIntentEntity(entities, EntityTag) ||
		containsIntentEntity(entities, EntityRule) ||
		(containsIntentEntity(entities, EntityGear) && hasActivityGearAssignmentContext(u, entities))
	if (op == IntentUpdate || op == IntentCreate) && hasBulkTarget {
		return IntentBulkUpdate, true, true
	}
	return op, write, false
}

func hasActivityGearAssignmentContext(q string, entities []IntentEntity) bool {
	if containsIntentEntity(entities, EntityActivity) {
		return true
	}
	return hasAnyWord(q, "zuweisen", "zuordnen", "ordne", "lauf", "laufen", "tour", "touren", "fahrt", "fahrten", "run", "runs", "ride", "rides") ||
		(hasWord(q, "weise") && hasWord(q, "zu")) ||
		hasAnyWordPrefix(q, "aktivität", "aktivitaet", "radfahr", "radtour", "wanderung")
}

func inferIntentEntities(q string, domains []string, isFallback bool) []IntentEntity {
	seen := map[IntentEntity]bool{}
	add := func(entity IntentEntity) {
		seen[entity] = true
	}

	if hasTagContext(q) {
		add(EntityTag)
	}
	if hasAnyWord(q, "regel", "regeln", "rule", "rules") || hasAnyWordPrefix(q, "automatisier", "automation", "pendel-regel") {
		add(EntityRule)
	}
	if hasAnyWord(q, "gear", "rad", "räder", "raeder", "bike", "bikes", "equipment", "helm", "shoes", "shoe", "chain", "tire", "tires", "cassette") ||
		hasAnyWordPrefix(q, "fahrrad", "fahrräd", "fahrraed", "rennrad", "rennräd", "rennraed", "gravelrad", "gravelräd", "gravelraed", "ausrüstung", "ausruestung", "schuh", "laufschuh", "kette", "reifen", "kassette", "bremsbelag", "standardausrüstung", "standard-gear", "standardrad", "standardschuh") ||
		hasWordSuffix(q, "bike", 6) ||
		hasGearWatchWord(q) {
		add(EntityGear)
	}
	if containsGearComponentHint(q) {
		add(EntityGearPart)
	}
	if containsGearRotationHint(q) {
		add(EntityGearSet)
	}
	if hasAnyWord(q, "pr", "prs", "rekord", "rekorde", "personal record") || hasAnyWordPrefix(q, "segment", "bestzeit") {
		add(EntitySegment)
	}
	if hasAnyWord(q, "route", "routen", "routing profile", "profilvariante", "strecke", "luftlinie", "ort", "orte", "isochrone", "isochronen") ||
		hasAnyWordPrefix(q, "routenprofil", "routingprofil", "rundtour", "rundroute", "rundkurs", "wetter") ||
		hasAnyWord(q, "weather", "regen", "wind", "temperatur") {
		add(EntityRoute)
	}
	if hasAnyWord(q, "weather", "regen", "wind", "temperatur") || hasWordPrefix(q, "wetter") {
		add(EntityWeather)
	}
	if hasAnyWord(q, "ocr", "markdown", "pdf", "invoice", "receipt", "document", "documents") ||
		hasAnyWordPrefix(q, "dokument", "rechnung", "beleg", "quittung") {
		add(EntityDocument)
	}
	if hasAnyWord(q, "foto", "fotos", "bild", "bilder", "photo", "photos") || hasAnyWordPrefix(q, "tierfoto", "wildtier") {
		add(EntityPhoto)
	}
	if hasExplicitHealthEntityHint(q, seen[EntityGear] || seen[EntityGearPart]) {
		add(EntityHealth)
	}
	if containsActivityEntityHint(q) {
		add(EntityActivity)
	}

	if !isFallback {
		for _, domain := range domains {
			switch domain {
			case "activities":
				if len(seen) == 0 || containsActivityEntityHint(q) {
					add(EntityActivity)
				}
			case "training", "geo":
				add(EntityActivity)
			case "gear":
				add(EntityGear)
			case "segments":
				add(EntitySegment)
			case "routing":
				add(EntityRoute)
			case "documents":
				add(EntityDocument)
			case "photos":
				add(EntityPhoto)
			}
		}
	}

	if len(seen) == 0 {
		return []IntentEntity{EntityUnknown}
	}
	out := make([]IntentEntity, 0, len(seen))
	for _, entity := range []IntentEntity{
		EntityRoute, EntitySegment, EntityActivity, EntityHealth,
		EntityGear, EntityGearPart, EntityGearSet,
		EntityTag, EntityRule, EntityWeather, EntityDocument, EntityPhoto, EntityUnknown,
	} {
		if seen[entity] {
			out = append(out, entity)
		}
	}
	return out
}

func hasExplicitHealthEntityHint(q string, hasGearContext bool) bool {
	if hasAnyWord(q, "hrv", "rmssd", "sleep", "body_fat", "body fat", "readiness", "bereitschaft", "spo2", "health", "body battery") ||
		hasAnyWordPrefix(q, "ruhepuls", "körperfett", "koerperfett", "körpergewicht", "koerpergewicht", "gesundheit") {
		return true
	}
	if hasWordPrefix(q, "schlaf") && !hasAnyWordPrefix(q, "schlafsack", "schlafsäck", "schlafsaeck") {
		return true
	}
	if hasAnyWord(q, "gewicht", "weight") && !hasGearContext {
		return true
	}
	return false
}

func containsGearComponentHint(q string) bool {
	if hasAnyWord(q, "component", "components") || hasAnyWordPrefix(q, "komponent", "bauteil", "anbauteil") {
		return true
	}
	for _, componentType := range gearpkg.Schema.ComponentTypes {
		if keyTailMatchesQuery(q, componentType.Key) || tokenMatchesQuery(q, componentType.LabelDE) {
			return true
		}
		for _, subtypeKey := range componentType.SubtypeKeys {
			if keyTailMatchesQuery(q, subtypeKey) {
				return true
			}
		}
	}
	return false
}

func containsGearRotationHint(q string) bool {
	return (containsGearComponentHint(q) || hasAnyWordPrefix(q, "kette")) &&
		(hasAnyWord(q, "rotation", "rotieren", "wechselnd", "abwechselnd") || hasWordPrefix(q, "kettenrotation"))
}

func keyTailMatchesQuery(q, key string) bool {
	key = normalizeQuery(key)
	if key == "" {
		return false
	}
	if idx := strings.LastIndex(key, "."); idx >= 0 {
		key = key[idx+1:]
	}
	return tokenMatchesQuery(q, key)
}

func tokenMatchesQuery(q, value string) bool {
	value = normalizeQuery(value)
	if value == "" {
		return false
	}
	if strings.Contains(value, "rahmen") && hasWord(q, "im rahmen") {
		return false
	}
	if value == "motor" && hasWordPrefix(q, "motorrad") {
		return false
	}
	if hasWord(q, value) {
		return true
	}
	// Match snake_case keys as space-separated phrases (e.g. "training_wheels"
	// matches "training wheels" without matching bare "training").
	if strings.Contains(value, "_") {
		spaced := strings.ReplaceAll(value, "_", " ")
		if hasWord(q, spaced) {
			return true
		}
		return false
	}
	// For single-token component names (e.g. "kette", "reifen", "kassette",
	// "gabel", "dämpfer"), allow German inflections/plurals via word prefix.
	isSingleToken := !strings.ContainsAny(value, " -/()")
	if isSingleToken && utf8.RuneCountInString(value) >= 5 {
		if value == "sensor" && !hasAnyWord(q, "fahrrad", "rad", "bike", "gear", "ausrüstung", "ausruestung") {
			return false
		}
		return hasWordPrefix(q, value)
	}
	return false
}

func containsActivityEntityHint(q string) bool {
	return hasAnyWord(q,
		"activity", "activities", "workout", "workouts",
		"lauf", "laufen", "läufe", "laeufe", "run", "runs",
		"tour", "touren", "fahrt", "fahrten", "ride", "rides",
		"swim", "swims", "hike", "hikes",
	) || hasAnyWordPrefix(q,
		"aktivität", "aktivitaet", "training", "radfahr", "radtour",
		"schwimm", "wanderung", "skitour", "gravel-fahrt", "gravelfahrt",
	)
}
