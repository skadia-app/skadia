package strava

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// GearImporter reads bikes, shoes, and components from a Strava export.
//
// bikes.csv columns (German):
//
//	Fahrradname, Fahrradmarke, Fahrradmodell, Fahrrad-Standardsportarten
//
// shoes.csv columns (German):
//
//	Schuhname, Schuhmarke, Schuhmodell, Schuh-Standardsportarten
//
// components.csv columns (German):
//
//	Fahrradname, Komponentenart, Komponentenmarke, Komponentenmodell
type GearImporter struct{}

func (g *GearImporter) Name() string        { return "gear" }
func (g *GearImporter) Description() string { return "Ausrustung (Fahrräder, Schuhe, Komponenten)" }
func (g *GearImporter) Priority() int       { return 20 }

func (g *GearImporter) Detect(src ExportSource) (bool, int, error) {
	found, count := false, 0
	var firstErr error
	for _, file := range []string{gearFiles[0].file, gearFiles[1].file, partsFile} {
		// The import reports a file that cannot be read.
		detected, rows, err := detectCSV(src, file)
		found = found || detected
		count += rows
		firstErr = cmp.Or(firstErr, err)
	}
	return found, count, firstErr
}

// CountKinds counts the gear and the parts of the export.
func (g *GearImporter) CountKinds(src ExportSource) []importutil.KindCount {
	count := func(file string) int {
		rows, _ := exportRows(src, file)
		return max(len(rows)-1, 0)
	}
	return []importutil.KindCount{
		{Kind: "gear", Found: count(gearFiles[0].file) + count(gearFiles[1].file)},
		{Kind: "parts", Found: count(partsFile)},
	}
}

func (g *GearImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	// On a switched account each new item becomes a workshop entry from this import.
	ctx = database.WithWorkshopSource(ctx, database.WorkshopSourceImport)
	result := &ImportResult{}

	files := []string{gearFiles[0].file, gearFiles[1].file, partsFile}
	fileRows := make([][][]string, len(files))
	unreadable := make([]error, len(files))
	total := 0
	for i, file := range files {
		fileRows[i], unreadable[i] = exportRows(params.Source, file)
		total += max(len(fileRows[i])-1, 0)
	}
	current := 0
	progress := func() {
		current++
		if params.OnProgress != nil {
			params.OnProgress(current, total, fmt.Sprintf("gear: %d/%d", current, total))
		}
	}
	fail := func(count *importutil.KindResult, file, items int, reason string, err error) {
		slog.Warn("strava gear: file not imported", "module", "gear", "file_index", file+1, "reason", importutil.LogReason(err))
		count.Fail(items, reason, files[file])
		result.Errors = append(result.Errors, fmt.Sprintf("gear file %d (csv): %s", file+1, importutil.SafeErrorReason(err)))
	}

	gearCount := importutil.KindResult{Kind: "gear"}
	var bikes []sourceGear
	for i, f := range gearFiles {
		rows := fileRows[i]
		if err := unreadable[i]; err != nil {
			fail(&gearCount, i, 1, importutil.FailedFileUnreadable, err)
			continue
		}
		gears, err := matchSourceGear(ctx, params.DB, params.UserID, f, rows)
		if err != nil {
			fail(&gearCount, i, len(rows)-1, importutil.FailedEntryNotSaved, err)
			continue
		}
		g.importGear(ctx, params, f, rows, gears, progress, &gearCount, result)
		if f.scope == "bike" {
			bikes = gears
		}
	}
	result.AddKind(gearCount)

	partCount := importutil.KindResult{Kind: "parts"}
	last := len(files) - 1
	if err := unreadable[last]; err != nil {
		fail(&partCount, last, 1, importutil.FailedFileUnreadable, err)
	} else if rows := fileRows[last]; len(rows) > 1 {
		if err := g.importParts(ctx, params, rows, bikes, progress, &partCount, result); err != nil {
			fail(&partCount, last, len(rows)-1, importutil.FailedEntryNotSaved, err)
		}
	}
	result.AddKind(partCount)

	slog.Info("strava gear import done", "imported", result.Imported, "skipped", result.Skipped, "open", result.Open, "errors", len(result.Errors))
	return result, nil
}

// importGear creates the gear of one file that the account does not have yet.
func (g *GearImporter) importGear(ctx context.Context, params ImportParams, f gearFile, rows [][]string, gears []sourceGear, progress func(), count *importutil.KindResult, result *ImportResult) {
	for i := range gears {
		row := &gears[i]
		progress()
		tracker := params.DB.NewImportTracker(ctx, params.UserID, "strava", "", nil, jobBatchID(params), model.ImportTypeGear)
		tracker.Processing(ctx)

		switch {
		case row.match.Open():
			count.Open++
			importutil.AddReview(&count.Review, importutil.ReviewGearMatch, row.displayName)
			tracker.Skipped(ctx, database.ErrWorkshopPreviewRequired.Error(), nil)
			continue
		case row.match.ID != "":
			count.Skipped++
			tracker.Skipped(ctx, "duplicate", nil)
			continue
		}

		preds := mapStravaDefaultSportPredicates(row.sports)
		create := &model.GearCreate{ID: row.match.SourceID, Name: row.displayName, Type: "bike", Brand: optional(row.brand), Model: optional(row.model),
			ApplicableSportPredicates: &preds}
		if f.scope == "shoes" {
			create.Type = mapStravaShoeType(row.sports)
		} else if isElectricBikeGear(row.sports, row.displayName) {
			create.Modifiers = map[string]any{"is_electric": true}
		}
		created, err := params.DB.CreateGear(ctx, params.UserID, create)
		if err != nil {
			// Another import may have created the same row meanwhile.
			if now, matchErr := matchSourceGear(ctx, params.DB, params.UserID, f, rows); matchErr == nil && now[i].match.ID != "" {
				row.match = now[i].match
				count.Skipped++
				tracker.Skipped(ctx, "duplicate", nil)
				continue
			}
			slog.Warn("strava gear: create failed", "module", "gear", "category", f.scope, "row", i+1, "reason", importutil.LogReason(err))
			count.Fail(1, importutil.FailedEntryNotSaved, row.displayName)
			result.Errors = append(result.Errors, fmt.Sprintf("gear %s row %d: %s", f.scope, i+1, importutil.SafeErrorReason(err)))
			tracker.Error(ctx, err)
			continue
		}
		row.match.ID = created.ID
		count.Created++
		if row.match.Similar {
			importutil.AddReview(&count.Review, importutil.ReviewSimilar, row.displayName)
		}
		tracker.Completed(ctx, "")
	}
}

// importParts records the parts of the bikes. The export does not say when a
// part was mounted or whether it still is, so it lists every generation. The
// type of a part the account has already stays, because it may have been chosen
// by hand. An error means that no part was handled.
func (g *GearImporter) importParts(ctx context.Context, params ImportParams, rows [][]string, bikes []sourceGear, progress func(), count *importutil.KindResult, result *ImportResult) error {
	switched, err := params.DB.WorkshopTakenOver(ctx, params.UserID)
	if err != nil {
		return fmt.Errorf("read workshop state: %w", err)
	}
	type sourcePart struct {
		label, gearID, typeText string
		index                   int // of the row among those of its bike
	}
	types := gear.Schema.ComponentTypeResolver()
	hdr := CSVHeader(rows[0])
	parts := make([]sourcePart, 0, len(rows)-1)
	var gearIDs []string
	byGear := map[string][]database.ImportedEquipment{}
	bikeIDs := map[string]namedGear{}
	for _, row := range rows[1:] {
		bikeName, typeText := hdrVal(row, hdr, "Fahrradname"), hdrVal(row, hdr, "Komponentenart")
		brand, modelName := hdrVal(row, hdr, "Komponentenmarke"), hdrVal(row, hdr, "Komponentenmodell")
		name := strings.TrimSpace(typeText + " " + modelName)
		if name == "" {
			name = cmp.Or(brand, "other")
		}
		bike, known := bikeIDs[bikeName]
		if !known {
			if bike, err = gearNamed(ctx, params.DB, params.UserID, "bike", bikeName, bikes); err != nil {
				return err
			}
			bikeIDs[bikeName] = bike
		}
		part := sourcePart{label: strings.TrimPrefix(bikeName+": "+name, ": "), typeText: typeText}
		if part.gearID = bike.single(); part.gearID != "" {
			part.index = len(byGear[part.gearID])
			if part.index == 0 {
				gearIDs = append(gearIDs, part.gearID)
			}
			// A type without a match keeps the text of the export, so that it
			// can be recognized and corrected.
			mapped, known := types.ResolveFor("bike", typeText)
			byGear[part.gearID] = append(byGear[part.gearID], database.ImportedEquipment{
				Source: []string{"strava", bikeName, typeText, brand, modelName}, Name: name, Brand: brand, Model: modelName,
				Type: cmp.Or(mapped, typeText, "other"), KnownType: known})
		}
		parts = append(parts, part)
	}
	matches := map[string][]database.ImportMatch{}
	for i, gearID := range gearIDs {
		found, err := params.DB.ImportParts(ctx, params.UserID, gearID, byGear[gearID])
		if err != nil {
			slog.Warn("strava gear: parts of a bike not imported", "module", "gear", "category", "component", "bike", i+1, "parts", len(byGear[gearID]), "reason", importutil.LogReason(err))
			result.Errors = append(result.Errors, fmt.Sprintf("gear component bike %d: %s", i+1, importutil.SafeErrorReason(err)))
			params.DB.NewImportTracker(ctx, params.UserID, "strava", "", nil, jobBatchID(params), model.ImportTypeGear).Error(ctx, err)
		}
		matches[gearID] = found
		for range byGear[gearID] {
			progress()
		}
	}

	for _, part := range parts {
		if part.gearID == "" {
			progress()
			count.Open++
			importutil.AddReview(&count.Review, importutil.ReviewPartGear, part.label)
			continue
		}
		if matches[part.gearID] == nil {
			count.Fail(1, importutil.FailedEntryNotSaved, part.label)
			continue
		}
		row, match := byGear[part.gearID][part.index], matches[part.gearID][part.index]
		if !match.Created {
			switch {
			case match.Open():
				count.Open++
				importutil.AddReview(&count.Review, importutil.ReviewGearMatch, part.label)
				continue
			case match.Review == workshop.ReviewPending:
				count.Open++
				importutil.AddReview(&count.Review, importutil.ReviewPartType, part.label)
				continue
			case match.Unproven:
				importutil.AddReview(&count.Review, importutil.ReviewPartPlace, part.label)
			case !row.KnownType && match.ID != "" && match.Type == part.typeText:
				importutil.AddReview(&count.Review, importutil.ReviewPartType, part.label)
			}
			count.Skipped++
			continue
		}
		if match.Similar {
			importutil.AddReview(&count.Review, importutil.ReviewSimilar, part.label)
		}
		if !row.KnownType {
			importutil.AddReview(&count.Review, importutil.ReviewPartType, part.label)
			if switched {
				count.Open++
				continue
			}
		}
		count.Created++
		if switched {
			importutil.AddReview(&count.Review, importutil.ReviewPartPlace, part.label)
		}
	}
	return nil
}

func jobBatchID(params ImportParams) *string { return optional(params.JobID) }

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// buildGearName constructs a display name from name, brand, and model fields.
// Priority: explicit name > brand+model > model > brand > "Unbekannt"
func buildGearName(name, brand, model string) string {
	if name != "" {
		return name
	}
	if brand != "" && model != "" {
		return brand + " " + model
	}
	if model != "" {
		return model
	}
	if brand != "" {
		return brand
	}
	return "Unbekannte Ausrüstung"
}

func isElectricBikeGear(sports, displayName string) bool {
	return containsAnyFolded(sports, "e-bike", "ebike", "e-mountain") ||
		containsAnyFolded(displayName, "e-bike", "ebike", "e-mountain")
}

func mapStravaShoeType(sports string) string {
	_, predicates := mapStravaDefaultSportDefaults(sports)
	for _, predicate := range predicates {
		switch predicate.SportType {
		case "cycling":
			return "shoes.cycling"
		case "running":
			if predicate.SubType != nil && *predicate.SubType == "trail" {
				return "shoes.running.trail"
			}
			return "shoes.running"
		case "hiking", "walking":
			return "shoes.hiking"
		case "rock_climbing":
			return "shoes.climbing"
		case "strength_training", "training", "fitness_equipment":
			return "shoes.training"
		}
	}
	return "shoes"
}

// mapStravaDefaultSportPredicates returns the default sports the export lists
// for an item. The list is empty, not nil, when there are none: an account
// kept in the workshop reads nil as the sports of the gear type, and automatic
// assignment would then pick gear that has no default sports at the source.
func mapStravaDefaultSportPredicates(sports string) []gear.GearDefaultPredicate {
	_, predicates := mapStravaDefaultSportDefaults(sports)
	return predicates
}

func mapStravaDefaultSportDefaults(sports string) ([]string, []gear.GearDefaultPredicate) {
	// Detect separator: pipe takes precedence (English export).
	sep := ","
	if strings.Contains(sports, "|") {
		sep = "|"
	}
	var defaultSports []string
	predicates := []gear.GearDefaultPredicate{}
	seenSports := make(map[string]bool)
	seenPredicates := make(map[string]bool)
	for s := range strings.SplitSeq(sports, sep) {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		predicate, ok := gear.GearDefaultPredicateForSource(sport.SourceStrava, s)
		if !ok || predicate.SportType == "" {
			continue
		}
		if !seenSports[predicate.SportType] {
			defaultSports = append(defaultSports, predicate.SportType)
			seenSports[predicate.SportType] = true
		}
		key := gearDefaultPredicateKey(predicate)
		if !seenPredicates[key] {
			predicates = append(predicates, predicate)
			seenPredicates[key] = true
		}
	}
	return defaultSports, predicates
}

func gearDefaultPredicateKey(predicate gear.GearDefaultPredicate) string {
	key := predicate.SportType
	if predicate.SubType != nil {
		key += ":" + *predicate.SubType
	}
	if predicate.Modifiers != nil {
		if predicate.Modifiers.IsElectric != nil {
			key += "|is_electric=" + boolString(*predicate.Modifiers.IsElectric)
		}
		if predicate.Modifiers.IsIndoor != nil {
			key += "|is_indoor=" + boolString(*predicate.Modifiers.IsIndoor)
		}
		if predicate.Modifiers.IsVirtual != nil {
			key += "|is_virtual=" + boolString(*predicate.Modifiers.IsVirtual)
		}
	}
	return key
}

func boolString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func containsAnyFolded(value string, needles ...string) bool {
	lower := strings.ToLower(value)
	for _, needle := range needles {
		if strings.Contains(lower, strings.ToLower(needle)) {
			return true
		}
	}
	return false
}
