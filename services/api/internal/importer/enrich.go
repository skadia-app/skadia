package importer

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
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
	maps.Copy(fields, duplicateSportUpdateFields(existing, newData))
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

// missingSportDetails returns the subtype and modifiers that newData adds to a
// stored sport it agrees with. The details of another sport or subtype
// describe a different discipline and are left out.
func missingSportDetails(existing *model.Activity, newData *model.ActivityData) map[string]any {
	if existing.SportType != newData.SportType {
		return nil
	}
	var stored SportSnapshot
	if existing.SubType != nil {
		stored.SubType = *existing.SubType
	}
	if SportSnapshotOf(newData).SubTypesDiffer(stored) {
		return nil
	}
	return duplicateSportUpdateFields(existing, newData)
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
	return database.FileTotalsFromData(data)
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
	return enrichActivity(ctx, db, existingID, existing, newData, false)
}

// enrichActivity is EnrichActivity; preserveSport keeps a specific stored
// sport and only adds its missing details.
func enrichActivity(ctx context.Context, db *database.DB, existingID string, existing *model.Activity, newData *model.ActivityData, preserveSport bool) (int, error) {
	if newData == nil {
		return 0, nil
	}
	fields := buildEnrichFields(existing, newData)
	directFields := duplicateSportUpdateFields(existing, newData)
	for col := range directFields {
		delete(fields, col)
	}
	if preserveSport && !sport.IsUnspecified(existing.SportType) {
		directFields = missingSportDetails(existing, newData)
	}
	_, sportChanges := directFields["sport_type"]
	_, subTypeChanges := directFields["sub_type"]
	if !sportChanges && !subTypeChanges && existing.SportType != "" {
		recomputeMovingTimeForStoredSport(existing, newData)
	}
	if len(fields) > 0 {
		if err := db.UpdateEnrichmentFieldsSafe(ctx, existingID, fields); err != nil {
			return 0, err
		}
	}
	if len(directFields) > 0 {
		if err := db.UpdateImportedSport(ctx, existingID, directFields); err != nil {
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

// enrichStoredActivity runs enrichActivity for an activity that is not
// processed again afterwards and refreshes what depends on the changed fields,
// such as heatmap, best efforts and metadata file. It returns whether any field
// was submitted.
func (s *Service) enrichStoredActivity(ctx context.Context, stored *model.Activity, data *model.ActivityData, preserveSport bool) (bool, error) {
	count, err := enrichActivity(ctx, s.DB, stored.ID, stored, data, preserveSport)
	if count == 0 {
		return false, err
	}
	// The fields are stored now, so another import would not see a change and
	// not repeat a missed refresh. As after a full import, a failed refresh is
	// logged but does not fail the activity.
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	enriched, getErr := s.DB.GetActivity(refreshCtx, stored.ID)
	if getErr != nil {
		slog.Warn("import: reload enriched activity failed", "activity_id", stored.ID, "reason", importdiag.LogReason(getErr))
		return true, err
	}
	reconciler := &activitysync.Reconciler{DB: s.DB, ShadowFS: s.ShadowFS, BestEfforts: s.BestEfforts}
	if s.ActivityFileRefresher != nil {
		reconciler.RefreshFilePath = func(ctx context.Context, userID, activityID string) error {
			s.ActivityFileRefresher(ctx, userID, activityID, "")
			return nil
		}
	}
	// The reconciler logs its failures itself.
	_, _ = reconciler.ReconcileAfterChange(refreshCtx, stored, enriched, activitysync.ReconcileOptions{SyncBestEfforts: true})
	return true, err
}

// ReplaceActivity prepares a replacement for PostProcess. Callers already
// holding the activity lock use replaceActivityLocked directly.
func ReplaceActivity(ctx context.Context, db *database.DB, existingID string, newData *model.ActivityData) error {
	if newData == nil {
		return nil
	}
	s := &Service{DB: db}
	unlock, err := s.acquirePostProcessLocks(ctx, existingID)
	if err != nil {
		return err
	}
	defer unlock()
	existing, err := db.GetActivity(ctx, existingID)
	if err != nil {
		return err
	}
	if existing == nil {
		return fmt.Errorf("activity no longer exists")
	}
	return s.replaceActivityLocked(ctx, existing, newData, false)
}

// recomputeMovingTimeForStoredSport makes the moving time of new data follow
// the sport the activity keeps.
func recomputeMovingTimeForStoredSport(existing *model.Activity, data *model.ActivityData) {
	var subType string
	if existing.SubType != nil {
		subType = *existing.SubType
	}
	activityutil.RecomputeMovingTimeForSport(data, existing.SportType, subType)
}

func (s *Service) replaceActivityLocked(ctx context.Context, existing *model.Activity, data *model.ActivityData, preserveSport bool) error {
	preserveSport = preserveSport && !sport.IsUnspecified(existing.SportType)
	var details map[string]any
	if preserveSport {
		details = missingSportDetails(existing, data)
	}
	_, subTypeChanges := details["sub_type"]
	if (preserveSport || existing.SportTypeIsManual) && !subTypeChanges {
		recomputeMovingTimeForStoredSport(existing, data)
	}
	// Register before changing even the elapsed time. Writing the pending
	// file identity opens a bounded handoff until PostProcess takes the
	// activity lock, assigns the imported gear and completes the refresh.
	if err := s.DB.BeginRuleGearImport(ctx, existing.UserID, existing.ID, ""); err != nil {
		return fmt.Errorf("begin replacement gear import: %w", err)
	}
	// Written first, so that the replacement keeps them with the stored sport.
	if err := s.DB.UpdateImportedSport(ctx, existing.ID, details); err != nil {
		s.abortGearImport(ctx, existing.UserID, existing.ID)
		return fmt.Errorf("add missing sport details: %w", err)
	}
	if err := s.DB.ReplaceActivityMetrics(ctx, existing.UserID, existing.ID, data, isDifferentFile(existing, data), preserveSport); err != nil {
		s.abortGearImport(ctx, existing.UserID, existing.ID)
		return err
	}
	return nil
}
