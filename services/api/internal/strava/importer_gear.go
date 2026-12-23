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
		g.importParts(ctx, params, rows, bikes, progress, &partCount, result)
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

		create := &model.GearCreate{ID: row.match.SourceID, Name: row.displayName, Type: "bike", Brand: optional(row.brand), Model: optional(row.model)}
		if row.sports != "" {
			_, preds := mapStravaDefaultSportDefaults(row.sports)
			create.ApplicableSportPredicates = &preds
		}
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

// importParts creates the parts of the bikes that are not there yet by name.
func (g *GearImporter) importParts(ctx context.Context, params ImportParams, rows [][]string, bikes []sourceGear, progress func(), count *importutil.KindResult, result *ImportResult) {
	hdr := CSVHeader(rows[0])
	for i, row := range rows[1:] {
		progress()
		bikeName, compType := hdrVal(row, hdr, "Fahrradname"), hdrVal(row, hdr, "Komponentenart")
		compBrand, compModel := hdrVal(row, hdr, "Komponentenmarke"), hdrVal(row, hdr, "Komponentenmodell")
		compName := strings.TrimSpace(compType + " " + compModel)
		label := strings.TrimPrefix(bikeName+": "+compName, ": ")
		fail := func(err error) {
			count.Fail(1, importutil.FailedEntryNotSaved, label)
			result.Errors = append(result.Errors, fmt.Sprintf("gear component row %d: %s", i+1, importutil.SafeErrorReason(err)))
		}

		bike, err := gearNamed(ctx, params.DB, params.UserID, "bike", bikeName, bikes)
		if err != nil {
			fail(err)
			continue
		}
		gearID := bike.single()
		if gearID == "" {
			count.Open++
			importutil.AddReview(&count.Review, importutil.ReviewPartGear, label)
			continue
		}

		mappedType := mapComponentType(compType)
		exists, err := g.skipOrUpdateExistingComponent(ctx, params, gearID, compName, mappedType, i+1)
		if err != nil {
			fail(err)
			continue
		}
		if exists {
			count.Skipped++
			continue
		}
		create := &model.GearComponentCreate{Name: compName, Type: mappedType, Brand: optional(compBrand), Model: optional(compModel)}
		if _, err := params.DB.CreateComponent(ctx, gearID, create); err != nil {
			slog.Warn("strava gear: create component failed", "module", "gear", "category", "component", "row", i+1, "type", mappedType, "reason", importutil.LogReason(err))
			fail(err)
			continue
		}
		count.Created++
	}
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
	var predicates []gear.GearDefaultPredicate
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

// mapComponentType normalises German component type names.
func mapComponentType(compType string) string {
	compType = strings.TrimSpace(compType)
	lower := strings.ToLower(compType)
	switch {
	case containsAnyFolded(lower, "kettenblatt", "chainring"):
		return "bike.chainring"
	case containsAnyFolded(lower, "kette", "chain"):
		return "bike.chain"
	case strings.Contains(lower, "rahmen"):
		return "bike.frame"
	case containsAnyFolded(lower, "gabel", "fork"):
		return "bike.fork"
	case containsAnyFolded(lower, "daempfer", "dämpfer", "shock"):
		return "bike.shock"
	case containsAnyFolded(lower, "reifen", "tire"):
		return "bike.tire"
	case containsAnyFolded(lower, "schlauch", "tube"):
		return "bike.tube"
	case containsAnyFolded(lower, "kassette", "cassette", "zahnkranz"):
		return "bike.cassette"
	case containsAnyFolded(lower, "bremsbelag", "bremsbeläg", "brake pad", "pad"):
		return "bike.brake_pads"
	case containsAnyFolded(lower, "bremse", "brake"):
		return "bike.brake"
	case strings.Contains(lower, "pedale"), strings.Contains(lower, "pedal"):
		return "bike.pedals"
	case strings.Contains(lower, "sattelstütze"), strings.Contains(lower, "sattelstuetze"), strings.Contains(lower, "seatpost"):
		return "bike.seatpost"
	case strings.Contains(lower, "sattel"), strings.Contains(lower, "saddle"):
		return "bike.saddle"
	case strings.Contains(lower, "lenker"), strings.Contains(lower, "handlebar"):
		return "bike.handlebar"
	case strings.Contains(lower, "vorbau"), strings.Contains(lower, "stem"):
		return "bike.stem"
	case strings.Contains(lower, "kurbel"), strings.Contains(lower, "crank"):
		return "bike.crank_arms"
	case strings.Contains(lower, "umwerfer"), strings.Contains(lower, "front derailleur"):
		return "bike.front_derailleur"
	case strings.Contains(lower, "schaltwerk"), strings.Contains(lower, "derailleur"):
		return "bike.rear_derailleur"
	case strings.Contains(lower, "laufrad"), strings.Contains(lower, "wheel"):
		return "bike.wheel"
	case strings.Contains(lower, "felge"), strings.Contains(lower, "rim"):
		return "bike.rim"
	case strings.Contains(lower, "nabe"), strings.Contains(lower, "hub"):
		return "bike.hub"
	default:
		return "other"
	}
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

func (g *GearImporter) skipOrUpdateExistingComponent(ctx context.Context, params ImportParams, gearID, name, mappedType string, rowNum int) (bool, error) {
	candidates, err := params.DB.FindComponentsByName(ctx, gearID, name)
	if err != nil {
		slog.Warn("strava gear: find existing component failed", "module", "gear", "category", "component", "row", rowNum, "reason", importutil.LogReason(err))
		return false, err
	}
	if len(candidates) == 0 {
		return false, nil
	}
	if mappedType != "" && candidates[0].Type != mappedType {
		if _, err := params.DB.UpdateComponent(ctx, candidates[0].ID, nil, &mappedType, nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			slog.Warn("strava gear: update existing component type failed", "module", "gear", "category", "component", "row", rowNum, "type", mappedType, "reason", importutil.LogReason(err))
			return true, err
		}
	}
	return true, nil
}
