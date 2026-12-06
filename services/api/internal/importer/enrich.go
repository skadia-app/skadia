package importer

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// buildEnrichFields erstellt die Map der zu aktualisierenden Felder für EnrichActivity.
// Nur Felder bei denen existing nil/0 ist UND newData non-zero hat werden inkludiert.
// Die COALESCE-Logik im DB-Layer (UpdateEnrichmentFieldsSafe) ist ein zusätzliches
// Safety-Net gegen Race Conditions bei parallelen Imports.
//
// Regel: 0 gilt als "nicht gesetzt" für alle numerischen Metriken.
//
// The governed totals (distance, elevation gain/loss, moving time, speeds)
// are not part of the map; EnrichActivity fills them through
// ApplyActivityTotals.
func buildEnrichFields(existing *model.Activity, newData *model.ActivityData) map[string]any {
	fields := map[string]any{}
	missingF := func(p *float64) bool { return p == nil || *p == 0 }
	missingI := func(p *int) bool { return p == nil || *p == 0 }

	if newData.AvgHeartRate > 0 && (existing == nil || missingF(existing.AvgHeartRate)) {
		fields["avg_heart_rate"] = newData.AvgHeartRate
	}
	if newData.MaxHeartRate > 0 && (existing == nil || missingI(existing.MaxHeartRate)) {
		fields["max_heart_rate"] = newData.MaxHeartRate
	}
	if newData.AvgPowerW > 0 && (existing == nil || missingF(existing.AvgPowerW)) {
		fields["avg_power_w"] = newData.AvgPowerW
	}
	if newData.MaxPowerW > 0 && (existing == nil || missingI(existing.MaxPowerW)) {
		fields["max_power_w"] = newData.MaxPowerW
	}
	if newData.AvgCadence > 0 && (existing == nil || missingF(existing.AvgCadence)) {
		fields["avg_cadence"] = newData.AvgCadence
	}
	if newData.AvgTemperatureC != 0 && (existing == nil || missingF(existing.AvgTemperatureC)) {
		fields["avg_temperature_c"] = newData.AvgTemperatureC
	}
	if newData.MaxElevationM != 0 && (existing == nil || missingF(existing.MaxElevationM)) {
		fields["max_elevation_m"] = newData.MaxElevationM
	}
	if newData.MinElevationM != 0 && (existing == nil || missingF(existing.MinElevationM)) {
		fields["min_elevation_m"] = newData.MinElevationM
	}
	if newData.TSS > 0 && (existing == nil || missingF(existing.TSS)) {
		fields["tss"] = newData.TSS
	}
	for col, val := range duplicateSportUpdateFields(existing, newData) {
		fields[col] = val
	}
	return fields
}

// buildReplaceFields returns the fields ReplaceActivity may overwrite.
// Parser snapshots are updated on import, while manual sport decisions keep
// their effective tuple and modifiers. The governed totals are not part of
// the map; ReplaceActivity stores them through ApplyActivityTotals.
func buildReplaceFields(existing *model.Activity, newData *model.ActivityData) map[string]any {
	fields := map[string]any{
		"avg_heart_rate":    newData.AvgHeartRate,
		"max_heart_rate":    newData.MaxHeartRate,
		"avg_power_w":       newData.AvgPowerW,
		"max_power_w":       newData.MaxPowerW,
		"avg_cadence":       newData.AvgCadence,
		"avg_temperature_c": newData.AvgTemperatureC,
		"max_elevation_m":   newData.MaxElevationM,
		"min_elevation_m":   newData.MinElevationM,
		"tss":               newData.TSS,
		"parsed_sport_type": newData.SportType,
		"parsed_sub_type":   nilIfEmptySportField(newData.SubType),
	}

	if existing == nil || !existing.SportTypeIsManual {
		fields["sport_type"] = newData.SportType
		fields["sub_type"] = nilIfEmptySportField(newData.SubType)
		fields["is_indoor"] = newData.IsIndoor
		fields["is_electric"] = newData.IsElectric
		fields["is_virtual"] = newData.IsVirtual
		fields["exclude_from_heatmap"] = newData.IsVirtual
	}
	return fields
}

func duplicateSportUpdateFields(existing *model.Activity, newData *model.ActivityData) map[string]any {
	fields := map[string]any{}
	if existing == nil || newData == nil || newData.SportType == "" {
		return fields
	}
	if existing.SportTypeIsManual {
		return fields
	}

	existingSubType := ""
	if existing.SubType != nil {
		existingSubType = *existing.SubType
	}

	if existing.SportType == "" || existing.SportType == "generic" || existing.SportType == "unknown" {
		fields["sport_type"] = newData.SportType
		fields["sub_type"] = nilIfEmptySportField(newData.SubType)
		fields["parsed_sport_type"] = newData.SportType
		fields["parsed_sub_type"] = nilIfEmptySportField(newData.SubType)
	} else if existing.SportType == newData.SportType && (existingSubType == "" || existingSubType == "generic") && newData.SubType != "" && newData.SubType != "generic" {
		fields["sub_type"] = newData.SubType
		fields["parsed_sub_type"] = newData.SubType
	}

	if newData.IsElectric && !existing.IsElectric {
		fields["is_electric"] = true
	}
	if newData.IsIndoor && !existing.IsIndoor {
		fields["is_indoor"] = true
	}
	if newData.IsVirtual && !existing.IsVirtual {
		fields["is_virtual"] = true
		fields["exclude_from_heatmap"] = true
	}
	return fields
}

func nilIfEmptySportField(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// FileTotals returns the totals parsed from data as file values for
// ApplyActivityTotals. Zero counts as absent, as on insert. Empty origins
// are defaulted by the write path from the activity's original file format.
func FileTotals(data *model.ActivityData) *database.FileTotals {
	pos := func(v float64) *float64 {
		if v == 0 {
			return nil
		}
		return &v
	}
	return &database.FileTotals{
		DistanceM:      pos(data.DistanceM),
		ElevationGainM: pos(data.ElevationGainM),
		ElevationLossM: pos(data.ElevationLossM),
		MovingTimeS:    pos(float64(data.MovingTimeS)),
		AvgSpeedMS:     pos(data.AvgSpeedMS),
		MaxSpeedMS:     pos(data.MaxSpeedMS),
		Origins:        data.TotalsOrigins,
	}
}

// isDifferentFile reports whether newData comes from another file than the
// stored activity. Without a hash on either side the file counts as
// different.
func isDifferentFile(existing *model.Activity, newData *model.ActivityData) bool {
	if existing.FileHash == nil || *existing.FileHash == "" || newData.FileHash == "" {
		return true
	}
	return *existing.FileHash != newData.FileHash
}

// EnrichActivity füllt fehlende Felder einer bestehenden Aktivität aus neuen Daten.
// Verwendet COALESCE-Semantik im DB-Layer: existierende Werte werden nie überschrieben.
// Parallele Imports sind damit race-condition-frei — kein Locking nötig.
// The governed totals only fill file values that are not stored yet
// (FillMissingOnly); the plausibility check then re-evaluates the activity.
// Gibt die Anzahl übermittelter Felder zurück (nicht alle werden notwendigerweise geschrieben).
func EnrichActivity(ctx context.Context, db *database.DB, existingID string, existing *model.Activity, newData *model.ActivityData) (int, error) {
	if newData == nil {
		return 0, nil
	}
	fields := buildEnrichFields(existing, newData)
	directFields := duplicateSportUpdateFields(existing, newData)
	for col := range directFields {
		delete(fields, col)
	}
	if len(fields) > 0 {
		if err := db.UpdateEnrichmentFieldsSafe(ctx, existingID, fields); err != nil {
			return 0, err
		}
	}
	if len(directFields) > 0 {
		if err := db.UpdateEnrichmentFields(ctx, existingID, directFields); err != nil {
			return 0, err
		}
	}
	// After the sport and modifier updates: they decide the check's
	// eligibility.
	ch, err := db.ApplyActivityTotals(ctx, existingID, database.TotalsOptions{
		File:            FileTotals(newData),
		FillMissingOnly: true,
	})
	if err != nil {
		return len(fields) + len(directFields), fmt.Errorf("apply activity totals: %w", err)
	}
	return len(fields) + len(directFields) + len(ch.Metrics), nil
}

// ReplaceActivity überschreibt alle Felder einer Aktivität mit neuen Daten.
// The governed totals are stored as new file values without a check: the
// streams are replaced afterwards (PostProcess), which re-evaluates. A
// different file drops automatic decisions; user decisions stay.
func ReplaceActivity(ctx context.Context, db *database.DB, existingID string, newData *model.ActivityData) error {
	if newData == nil {
		return nil
	}
	existing, err := db.GetActivity(ctx, existingID)
	if err != nil {
		return err
	}
	if existing == nil {
		return nil // deleted meanwhile: nothing to replace
	}
	if err := db.UpdateEnrichmentFields(ctx, existingID, buildReplaceFields(existing, newData)); err != nil {
		return err
	}
	// The activity now stands for the new file: later re-imports compare
	// against its hash (duplicate detection, isDifferentFile).
	if err := db.SetReplacedFileIdentity(ctx, existingID, newData.FileHash, newData.FileFormat, newData.OriginalName); err != nil {
		return err
	}
	// The stored format may still describe the previously stored original
	// until post-processing links the new one, so the default origins of
	// the new values follow the replacing file's own format.
	file := FileTotals(newData)
	if newData.FileFormat != "" {
		file.Origins = file.Origins.OrDefault(newData.FileFormat, false)
	}
	if _, err := db.ApplyActivityTotals(ctx, existingID, database.TotalsOptions{
		File:         file,
		ReplacedFile: isDifferentFile(existing, newData),
		SkipCheck:    true,
	}); err != nil {
		return fmt.Errorf("apply activity totals: %w", err)
	}
	return nil
}
