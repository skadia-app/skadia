package garmin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// GearImporter reads gear data from DI_CONNECT/DI-Connect-Fitness/*_gear.json.
//
// Real Garmin export structure:
//
//	DI_CONNECT/DI-Connect-Fitness/<email>_gear.json
//	  → list of objects with:
//	       gearDTOS            – array of gear items
//	       gearActivityDTOs    – activity<->gear associations
//	       gearActivityTypeDTOS – sport type defaults
//
// Each gearDTO has:
//
//	gearPk, uuid, customMakeModel, gearTypeName, gearStatusName,
//	dateBegin, createDate, updateDate, maximumMeters, userProfilePk
type GearImporter struct{}

func (g *GearImporter) Name() string        { return "gear" }
func (g *GearImporter) Description() string { return "Ausrüstung (Schuhe, Fahrräder, …)" }
func (g *GearImporter) Priority() int       { return 20 }

// garminGearFile is the top-level wrapper returned by the gear JSON.
type garminGearFile struct {
	GearDTOS             []garminGearDTO   `json:"gearDTOS"`
	GearActivityTypeDTOS []json.RawMessage `json:"gearActivityTypeDTOS"`
}

type garminGearDTO struct {
	GearPk          int64   `json:"gearPk"`
	UUID            string  `json:"uuid"`
	CustomMakeModel string  `json:"customMakeModel"` // "Brand Model" or just model name
	GearTypeName    string  `json:"gearTypeName"`    // e.g. "Bike", "Shoes" (mixed case in real exports)
	GearStatusName  string  `json:"gearStatusName"`  // "active", "retired" (mixed case in real exports)
	DateBegin       string  `json:"dateBegin"`       // ISO date, with or without a time
	MaximumMeters   float64 `json:"maximumMeters"`
	// GearVersion is an integer in real Garmin exports (e.g. 0), not a string — omit to avoid unmarshal failure
}

type garminGearDefaults struct {
	Sports     []string
	Predicates []gear.GearDefaultPredicate
}

func (g *GearImporter) Detect(src ExportSource) (bool, int, error) {
	files, err := exportFiles(src, gearGlob)
	if err != nil || len(files) == 0 {
		return false, 0, err
	}
	available := false
	total := 0
	var unreadable error
	for _, f := range files {
		var wrapper []garminGearFile
		if err := src.ReadJSON(f, &wrapper); err != nil {
			// Keep the module selectable so Import can report the failed file.
			available = true
			unreadable = cmp.Or(unreadable, err)
			continue
		}
		if len(wrapper) == 0 {
			continue
		}
		available = true
		for _, section := range wrapper {
			total += len(section.GearDTOS)
		}
	}
	return available, total, unreadable
}

func (g *GearImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	// On a switched account each new item becomes a workshop entry from this import.
	ctx = database.WithWorkshopSource(ctx, database.WorkshopSourceImport)
	result := &ImportResult{}

	files, err := exportFiles(params.Source, gearGlob)
	if err != nil || len(files) == 0 {
		slog.Warn("garmin gear: no gear file found")
		return result, err
	}

	type gearImportItem struct {
		dto           garminGearDTO
		defaultSports map[string]garminGearDefaults
		keys          []string
	}
	var items []gearImportItem
	identities := make(map[int64]string)
	for fileIndex, f := range files {
		var wrapper []garminGearFile
		if err := params.Source.ReadJSON(f, &wrapper); err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin gear: cannot read gear file", "file_index", fileIndex+1, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedFileUnreadable, f, fmt.Sprintf("gear file %d (json): %s", fileIndex+1, reason))
			continue
		}
		for _, section := range wrapper {
			defaultSports := garminDefaultSportsByGear(section)
			for _, dto := range section.GearDTOS {
				recordGearIdentity(identities, dto.GearPk, dto.UUID)
				items = append(items, gearImportItem{dto: dto, defaultSports: defaultSports})
			}
		}
	}
	if len(items) == 0 {
		return result, nil
	}

	// Resolve identities and their classifications before creating any rows.
	// Keep the first entry's metadata; another entry for the same item can only
	// refine the type and electric flag and supply missing default sports.
	classifications := make(map[string]garminGearReimportCorrection)
	sports := make(map[string][]gear.GearDefaultPredicate)
	for i := range items {
		item := &items[i]
		item.keys = garminGearImportKeys(item.dto, identities)
		if len(item.keys) != 0 {
			key := item.keys[0]
			classifications[key] = classifications[key].refine(garminGearReimportPlan(item.dto.GearTypeName))
			if len(sports[key]) == 0 {
				sports[key] = garminDefaultPredicatesForDTO(item.dto, item.defaultSports)
			}
		}
	}
	total := len(items)

	var batchIDPtr *string
	if params.JobID != "" {
		batchIDPtr = &params.JobID
	}

	for i, item := range items {
		dto := item.dto
		if params.OnProgress != nil {
			params.OnProgress(i+1, total, fmt.Sprintf("gear: %d/%d", i+1, total))
		}

		create := gearCreateFromGarminDTO(dto, item.defaultSports)

		tracker := params.DB.NewImportTracker(ctx, params.UserID, "garmin", "", nil, batchIDPtr, model.ImportTypeGear)
		tracker.Processing(ctx)

		if len(item.keys) == 0 {
			err := errors.New("invalid format")
			result.Fail(importutil.FailedEntryInvalid, create.Name, fmt.Sprintf("gear row %d: %s", i+1, importutil.SafeErrorReason(err)))
			tracker.Error(ctx, err)
			continue
		}
		classification := classifications[item.keys[0]]
		create.Type = classification.newType
		create.ApplicableSportPredicates = new(sports[item.keys[0]])
		if classification.addElectric {
			create.Modifiers = garminGearModifiers("E_BIKE")
		}
		retired := strings.EqualFold(dto.GearStatusName, "RETIRED") || strings.EqualFold(dto.GearStatusName, "NOT_ACTIVE")
		gearID, state, err := params.DB.ImportGarminGear(ctx, params.UserID, item.keys, create, retired, classification.specific)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin gear: item import failed", "row", i+1, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedEntryNotSaved, create.Name, fmt.Sprintf("gear row %d: %s", i+1, reason))
			tracker.Error(ctx, err)
			continue
		}
		switch state {
		case database.GarminGearNew:
			result.Imported++
			if _, known := mapGearType(dto.GearTypeName); !known && create.Type == "other" {
				importutil.AddReview(&result.Review, importutil.ReviewGearType, create.Name+": "+cmp.Or(dto.GearTypeName, "–"))
			}
			if dto.DateBegin != "" && create.PurchasedAt == nil {
				importutil.AddReview(&result.Review, importutil.ReviewPurchaseDate, create.Name+": "+dto.DateBegin)
			}
			tracker.Completed(ctx, "")
		case database.GarminGearConverted:
			result.Open++
			importutil.AddReview(&result.Review, importutil.ReviewGearMatch, create.Name)
			tracker.Skipped(ctx, database.ErrWorkshopPreviewRequired.Error(), nil)
		case database.GarminGearMerged:
			// The gear it was merged into has its own classification.
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", nil)
		default:
			updated, err := correctExistingGarminGear(ctx, params, gearID, classification)
			switch {
			case err != nil:
				reason := importutil.SafeErrorReason(err)
				slog.Warn("garmin gear: update existing gear failed", "gear_id", gearID, "row", i+1, "reason", importutil.LogReason(err))
				result.Fail(importutil.FailedEntryNotSaved, create.Name, fmt.Sprintf("gear row %d: %s", i+1, reason))
				tracker.Error(ctx, err)
			case updated:
				result.Updated++
				tracker.Skipped(ctx, "duplicate_corrected", nil)
			default:
				result.Skipped++
				tracker.Skipped(ctx, "duplicate", nil)
			}
		}
	}

	slog.Info("garmin gear import done", "imported", result.Imported, "updated", result.Updated, "skipped", result.Skipped, "open", result.Open, "errors", len(result.Errors))
	return result, nil
}

func garminGearImportKeys(dto garminGearDTO, identities map[int64]string) []string {
	u, known := identities[dto.GearPk]
	if dto.GearPk < 0 || (known && u == "") {
		return nil
	}
	if known {
		dto.UUID = u
	}
	keys := []string{garminGearIDFromDTO(dto)}
	if dto.GearPk > 0 && strings.TrimSpace(dto.UUID) != "" {
		keys = append(keys, fmt.Sprintf("pk:%d", dto.GearPk))
	}
	return keys
}

func garminGearIDFromDTO(dto garminGearDTO) string {
	if u := strings.TrimSpace(dto.UUID); u != "" {
		return u
	}
	if dto.GearPk != 0 {
		return fmt.Sprintf("pk:%d", dto.GearPk)
	}
	return strings.TrimSpace(strings.Join([]string{dto.GearTypeName, dto.CustomMakeModel}, "_"))
}

func gearCreateFromGarminDTO(dto garminGearDTO, defaultSports map[string]garminGearDefaults) *model.GearCreate {
	gearName := dto.CustomMakeModel
	if gearName == "" {
		gearName = dto.GearTypeName
	}
	var purchasedAt *string
	if day, ok := garminDay(dto.DateBegin); ok {
		purchasedAt = &day
	}
	gearType, _ := mapGearType(dto.GearTypeName)
	preds := garminDefaultPredicatesForDTO(dto, defaultSports)
	return &model.GearCreate{
		Name:                      gearName,
		Type:                      gearType,
		PurchasedAt:               purchasedAt,
		ApplicableSportPredicates: &preds,
		Modifiers:                 garminGearModifiers(dto.GearTypeName),
	}
}

// garminGearModifiers returns the gear modifiers implied by a Garmin gear
// type name, such as is_electric for an e-bike.
func garminGearModifiers(garminType string) map[string]any {
	if normalizeGarminGearType(garminType) == "E_BIKE" {
		return map[string]any{"is_electric": true}
	}
	return nil
}

// normalizeGarminGearType trims whitespace, upper-cases letters, and collapses
// spaces, hyphens, and underscores into single underscores.
func normalizeGarminGearType(garminType string) string {
	trimmed := strings.TrimSpace(garminType)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	prevUnderscore := false
	for _, r := range trimmed {
		switch {
		case r == '_' || r == '-' || unicode.IsSpace(r):
			if !prevUnderscore {
				b.WriteByte('_')
				prevUnderscore = true
			}
		default:
			b.WriteRune(unicode.ToUpper(r))
			prevUnderscore = false
		}
	}
	return b.String()
}

// garminDefaultPredicatesForDTO returns the default sports the export lists
// for the item. The list is empty, not nil, when there are none: an account
// kept in the workshop reads nil as the sports of the gear type, and automatic
// assignment would then pick gear that has no default sports at the source.
func garminDefaultPredicatesForDTO(dto garminGearDTO, defaults map[string]garminGearDefaults) []gear.GearDefaultPredicate {
	for _, key := range garminGearDefaultKeys(dto.GearPk, dto.UUID) {
		if defaultSet, ok := defaults[key]; ok {
			return append([]gear.GearDefaultPredicate{}, defaultSet.Predicates...)
		}
	}
	return []gear.GearDefaultPredicate{}
}

func garminDefaultSportsByGear(file garminGearFile) map[string]garminGearDefaults {
	defaults := map[string]garminGearDefaults{}
	seenSports := map[string]map[string]struct{}{}
	seenPredicates := map[string]map[string]struct{}{}
	for _, raw := range file.GearActivityTypeDTOS {
		gearKeys, rawSport := parseGarminGearActivityTypeDefault(raw)
		if len(gearKeys) == 0 || rawSport == "" {
			continue
		}
		predicate, ok := garminGearDefaultPredicate(rawSport)
		if !ok {
			continue
		}
		for _, key := range gearKeys {
			defaultSet := defaults[key]
			if seenSports[key] == nil {
				seenSports[key] = map[string]struct{}{}
			}
			if _, ok := seenSports[key][predicate.SportType]; !ok {
				seenSports[key][predicate.SportType] = struct{}{}
				defaultSet.Sports = append(defaultSet.Sports, predicate.SportType)
			}
			if seenPredicates[key] == nil {
				seenPredicates[key] = map[string]struct{}{}
			}
			predicateKey := garminGearDefaultPredicateKey(predicate)
			if _, ok := seenPredicates[key][predicateKey]; !ok {
				seenPredicates[key][predicateKey] = struct{}{}
				defaultSet.Predicates = append(defaultSet.Predicates, predicate)
			}
			defaults[key] = defaultSet
		}
	}
	return defaults
}

func parseGarminGearActivityTypeDefault(raw json.RawMessage) ([]string, string) {
	obj, err := decodeGearFields(raw)
	if err != nil {
		return nil, ""
	}
	pk, ok := gearNumber(obj, "gearPk", "gearId", "gearID")
	if !ok {
		return nil, ""
	}
	keys := garminGearDefaultKeys(pk, stringValue(obj["gearUuid"], obj["gearUUID"], obj["uuid"]))
	rawSport := stringValue(obj["activityTypeKey"], obj["typeKey"], obj["sportType"])
	if rawSport == "" {
		rawSport = garminActivityTypeKey(obj["activityType"])
	}
	if rawSport == "" {
		rawSport = garminActivityTypeKey(obj["activityTypeDTO"])
	}
	return keys, rawSport
}

func garminGearDefaultKeys(gearPk int64, uuid string) []string {
	var keys []string
	if gearPk != 0 {
		keys = append(keys, fmt.Sprintf("pk:%d", gearPk))
	}
	if strings.TrimSpace(uuid) != "" {
		keys = append(keys, "uuid:"+strings.TrimSpace(uuid))
	}
	return keys
}

func garminGearDefaultPredicate(rawSport string) (gear.GearDefaultPredicate, bool) {
	for _, source := range []sport.Source{sport.SourceGarminCourse, sport.SourceFITFile} {
		result, err := sport.ResolveSport(sport.ResolveInput{Source: source, RawSport: strings.TrimSpace(rawSport)})
		if err == nil && result.Resolved && result.Tuple.SportType != "" {
			if _, err := gear.NormalizeGearDefaultSports([]string{result.Tuple.SportType}); err == nil {
				predicate, ok := gear.GearDefaultPredicateForSource(source, rawSport)
				if ok {
					return predicate, true
				}
			}
		}
	}
	return gear.GearDefaultPredicate{}, false
}

func garminGearDefaultPredicateKey(predicate gear.GearDefaultPredicate) string {
	key := predicate.SportType
	if predicate.SubType != nil {
		key += ":" + *predicate.SubType
	}
	if predicate.Modifiers != nil {
		if predicate.Modifiers.IsElectric != nil {
			key += "|is_electric=" + garminBoolString(*predicate.Modifiers.IsElectric)
		}
		if predicate.Modifiers.IsIndoor != nil {
			key += "|is_indoor=" + garminBoolString(*predicate.Modifiers.IsIndoor)
		}
		if predicate.Modifiers.IsVirtual != nil {
			key += "|is_virtual=" + garminBoolString(*predicate.Modifiers.IsVirtual)
		}
	}
	return key
}

func garminBoolString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// A conflicting PK is kept ambiguous even if later files repeat one UUID.
func recordGearIdentity(ids map[int64]string, pk int64, raw string) bool {
	u := strings.TrimSpace(raw)
	if pk <= 0 || u == "" {
		return true
	}
	if old, ok := ids[pk]; ok && old != u {
		ids[pk] = ""
		return false
	}
	ids[pk] = u
	return true
}

func decodeGearFields(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var fields map[string]any
	err := dec.Decode(&fields)
	return fields, err
}

// Missing, null and zero IDs may use the enclosing group or another identifier.
// Invalid or conflicting IDs may not.
func gearNumber(fields map[string]any, names ...string) (int64, bool) {
	var id int64
	for _, key := range names {
		v := fields[key]
		if v == nil {
			continue
		}
		number, ok := v.(json.Number)
		if !ok {
			return 0, false
		}
		n, err := number.Int64()
		if err == nil && n == 0 {
			continue
		}
		if err != nil || n < 0 || (id != 0 && n != id) {
			return 0, false
		}
		id = n
	}
	return id, true
}

func stringValue(values ...any) string {
	for _, value := range values {
		if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// garminActivityTypeKey reads an activity type given as a key or as an object with a key.
func garminActivityTypeKey(value any) string {
	return stringFromNested(value, "typeKey", "activityTypeKey", "key", "sportType")
}

func stringFromNested(value any, keys ...string) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		values := make([]any, 0, len(keys))
		for _, key := range keys {
			values = append(values, v[key])
		}
		return stringValue(values...)
	default:
		return ""
	}
}

// garminGearTypes maps the normalized type names of a Garmin export to the
// gear catalog. The catalog has no type for rackets.
var garminGearTypes = map[string]string{
	"SHOES":               "shoes",
	"RUNNING_SHOES":       "shoes.running",
	"TRAIL_RUNNING_SHOES": "shoes.running.trail",
	"BIKE":                "bike",
	"ROAD_BIKE":           "bike.road",
	"MOUNTAIN_BIKE":       "bike.mtb",
	"GRAVEL_BIKE":         "bike.gravel",
	"E_BIKE":              "bike",
	"WETSUIT":             "wetsuit",
	"SKI":                 "ski",
	"SKIS":                "ski",
	"SNOWBOARD":           "snowboard",
	"OTHER":               "other",
}

// mapGearType returns the catalog type of a Garmin type name. known is false
// for a name without a counterpart, which becomes "other".
func mapGearType(garminType string) (key string, known bool) {
	if key, known = garminGearTypes[normalizeGarminGearType(garminType)]; !known {
		key = "other"
	}
	return key, known
}

// garminDay returns the day of a date that may carry a time. ok is false if
// the text is no date.
func garminDay(text string) (day string, ok bool) {
	day = strings.TrimSpace(text)
	if len(day) > len(time.DateOnly) && strings.ContainsRune("T ", rune(day[len(time.DateOnly)])) {
		day = day[:len(time.DateOnly)]
	}
	date, err := time.Parse(time.DateOnly, day)
	if err != nil || date.Year() == 0 {
		return "", false
	}
	return day, true
}

// legacyMapGearType reproduces the gear type mapping used before schema gear
// types and name normalisation were introduced (plain strings.ToUpper only).
func legacyMapGearType(rawGarminType string) string {
	switch strings.ToUpper(rawGarminType) {
	case "SHOES", "RUNNING_SHOES", "TRAIL_RUNNING_SHOES":
		return "shoes"
	case "BIKE", "ROAD_BIKE", "MOUNTAIN_BIKE", "GRAVEL_BIKE", "E_BIKE":
		return "bike"
	case "WETSUIT":
		return "wetsuit"
	case "SKIS", "SKI":
		return "skis"
	case "SNOWBOARD":
		return "snowboard"
	case "RACKET":
		return "racket"
	default:
		return "other"
	}
}

// isSpecificGarminGearType reports whether a type name says more than the
// broad group. An unspecific entry must not end the correction of an item that
// another export file may name in full.
func isSpecificGarminGearType(garminType string) bool {
	switch normalizeGarminGearType(garminType) {
	case "BIKE", "SHOES":
		return false
	case "RACKET":
		return true
	default:
		gearType, _ := mapGearType(garminType)
		return gearType != "other"
	}
}

type garminGearReimportCorrection struct {
	// legacyTypes are the types earlier versions may have stored. They depended
	// on the spelling, which can differ between exports.
	legacyTypes []string
	specific    bool
	newType     string
	newScope    string
	addElectric bool
}

// garminGearReimportPlan computes the conditional correction to apply to an
// existing gear row for rawGarminType.
func garminGearReimportPlan(rawGarminType string) garminGearReimportCorrection {
	legacyTypes := []string{legacyMapGearType(normalizeGarminGearType(rawGarminType)), "other"}
	newType, _ := mapGearType(rawGarminType)
	addElectric := normalizeGarminGearType(rawGarminType) == "E_BIKE"
	var newScope string
	if gt, ok := gear.LookupGearType(newType); ok {
		newScope = gt.Scope
	}
	return garminGearReimportCorrection{
		legacyTypes: legacyTypes,
		specific:    isSpecificGarminGearType(rawGarminType),
		newType:     newType,
		newScope:    newScope,
		addElectric: addElectric,
	}
}

// refine selects a descendant over its parent, but keeps the first type when
// the schema gives no precedence between conflicting types. An unknown
// fallback yields to a known type. Compatible entries can also supply the
// electric modifier or a legacy spelling without narrowing the type.
func (plan garminGearReimportCorrection) refine(other garminGearReimportCorrection) garminGearReimportCorrection {
	if plan.newType == "" || (plan.newType == "other" && !plan.specific) {
		return other
	}
	if plan.newType != other.newType && gear.Schema.GearTypeAppliesToTarget(plan.newType, other.newType) {
		plan, other = other, plan
	}
	if gear.Schema.GearTypeAppliesToTarget(other.newType, plan.newType) {
		if plan.newType == other.newType {
			plan.specific = plan.specific || other.specific
		}
		plan.addElectric = plan.addElectric || other.addElectric
		for _, legacyType := range other.legacyTypes {
			if !slices.Contains(plan.legacyTypes, legacyType) {
				plan.legacyTypes = append(plan.legacyTypes, legacyType)
			}
		}
	}
	return plan
}

func correctExistingGarminGear(ctx context.Context, params ImportParams, gearID string, plan garminGearReimportCorrection) (bool, error) {
	updated, err := params.DB.CorrectGarminGearOnReimport(
		ctx, params.UserID, gearID,
		plan.legacyTypes, plan.newType, plan.newScope, plan.addElectric, plan.specific,
	)
	if err != nil || !updated {
		return false, err
	}
	slog.Info("garmin gear: corrected existing gear on re-import", "gear_id", gearID, "new_type", plan.newType, "add_electric", plan.addElectric)
	return true, nil
}
