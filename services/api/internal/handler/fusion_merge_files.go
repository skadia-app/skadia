package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func (h *Handler) writeFusionMeta(cleanupCtx context.Context, freshMerged *model.Activity) {
	if h.ShadowFS == nil {
		return
	}
	memberships, _ := h.DB.GetFusionMembershipsForMerged(cleanupCtx, freshMerged.ID)
	sourceIDs := make([]string, len(memberships))
	for i, m := range memberships {
		sourceIDs[i] = m.SourceID
	}
	var titles map[string]string
	if len(sourceIDs) > 0 {
		var titlesErr error
		titles, titlesErr = h.DB.GetActivityTitles(cleanupCtx, sourceIDs)
		if titlesErr != nil {
			slog.Warn("post-commit: batch titles failed — sidecar will omit titles",
				"action", "sidecar_titles_partial",
				"merged_id", freshMerged.ID,
				"error", titlesErr)
			titles = map[string]string{}
		}
	} else {
		titles = map[string]string{}
	}
	snapshots := make([]sidecar.FusionMemberSnapshot, len(memberships))
	for i, m := range memberships {
		snapshots[i] = sidecar.FusionMemberSnapshot{
			SourceID:    m.SourceID,
			SourceTitle: titles[m.SourceID],
			FieldKey:    m.FieldKey,
		}
	}
	editData, _ := h.DB.GetLatestEditData(cleanupCtx, freshMerged.ID, "fusion_merge")
	meta := sidecar.GenerateMetaFusion(freshMerged.ID, freshMerged, snapshots, editData)
	sidecar.WriteMetaCompanionFor(cleanupCtx, h.ShadowFS, h.DB, freshMerged.UserID, freshMerged.ID, freshMerged.FileID, meta)
}

// Merge the original FIT files of the first two recordings and attach
// the result to the newly merged activity.
func (h *Handler) fitLevelMerge(ctx context.Context, p fusionFinalizeParams, mergedForTags *model.Activity) error {
	if h.ShadowFS == nil {
		return fmt.Errorf("ShadowFS not configured")
	}
	if len(p.allSourceIDs) < 2 {
		return fmt.Errorf("no sources for FIT-level merge")
	}
	userID, mergedID := p.userID, p.merged.ID
	targetID, sourceIDs := p.allSourceIDs[0], p.allSourceIDs[1:]
	target := p.activities[targetID]
	source := p.activities[sourceIDs[0]]

	if target.FileHash == nil || strings.HasSuffix(*target.FileHash, "-missing") {
		return fmt.Errorf("target activity %s has no original FIT file", targetID)
	}
	if source.FileHash == nil || strings.HasSuffix(*source.FileHash, "-missing") {
		return fmt.Errorf("source activity %s has no original FIT file", sourceIDs[0])
	}

	targetExt := "fit"
	if target.OriginalFileFormat != nil {
		targetExt = *target.OriginalFileFormat
	}
	sourceExt := "fit"
	if source.OriginalFileFormat != nil {
		sourceExt = *source.OriginalFileFormat
	}
	if targetExt != "fit" || sourceExt != "fit" {
		return fmt.Errorf("FIT-level merge requires both files to be FIT format (target=%s, source=%s)", targetExt, sourceExt)
	}

	if len(sourceIDs) > 1 {
		slog.Warn("fusion-merge: FIT-level merge only supports 1 source, ignoring extra sources",
			"used", sourceIDs[0], "ignored", sourceIDs[1:])
	}

	const maxFITSize = 50 * 1024 * 1024 // 50 MB

	readFITData := func(activityID string) ([]byte, error) {
		var fileID string
		_ = h.DB.Pool.QueryRow(ctx,
			`SELECT COALESCE(file_id::text, '') FROM activities WHERE id = $1 AND user_id = $2`,
			activityID, userID,
		).Scan(&fileID)
		if fileID == "" {
			return nil, fmt.Errorf("no file_id for activity %s", activityID)
		}
		rc, getErr := h.ShadowFS.Get(ctx, userID, fileID)
		if getErr != nil {
			return nil, fmt.Errorf("ShadowFS.Get for activity %s (file_id=%s): %w", activityID, fileID, getErr)
		}
		defer rc.Close()
		d, readErr := io.ReadAll(rc)
		if readErr != nil {
			return nil, fmt.Errorf("read ShadowFS entry %s: %w", fileID, readErr)
		}
		return d, nil
	}

	targetData, err := readFITData(targetID)
	if err != nil {
		return fmt.Errorf("read target FIT: %w", err)
	}
	if len(targetData) > maxFITSize {
		return fmt.Errorf("target FIT file too large: %d bytes (max %d)", len(targetData), maxFITSize)
	}

	sourceData, err := readFITData(sourceIDs[0])
	if err != nil {
		return fmt.Errorf("read source FIT: %w", err)
	}
	if len(sourceData) > maxFITSize {
		return fmt.Errorf("source FIT file too large: %d bytes (max %d)", len(sourceData), maxFITSize)
	}

	slog.Info("fusion-merge: FIT-level merge starting",
		"target", targetID, "target_bytes", len(targetData),
		"source", sourceIDs[0], "source_bytes", len(sourceData),
	)

	result, err := fusion.MergeFITFiles(targetData, sourceData, p.fieldMap, sourceIDs[0])
	if err != nil {
		return fmt.Errorf("FIT-level merge failed: %w", err)
	}

	hashBytes := sha256.Sum256(result.Data)
	newHash := hex.EncodeToString(hashBytes[:])

	tagActivity := mergedForTags
	if tagActivity == nil {
		tagActivity = target
	}
	rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "activity",
		ContentType: "application/octet-stream",
		FileName:    newHash + ".fit",
		SizeBytes:   int64(len(result.Data)),
		FileHash:    newHash,
		Tags:        shadowfs.ActivitySchemaTags(fusionActivitySchemaTagsInput("fit", "fusion_merge", tagActivity)),
	}, bytes.NewReader(result.Data))
	if putErr != nil {
		return fmt.Errorf("ShadowFS.Put merged FIT: %w", putErr)
	}
	mergedFileID := rec.ID
	slog.Info("fusion-merge: FIT-level merge saved via ShadowFS",
		"target", targetID, "records", result.RecordCount, "file_id", mergedFileID)

	if _, execErr := h.DB.Pool.Exec(ctx,
		`UPDATE activities SET file_hash = $2, file_id = $3, has_edits = true WHERE id = $1`,
		mergedID, newHash, mergedFileID,
	); execErr != nil {
		return fmt.Errorf("update file_hash/file_id: %w", execErr)
	}

	return nil
}

func fusionActivitySchemaTagsInput(format, source string, activity *model.Activity) shadowfs.ActivitySchemaTagsInput {
	input := shadowfs.ActivitySchemaTagsInput{
		Format: format,
		Source: source,
	}
	if activity == nil {
		return input
	}
	input.StartedAt = activity.StartedAt
	input.SportType = activity.SportType
	if activity.SubType != nil {
		input.SubType = *activity.SubType
	}
	input.IsElectric = activity.IsElectric
	input.IsIndoor = activity.IsIndoor
	input.IsVirtual = activity.IsVirtual
	input.IsCommute = activity.IsCommute
	if activity.Title != nil {
		input.Title = *activity.Title
	}
	if activity.StartCity != nil {
		input.City = *activity.StartCity
	}
	if activity.StartCountry != nil {
		input.Country = *activity.StartCountry
	}
	if activity.ElapsedTimeS != nil {
		input.ElapsedTimeS = *activity.ElapsedTimeS
	}
	if activity.DistanceM != nil {
		input.DistanceM = *activity.DistanceM
	}
	if activity.ElevationGainM != nil {
		input.ElevationGainM = *activity.ElevationGainM
	}
	return input
}
