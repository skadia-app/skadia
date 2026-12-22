package activityutil

import (
	"maps"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ImportedEnrichmentFields selects missing scalar metrics and additive sport details.
// Governed totals are handled separately by the database totals writer.
func ImportedEnrichmentFields(existing *model.Activity, newData *model.ActivityData) map[string]any {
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
	maps.Copy(fields, ImportedSportFields(existing, newData, false))
	return fields
}

// ImportedSportFields selects only additions allowed by the current stored tuple.
// Manual choices are unchanged; preserveSport also rejects another specific tuple.
func ImportedSportFields(existing *model.Activity, newData *model.ActivityData, preserveSport bool) map[string]any {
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
	if preserveSport && !sport.IsUnspecified(existing.SportType) {
		if existing.SportType != newData.SportType ||
			(sport.CanonicalSubTypeID(existingSubType) != "" && sport.CanonicalSubTypeID(newData.SubType) != "" && existingSubType != newData.SubType) {
			return fields
		}
	}

	if sport.IsUnspecified(existing.SportType) {
		fields["sport_type"] = newData.SportType
		fields["sub_type"] = nilIfEmptySportField(newData.SubType)
		fields["parsed_sport_type"] = newData.SportType
		fields["parsed_sub_type"] = nilIfEmptySportField(newData.SubType)
	} else if existing.SportType == newData.SportType && (existingSubType == "" || existingSubType == "generic") && newData.SubType != "" && newData.SubType != "generic" {
		fields["sub_type"] = newData.SubType
		// The reference can still name another sport, so both parts change.
		fields["parsed_sport_type"] = newData.SportType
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
