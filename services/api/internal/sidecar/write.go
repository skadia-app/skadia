package sidecar

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// MetaPath returns the logical ShadowFS key for an activity's .meta sidecar.
// Regular activities (have a source file): {user_id}/{file_id}.meta
// Fusion / manual-entry (no source file):  {user_id}/activity-{activity_id}.meta
//
// The "activity-" prefix avoids the (extremely unlikely) collision where a
// generated file_id happens to equal an activity_id UUID string.
//
// Note: this is a logical addressing key, not a raw storage path. ShadowFS
// methods that accept a file_id use their own DB-resolved storage paths.
// Task 35 uses this key for GetCompanion calls on fusion activities.
func MetaPath(userID, activityID string, fileID *string) string {
	if fileID != nil && *fileID != "" {
		return fmt.Sprintf("%s/%s.meta", userID, *fileID)
	}
	return fmt.Sprintf("%s/activity-%s.meta", userID, activityID)
}

// WriteMetaCompanion generates a v3 MetaFile and writes it as .meta companion
// alongside the activity file in ShadowFS. Safe to call with nil arguments —
// returns silently without error. Best-effort: must never block imports.
func WriteMetaCompanion(
	ctx context.Context,
	fs shadowfs.ShadowFS,
	db *database.DB,
	userID, activityID, fileID string,
	data *model.ActivityData,
	activity *model.Activity,
) {
	if err := WriteMetaCompanionErr(ctx, fs, db, userID, activityID, fileID, data, activity); err != nil {
		slog.Warn("sidecar: write .meta companion failed",
			"activity_id", activityID, "file_id", fileID, "error", err)
	}
}

// WriteMetaCompanionErr generates a v3 MetaFile and writes it as a .meta
// companion alongside the activity file in ShadowFS, returning any lookup,
// marshaling, or storage error to the caller.
func WriteMetaCompanionErr(
	ctx context.Context,
	fs shadowfs.ShadowFS,
	db *database.DB,
	userID, activityID, fileID string,
	data *model.ActivityData,
	activity *model.Activity,
) error {
	if fs == nil || fileID == "" {
		return nil
	}
	meta := GenerateMetaFull(activityID, data, activity)
	return writeMetaToCompanionErr(ctx, fs, db, userID, activityID, fileID, meta)
}

// WriteMetaCompanionFor is the preferred entry point when the caller already
// has a fully-populated MetaFile (e.g. fusion activities built via
// GenerateMetaFusion). It resolves the write target based on fileID:
//
//   - fileID != nil && non-empty → writes via PutCompanion (file_id-based path,
//     sets has_sidecar=true on the user_files row).
//   - fileID == nil or empty    → fusion/manual-entry without a source file;
//     writes via PutCompanionAt to the path-only key
//     "{user_id}/activity-{activity_id}.meta" (no user_files row involved).
//
// Best-effort: never returns an error, never blocks the caller.
func WriteMetaCompanionFor(
	ctx context.Context,
	fs shadowfs.ShadowFS,
	db *database.DB,
	userID, activityID string,
	fileID *string,
	meta *MetaFile,
) {
	if fs == nil || meta == nil {
		return
	}

	if fileID != nil && *fileID != "" {
		// Regular activity: go through PutCompanion so user_files gets the row.
		writeMetaToCompanion(ctx, fs, db, userID, activityID, *fileID, meta)
		return
	}

	// Fusion / manual-entry — path-only write via PutCompanionAt.
	// Enrich GearName snapshot the same way writeMetaToCompanion does.
	if meta.GearID != "" && db != nil {
		var gearName string
		if err := db.Pool.QueryRow(ctx,
			`SELECT name FROM gear WHERE id = $1`, meta.GearID,
		).Scan(&gearName); err == nil {
			meta.GearName = gearName
		}
	}

	attachValueDecisions(ctx, db, activityID, meta)

	metaBytes, err := meta.Marshal()
	if err != nil {
		slog.Warn("sidecar: WriteMetaCompanionFor marshal failed",
			"activity_id", activityID, "error", err)
		return
	}
	if metaBytes == nil {
		return
	}

	logicalPath := MetaPath(userID, activityID, nil)
	if err := fs.PutCompanionAt(ctx, logicalPath, metaBytes); err != nil {
		slog.Warn("sidecar: WriteMetaCompanionFor PutCompanionAt failed",
			"activity_id", activityID, "path", logicalPath, "error", err)
	}
}

// attachValueDecisions fills meta.ValueDecisions from the activity's user
// decisions. The database read happens here, not in GenerateMetaFull, so the
// generator stays free of queries. A failed read leaves the field as it is.
func attachValueDecisions(ctx context.Context, db *database.DB, activityID string, meta *MetaFile) {
	if err := attachValueDecisionsErr(ctx, db, activityID, meta); err != nil {
		slog.Warn("sidecar: read value decisions failed", "activity_id", activityID, "error", err)
	}
}

func attachValueDecisionsErr(ctx context.Context, db *database.DB, activityID string, meta *MetaFile) error {
	if db == nil || db.Pool == nil || meta.ValueDecisions != nil {
		return nil
	}
	rows, err := db.ListUserValueDecisions(ctx, activityID)
	if err != nil {
		return fmt.Errorf("read value decisions: %w", err)
	}
	meta.ValueDecisions = MetaValueDecisionsFrom(rows)
	return nil
}

// MetaValueDecisionsFrom converts decision rows to their meta form; nil for
// no rows.
func MetaValueDecisionsFrom(rows []database.UserValueDecision) []MetaValueDecision {
	if len(rows) == 0 {
		return nil
	}
	out := make([]MetaValueDecision, 0, len(rows))
	for _, r := range rows {
		out = append(out, MetaValueDecision{Metric: r.Metric, Source: r.Source, SourceActivityID: r.SourceActivityID})
	}
	return out
}

// writeMetaToCompanion is the shared best-effort write path for
// WriteMetaCompanionFor.
func writeMetaToCompanion(
	ctx context.Context,
	fs shadowfs.ShadowFS,
	db *database.DB,
	userID, activityID, fileID string,
	meta *MetaFile,
) {
	if err := writeMetaToCompanionErr(ctx, fs, db, userID, activityID, fileID, meta); err != nil {
		slog.Warn("sidecar: write .meta companion failed",
			"activity_id", activityID, "file_id", fileID, "error", err)
	}
}

// writeMetaToCompanionErr enriches the GearName and ValueDecisions snapshots,
// marshals meta, and writes the .meta companion via PutCompanion.
func writeMetaToCompanionErr(
	ctx context.Context,
	fs shadowfs.ShadowFS,
	db *database.DB,
	userID, activityID, fileID string,
	meta *MetaFile,
) error {
	// GearName snapshot — informative for manual inspection; restore uses GearID.
	if meta.GearID != "" && db != nil && db.Pool != nil {
		var gearName string
		if err := db.Pool.QueryRow(ctx,
			`SELECT name FROM gear WHERE id = $1`, meta.GearID,
		).Scan(&gearName); err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("read gear name: %w", err)
			}
		} else {
			meta.GearName = gearName
		}
	}

	if err := attachValueDecisionsErr(ctx, db, activityID, meta); err != nil {
		return err
	}

	metaBytes, err := meta.Marshal()
	if err != nil {
		return fmt.Errorf("marshal .meta: %w", err)
	}
	if metaBytes == nil {
		return nil
	}
	if err := fs.PutCompanion(ctx, userID, fileID, ".meta", metaBytes); err != nil {
		return fmt.Errorf("put .meta companion: %w", err)
	}
	return nil
}
