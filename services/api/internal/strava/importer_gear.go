package strava

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"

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

var gearFiles = []string{"bikes.csv", "shoes.csv", "components.csv"}

func (g *GearImporter) Detect(src ExportSource) (bool, int, error) {
	found, count := false, 0
	var firstErr error
	for _, file := range gearFiles {
		detected, rows, err := detectCSV(src, file)
		found = found || detected
		count += rows
		firstErr = cmp.Or(firstErr, err)
	}
	return found, count, firstErr
}

func (g *GearImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}

	// Maps Strava bike name → skadia gear ID (for component assignment)
	bikeNameToID := make(map[string]string)

	var batchIDPtr *string
	if params.JobID != "" {
		batchIDPtr = &params.JobID
	}

	bikesRows, bikesErr := params.Source.ReadCSV(gearFiles[0])
	shoesRows, shoesErr := params.Source.ReadCSV(gearFiles[1])
	compRows, compErr := params.Source.ReadCSV(gearFiles[2])
	for i, err := range []error{bikesErr, shoesErr, compErr} {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("strava gear: cannot read file", "file_index", i+1, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedFileUnreadable, gearFiles[i], fmt.Sprintf("gear file %d (csv): %s", i+1, reason))
		}
	}

	total := 0
	if bikesErr == nil && len(bikesRows) >= 2 {
		total += len(bikesRows) - 1
	}
	if shoesErr == nil && len(shoesRows) >= 2 {
		total += len(shoesRows) - 1
	}
	if compErr == nil && len(compRows) >= 2 {
		total += len(compRows) - 1
	}
	current := 0

	// --- Bikes ---
	if bikesErr == nil && len(bikesRows) >= 2 {
		hdr := CSVHeader(bikesRows[0])
		for i, row := range bikesRows[1:] {
			current++
			if params.OnProgress != nil {
				params.OnProgress(current, total, fmt.Sprintf("gear: %d/%d", current, total))
			}

			name := hdrVal(row, hdr, "Fahrradname")
			brand := hdrVal(row, hdr, "Fahrradmarke")
			modelStr := hdrVal(row, hdr, "Fahrradmodell")
			sports := hdrVal(row, hdr, "Fahrrad-Standardsportarten")

			// Derive a meaningful display name
			displayName := buildGearName(name, brand, modelStr)

			tracker := params.DB.NewImportTracker(ctx, params.UserID, "strava", "", nil, batchIDPtr, model.ImportTypeGear)
			tracker.Processing(ctx)

			modifiers := map[string]any{}
			if isElectricBikeGear(sports, displayName) {
				modifiers["is_electric"] = true
			}

			// Check for duplicate by name
			exists, gearID, err := params.DB.GearExistsByNameForUser(ctx, params.UserID, displayName)
			if err != nil {
				reason := importutil.SafeErrorReason(err)
				slog.Warn("strava gear: check exists failed", "module", "gear", "category", "bike", "row", i+1, "reason", importutil.LogReason(err))
				result.Fail(importutil.FailedEntryNotSaved, displayName, fmt.Sprintf("gear bike row %d: %s", i+1, reason))
				tracker.Error(ctx, err)
				continue
			}
			if exists {
				result.Skipped++
				bikeNameToID[name] = gearID
				tracker.Skipped(ctx, "duplicate", nil)
				continue
			}

			var brandPtr, modelPtr *string
			if brand != "" {
				brandPtr = &brand
			}
			if modelStr != "" {
				modelPtr = &modelStr
			}

			var applicablePredicates *[]gear.GearDefaultPredicate
			if sports != "" {
				_, preds := mapStravaDefaultSportDefaults(sports)
				applicablePredicates = &preds
			}

			create := &model.GearCreate{
				Name:                      displayName,
				Type:                      "bike",
				Brand:                     brandPtr,
				Model:                     modelPtr,
				ApplicableSportPredicates: applicablePredicates,
				Modifiers:                 modifiers,
			}

			gear, err := params.DB.CreateGear(ctx, params.UserID, create)
			if err != nil {
				reason := importutil.SafeErrorReason(err)
				slog.Warn("strava gear: create bike failed", "module", "gear", "category", "bike", "row", i+1, "reason", importutil.LogReason(err))
				result.Fail(importutil.FailedEntryNotSaved, displayName, fmt.Sprintf("gear bike row %d: %s", i+1, reason))
				tracker.Error(ctx, errors.New(reason))
				continue
			}
			bikeNameToID[name] = gear.ID
			tracker.Completed(ctx, "")
			result.Imported++
			slog.Info("strava gear: imported bike", "id", gear.ID)
		}
	}

	// --- Shoes ---
	if shoesErr == nil && len(shoesRows) >= 2 {
		hdr := CSVHeader(shoesRows[0])
		for i, row := range shoesRows[1:] {
			current++
			if params.OnProgress != nil {
				params.OnProgress(current, total, fmt.Sprintf("gear: %d/%d", current, total))
			}

			name := hdrVal(row, hdr, "Schuhname")
			brand := hdrVal(row, hdr, "Schuhmarke")
			modelStr := hdrVal(row, hdr, "Schuhmodell")
			sports := hdrVal(row, hdr, "Schuh-Standardsportarten")

			displayName := buildGearName(name, brand, modelStr)

			tracker := params.DB.NewImportTracker(ctx, params.UserID, "strava", "", nil, batchIDPtr, model.ImportTypeGear)
			tracker.Processing(ctx)

			// Check for duplicate by name
			exists, _, err := params.DB.GearExistsByNameForUser(ctx, params.UserID, displayName)
			if err != nil {
				reason := importutil.SafeErrorReason(err)
				slog.Warn("strava gear: check exists failed", "module", "gear", "category", "shoes", "row", i+1, "reason", importutil.LogReason(err))
				result.Fail(importutil.FailedEntryNotSaved, displayName, fmt.Sprintf("gear shoes row %d: %s", i+1, reason))
				tracker.Error(ctx, err)
				continue
			}
			if exists {
				result.Skipped++
				tracker.Skipped(ctx, "duplicate", nil)
				continue
			}

			var brandPtr, modelPtr *string
			if brand != "" {
				brandPtr = &brand
			}
			if modelStr != "" {
				modelPtr = &modelStr
			}

			var applicablePredicates *[]gear.GearDefaultPredicate
			if sports != "" {
				_, preds := mapStravaDefaultSportDefaults(sports)
				applicablePredicates = &preds
			}

			create := &model.GearCreate{
				Name:                      displayName,
				Type:                      mapStravaShoeType(sports),
				Brand:                     brandPtr,
				Model:                     modelPtr,
				ApplicableSportPredicates: applicablePredicates,
			}

			gear, err := params.DB.CreateGear(ctx, params.UserID, create)
			if err != nil {
				reason := importutil.SafeErrorReason(err)
				slog.Warn("strava gear: create shoes failed", "module", "gear", "category", "shoes", "row", i+1, "reason", importutil.LogReason(err))
				result.Fail(importutil.FailedEntryNotSaved, displayName, fmt.Sprintf("gear shoes row %d: %s", i+1, reason))
				tracker.Error(ctx, errors.New(reason))
				continue
			}
			tracker.Completed(ctx, "")
			result.Imported++
			slog.Info("strava gear: imported shoes", "id", gear.ID)
		}
	}

	// --- Components ---
	if compErr == nil && len(compRows) >= 2 {
		hdr := CSVHeader(compRows[0])
		for i, row := range compRows[1:] {
			current++
			if params.OnProgress != nil {
				params.OnProgress(current, total, fmt.Sprintf("gear: %d/%d", current, total))
			}

			bikeName := hdrVal(row, hdr, "Fahrradname")
			compType := hdrVal(row, hdr, "Komponentenart")
			compBrand := hdrVal(row, hdr, "Komponentenmarke")
			compModel := hdrVal(row, hdr, "Komponentenmodell")

			gearID, ok := bikeNameToID[bikeName]
			if !ok || gearID == "" {
				// Try to look up gear by name
				exists, id, err := params.DB.GearExistsByNameForUser(ctx, params.UserID, bikeName)
				if err != nil {
					result.Fail(importutil.FailedEntryNotSaved, bikeName+": "+compType, fmt.Sprintf("gear component row %d: %s", i+1, importutil.SafeErrorReason(err)))
					continue
				}
				if !exists {
					result.Skipped++
					continue
				}
				gearID = id
				bikeNameToID[bikeName] = gearID
			}

			compName := compType
			if compModel != "" {
				compName = compType + " " + compModel
			}

			var brandPtr, modelPtr *string
			if compBrand != "" {
				b := strings.TrimSpace(compBrand)
				brandPtr = &b
			}
			if compModel != "" {
				m := strings.TrimSpace(compModel)
				modelPtr = &m
			}

			mappedType := mapComponentType(compType)
			exists, err := g.skipOrUpdateExistingComponent(ctx, params, gearID, compName, mappedType, i+1)
			if err != nil {
				result.Fail(importutil.FailedEntryNotSaved, bikeName+": "+compType, fmt.Sprintf("gear component row %d: %s", i+1, importutil.SafeErrorReason(err)))
				continue
			}
			if exists {
				result.Skipped++
				continue
			}

			create := &model.GearComponentCreate{
				Name:  compName,
				Type:  mappedType,
				Brand: brandPtr,
				Model: modelPtr,
			}

			if _, err := params.DB.CreateComponent(ctx, gearID, create); err != nil {
				slog.Warn("strava gear: create component failed", "module", "gear", "category", "component", "row", i+1, "type", mappedType, "reason", importutil.LogReason(err))
				result.Fail(importutil.FailedEntryNotSaved, bikeName+": "+compType, fmt.Sprintf("gear component row %d: %s", i+1, importutil.SafeErrorReason(err)))
				continue
			}
			result.Imported++
		}
	}

	slog.Info("strava gear import done", "imported", result.Imported, "skipped", result.Skipped)
	return result, nil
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
