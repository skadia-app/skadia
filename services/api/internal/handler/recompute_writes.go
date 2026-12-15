package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A device-only request reports a protected assignment. A broader run keeps
// the configured recorder and proceeds with the remaining scopes.
func (r *activityRecompute) assignRecorder(ctx context.Context, data *model.ActivityData, devicesOnly bool) error {
	d := data.RecordingDevice
	if d == nil || (model.IsExportedRecorder(d.Type, d.ManufacturerID, d.ProductID) && data.SourceDevice == "") {
		return nil
	}
	if err := r.h.DB.SetRuleSourcesUnavailable(ctx, r.userID, r.activityID, true, "recorder"); err != nil {
		return err
	}
	d.UserID, d.SeenAt = r.userID, data.StartedAt
	if err := r.h.DB.ReprocessRecordingDevice(ctx, r.activityID, *d, r.bulk); err != nil {
		if devicesOnly || !errors.Is(err, database.ErrRecorderConfigured) {
			return fmt.Errorf("reprocess recording device: %w", err)
		}
		slog.Warn("reprocess: kept configured recording device", "activity_id", r.activityID)
		return nil
	}
	return r.markSourcesReady(ctx, "recorder")
}
