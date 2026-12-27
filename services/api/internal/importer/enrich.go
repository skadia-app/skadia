package importer

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// buildEnrichFields forwards the common missing-value selection. The database
// recalculates it under the activity row lock before applying the changes.
func buildEnrichFields(existing *model.Activity, data *model.ActivityData) map[string]any {
	return activityutil.ImportedEnrichmentFields(existing, data)
}

func duplicateSportUpdateFields(existing *model.Activity, data *model.ActivityData) map[string]any {
	return activityutil.ImportedSportFields(existing, data, false)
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

// EnrichActivity fills missing fields while holding the current activity row.
// Scalar COALESCE writes, sport additions and file totals commit together.
// The governed totals only fill file values that are not stored yet
// (FillMissingOnly); the plausibility check then re-evaluates the activity.
// A trimmed or split activity takes only values of its part (shownRecording).
// The count describes submitted fields and effective metric changes after commit.
func EnrichActivity(ctx context.Context, db *database.DB, existingID string, newData *model.ActivityData) (int, error) {
	if newData == nil {
		return 0, nil
	}
	s := &Service{DB: db}
	unlock, err := s.acquirePostProcessLocks(ctx, existingID)
	if err != nil {
		return 0, err
	}
	defer unlock()
	existing, err := db.GetActivity(ctx, existingID)
	if err != nil {
		return 0, err
	}
	if existing == nil {
		return 0, database.ErrActivityNotFound
	}
	shown, _, err := s.addedRecording(ctx, existing, newData, false)
	if err != nil {
		return 0, err
	}
	return db.EnrichImportedActivity(ctx, existing.UserID, existingID, shown, false)
}

// enrichStoredActivity applies missing fields; preserveSport keeps a specific
// stored sport and only adds its missing details. Successful reads are reconciled
// after metadata gear is finished; a post-commit error still needs a refresh.
func (s *Service) enrichStoredActivity(ctx context.Context, stored *model.Activity, data *model.ActivityData, preserveSport bool) (bool, error) {
	count, err := s.DB.EnrichImportedActivity(ctx, stored.UserID, stored.ID, data, preserveSport)
	if err != nil && count > 0 {
		s.reconcileStoredActivity(ctx, stored)
	}
	return count > 0, err
}

func (s *Service) reconcileStoredActivity(ctx context.Context, stored *model.Activity) {
	if stored == nil {
		return
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	enriched, getErr := s.DB.GetActivity(refreshCtx, stored.ID)
	if getErr != nil {
		slog.Warn("import: reload enriched activity failed", "activity_id", stored.ID, "reason", importdiag.LogReason(getErr))
		return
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
}

// ReplaceActivity prepares a replacement for PostProcess. Callers already
// holding the activity lock use replaceActivityLocked directly. A trimmed or
// split activity keeps its part, and its recording if newData has another one.
func ReplaceActivity(ctx context.Context, db *database.DB, existingID string, newData *model.ActivityData) error {
	return replaceActivity(ctx, db, existingID, newData, nil)
}

// RestoreActivity replaces metrics synchronously. A library restore keeps
// the stored streams and has no PostProcess phase to finish an import.
func RestoreActivity(ctx context.Context, db *database.DB, userID, existingID string, newData *model.ActivityData) error {
	return replaceActivity(ctx, db, existingID, newData, &userID)
}

func replaceActivity(ctx context.Context, db *database.DB, existingID string, newData *model.ActivityData, restoreOwner *string) error {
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
	if existing == nil || restoreOwner != nil && existing.UserID != *restoreOwner {
		return fmt.Errorf("activity no longer exists")
	}
	// A regular import can have started while the restore waited for the lock.
	if restoreOwner != nil {
		if !existing.CanRestoreStandalone() {
			return database.ErrRestoreManaged
		}
		// Earlier replacements could leave unfinished processing without a
		// pending hash. Only the regular import can safely finish that work.
		info, err := db.GetActivityReprocessInfo(ctx, existingID)
		if err != nil {
			return err
		}
		if info == nil || info.UserID != *restoreOwner || info.ImportPending || info.TotalsUnavailable || info.GearProcessing {
			return database.ErrRestoreManaged
		}
	}
	shown, keepsRecording, err := s.shownRecording(ctx, existing, newData, false)
	if err != nil {
		return err
	}
	if keepsRecording {
		_, err := db.EnrichImportedActivity(ctx, existing.UserID, existingID, shown, false)
		return err
	}
	if restoreOwner != nil {
		return db.RestoreActivityMetrics(ctx, existing.UserID, existingID, shown, isDifferentFile(existing, shown))
	}
	if err := s.replaceActivityLocked(ctx, existing, shown, false, nil); err != nil {
		return err
	}
	newData.ImportPendingHash = shown.ImportPendingHash
	return nil
}

func (s *Service) replaceActivityLocked(ctx context.Context, existing *model.Activity, data *model.ActivityData, preserveSport bool, finish *activityFinish) error {
	// Register before changing even the elapsed time. Writing the pending
	// file identity opens a bounded handoff until PostProcess takes the
	// activity lock, assigns the imported gear and completes the refresh.
	if _, err := s.DB.BeginRuleGearImport(ctx, existing.UserID, existing.ID, database.RecordedGear{}); err != nil {
		return fmt.Errorf("begin replacement gear import: %w", err)
	}
	var err error
	if finish != nil {
		err = finish.commit(ctx, s.DB, data)
	} else {
		err = s.DB.ReplaceActivityMetrics(ctx, existing.UserID, existing.ID, data, isDifferentFile(existing, data), preserveSport)
	}
	if err != nil {
		s.abortGearImport(ctx, existing.UserID, existing.ID)
		return err
	}
	return nil
}
