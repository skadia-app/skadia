package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// ErrAlreadyFused is returned when a FusionMerge attempt includes a source
// activity that is already a member of another merged activity. The preflight
// check inside each merge tx (after advisory-lock acquisition) rejects this
// case, which protects against concurrent merges of the same [A, B] set.
var ErrAlreadyFused = errors.New("one or more sources already belong to a fusion")

// fusionMergeResponse is the JSON body returned by FusionMerge on success.
// Warnings carries non-fatal issues (gear copy failed, title-source nil, etc.)
// that the frontend should surface to the user via toast. The field is omitted
// when empty so clients that only read "id" continue to work unchanged.
type fusionMergeResponse struct {
	ID       string   `json:"id"`
	Warnings []string `json:"warnings,omitempty"`
}

// deriveFusionMemberships builds the membership list from the merge request.
// "fuse"-literal (GPS stitching) expands to one row per source in allSources.
// Concrete source-ids produce exactly one row each.
// userID is the owner — same for merged + all sources (fusion across users is rejected upstream).
//
// Every source in allSources is guaranteed to appear in the output at least once.
// Sources that contribute no specific field receive a sentinel row with field_key="_".
// This ensures the AFTER INSERT trigger on activity_fusion_memberships fires for every
// source, which is required for recording_group_members cleanup (trigger 000313/000314).
func deriveFusionMemberships(mergedID, userID string, fieldMap map[string]string, allSources []string) []database.FusionMembership {
	out := make([]database.FusionMembership, 0, len(fieldMap)+len(allSources))
	covered := make(map[string]bool, len(allSources))
	for fieldKey, srcID := range fieldMap {
		if srcID == "fuse" {
			for _, s := range allSources {
				out = append(out, database.FusionMembership{
					MergedID: mergedID,
					SourceID: s,
					FieldKey: fieldKey,
					UserID:   userID,
				})
				covered[s] = true
			}
			continue
		}
		out = append(out, database.FusionMembership{
			MergedID: mergedID,
			SourceID: srcID,
			FieldKey: fieldKey,
			UserID:   userID,
		})
		covered[srcID] = true
	}
	for _, s := range allSources {
		if !covered[s] {
			out = append(out, database.FusionMembership{
				MergedID: mergedID,
				SourceID: s,
				FieldKey: "_",
				UserID:   userID,
			})
		}
	}
	return out
}

// postCommitFusionCleanup runs the shared post-commit steps for a newly merged
// activity: track/heatmap rebuild, FIT-level merge (if requested), sidecar
// .meta write, recording-group flag refresh, fusion candidate cache cleanup,
// best efforts, segment efforts, and re-enrichment.
//
// Per-activity steps run in bounded phases under AcquireActivityPostProcessLock
// for p.merged.ID so RevertFusion or DeleteActivity can preempt between phases
// without waiting for the entire enrichment pipeline. Cross-activity steps
// (recording-group refresh and source candidate cleanup) always run once
// outside p.merged.ID's lock, even when the merged activity was already deleted.
func (h *Handler) postCommitFusionCleanup(ctx context.Context, p fusionFinalizeParams) {
	cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	var crossOnce sync.Once
	runCrossActivityCleanup := func() {
		crossOnce.Do(func() {
			crossCtx, crossCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer crossCancel()
			if err := h.DB.RefreshRecordingGroupFlagChanges(crossCtx, p.groupFlagsBefore); err != nil {
				slog.Warn("fusion-merge: refresh group gear and heatmap failed", "merged_id", p.merged.ID, "error", err)
			}
			for _, id := range p.allSourceIDs {
				if err := h.DB.DeleteFusionCandidatesForActivity(crossCtx, id); err != nil {
					slog.Warn("fusion-merge: delete cached candidates failed", "id", id, "error", err)
				}
			}
		})
	}
	defer runCrossActivityCleanup()

	// Phase 1: track, heatmap, FIT-level merge, and .meta sidecar.
	proceed := func() bool {
		unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(cleanupCtx, p.merged.ID)
		if lockErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: acquire postprocess lock failed, skipping post-commit cleanup",
					"id", p.merged.ID, "error", lockErr)
			}
			return false
		}
		defer unlockPostProcess()

		freshMerged, freshErr := h.DB.GetActivity(cleanupCtx, p.merged.ID)
		if freshErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: reload merged activity failed, skipping post-commit cleanup",
					"id", p.merged.ID, "error", freshErr)
			}
			return false
		}
		if freshMerged == nil {
			slog.Debug("fusion-merge: post-commit cleanup skipped, merged activity already deleted",
				"id", p.merged.ID)
			return false
		}

		// Rebuild track + heatmap AFTER commit — only now can db.Pool see the new
		// merged activity and its streams. EnsureActivityTrack is used because
		// RebuildActivityTrack only UPDATEs an existing row (which doesn't exist yet).
		if freshMerged.HasGPS {
			if err := h.DB.EnsureActivityTrack(cleanupCtx, p.merged.ID); err != nil {
				if cleanupCtx.Err() == nil {
					slog.Warn("fusion-merge: ensure track failed", "error", err)
				}
			}
			if cleanupCtx.Err() != nil {
				return false
			}
			if !freshMerged.ExcludeFromHeatmap {
				if err := h.DB.RebuildHeatmapData(cleanupCtx, p.merged.ID); err != nil {
					if cleanupCtx.Err() == nil {
						slog.Warn("fusion-merge: rebuild heatmap failed", "error", err)
					}
				}
			}
			if cleanupCtx.Err() != nil {
				return false
			}
			h.DB.InvalidateTerraIncognitaCache(cleanupCtx, p.userID)
		}

		// FIT-level merge (non-DB, after commit, non-fatal).
		if p.fitLevel && p.fitLevelTargetID != "" {
			if err := h.fitLevelMerge(cleanupCtx, p.userID, p.fitLevelTargetID, p.merged.ID, p.fitLevelSourceIDs, p.fieldMap, p.activities, freshMerged); err != nil {
				slog.Error("fusion-merge: FIT-level merge failed", "target", p.merged.ID, "error", err)
			} else {
				slog.Info("fusion-merge: FIT-level merge completed", "target", p.merged.ID)
				if reloaded, reloadErr := h.DB.GetActivity(cleanupCtx, p.merged.ID); reloadErr == nil && reloaded != nil {
					freshMerged = reloaded
				} else {
					slog.Warn("fusion-merge: reload merged activity after fitLevelMerge failed, sidecar may use stale file_id",
						"id", p.merged.ID, "error", reloadErr)
				}
			}
		}

		h.writeFusionMeta(cleanupCtx, freshMerged)
		return true
	}()

	// Run cross-activity repairs promptly after Phase 1 (outside mergedID's lock)
	// before slower best-effort, segment, and enrichment steps.
	runCrossActivityCleanup()
	if !proceed || cleanupCtx.Err() != nil {
		return
	}

	// Phase 2a: best efforts and segment efforts under a fresh lock window.
	proceed = func() bool {
		unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(cleanupCtx, p.merged.ID)
		if lockErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: acquire postprocess lock for efforts failed", "id", p.merged.ID, "error", lockErr)
			}
			return false
		}
		defer unlockPostProcess()

		act, err := h.DB.GetActivity(cleanupCtx, p.merged.ID)
		if err != nil {
			slog.Warn("fusion-merge: reload merged activity for efforts failed", "id", p.merged.ID, "error", err)
			return false
		}
		if act == nil {
			return false
		}

		if h.BestEfforts != nil {
			info, err := h.DB.GetBestEffortActivityInfo(cleanupCtx, p.merged.ID)
			if err != nil {
				slog.Warn("fusion-merge: get best effort info failed", "id", p.merged.ID, "error", err)
			} else if info != nil {
				stream, _, err := h.DB.GetEffectiveStreamPoints(cleanupCtx, p.merged.ID)
				if err != nil {
					slog.Warn("fusion-merge: get stream points for best efforts failed", "id", p.merged.ID, "error", err)
				} else if _, err := h.BestEfforts.ComputeForActivity(cleanupCtx, *info, stream); err != nil {
					slog.Warn("fusion-merge: compute best efforts failed", "id", p.merged.ID, "error", err)
				}
			}
		}

		if err := h.RecomputeEffortsForActivity(cleanupCtx, p.merged.ID, p.userID); err != nil {
			slog.Warn("fusion-merge: segment effort recompute failed",
				"activity_id", p.merged.ID, "err", err)
		}
		return true
	}()
	if !proceed || cleanupCtx.Err() != nil {
		return
	}

	// Phase 2b: Stage-1 + geo + stream + track-analysis enrichment (non-fatal).
	// RunStage1 with skipGeo=false runs scalar enrichment, geo enrichment (for
	// GPS activities), stream enrichment, and track analysis.
	func() {
		unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(cleanupCtx, p.merged.ID)
		if lockErr != nil {
			if cleanupCtx.Err() == nil {
				slog.Warn("fusion-merge: acquire postprocess lock for re-enrich failed", "id", p.merged.ID, "error", lockErr)
			}
			return
		}
		defer unlockPostProcess()

		act, err := h.DB.GetActivity(cleanupCtx, p.merged.ID)
		if err != nil {
			slog.Warn("fusion-merge: re-enrich: reload merged activity failed", "id", p.merged.ID, "error", err)
			return
		}
		if act == nil {
			return
		}

		var gr routing.GraphReader
		if h.GraphManager != nil {
			gr = h.GraphManager.Reader()
		}
		data := &model.ActivityData{
			SportType:  act.SportType,
			SubType:    derefString(act.SubType),
			StartedAt:  act.StartedAt,
			IsElectric: act.IsElectric,
			IsVirtual:  act.IsVirtual,
			IsIndoor:   act.IsIndoor,
			HasGPS:     act.HasGPS,
		}
		if act.EndedAt != nil {
			data.EndedAt = *act.EndedAt
		}
		if act.ElapsedTimeS != nil {
			data.ElapsedTimeS = *act.ElapsedTimeS
		}
		if act.MovingTimeS != nil {
			data.MovingTimeS = *act.MovingTimeS
		}
		if act.DistanceM != nil {
			data.DistanceM = *act.DistanceM
		}
		if act.ElevationGainM != nil {
			data.ElevationGainM = *act.ElevationGainM
		}
		if act.ElevationLossM != nil {
			data.ElevationLossM = *act.ElevationLossM
		}
		if act.MinElevationM != nil {
			data.MinElevationM = *act.MinElevationM
		}
		if act.MaxElevationM != nil {
			data.MaxElevationM = *act.MaxElevationM
		}
		if act.AvgSpeedMS != nil {
			data.AvgSpeedMS = *act.AvgSpeedMS
		}
		if act.MaxSpeedMS != nil {
			data.MaxSpeedMS = *act.MaxSpeedMS
		}
		if act.AvgHeartRate != nil {
			data.AvgHeartRate = *act.AvgHeartRate
		}
		if act.MaxHeartRate != nil {
			data.MaxHeartRate = *act.MaxHeartRate
		}
		if act.AvgPowerW != nil {
			data.AvgPowerW = *act.AvgPowerW
		}
		if act.MaxPowerW != nil {
			data.MaxPowerW = *act.MaxPowerW
		}
		if act.NormalizedPowerW != nil {
			data.NormalizedPowerW = *act.NormalizedPowerW
		}
		if act.StartLat != nil {
			data.StartLat = *act.StartLat
		} else if act.LocationLat != nil {
			data.StartLat = *act.LocationLat
		}
		if act.StartLon != nil {
			data.StartLng = *act.StartLon
		} else if act.LocationLng != nil {
			data.StartLng = *act.LocationLng
		}
		if act.EndLat != nil {
			data.EndLat = *act.EndLat
		}
		if act.EndLon != nil {
			data.EndLng = *act.EndLon
		}
		if err := h.runFusionEnrichment(cleanupCtx, p.userID, p.merged.ID, data, gr); err != nil {
			slog.Warn("fusion-merge: enrichment and rules", "id", p.merged.ID, "error", err)
		}
	}()
}

// The post-commit owner holds the activity lock across weather and rules.
// Keep failed weather unavailable while allowing independent rules to run.
func (h *Handler) runFusionEnrichment(ctx context.Context, userID, id string, data *model.ActivityData, gr routing.GraphReader) error {
	// A failed weather marker must leave the activity pending for another attempt.
	tag, err := h.DB.Pool.Exec(ctx, `UPDATE activities SET enrichment_status='running',
		rule_unavailable_sources=ARRAY(SELECT DISTINCT k FROM
			unnest(rule_unavailable_sources || ARRAY['weather']) k ORDER BY k)
		WHERE user_id=$1 AND id=$2 AND enrichment_status='pending'`, userID, id)
	if err != nil {
		return fmt.Errorf("claim fusion enrichment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if err := enrichment.RunFusionStage1(ctx, h.DB, userID, id, data, gr, h.Stage1Deps); err != nil {
		return err
	}
	weatherErr := enrichment.RefreshImportWeather(ctx, h.DB, userID, id, data, h.Stage1Deps)
	if weatherErr == nil {
		if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, "weather"); err != nil {
			return err
		}
	}
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return errors.Join(weatherErr, err)
	}
	changed, applyErr := h.applyRulesAndReconcile(ctx, id, userID, allRules, automation.Enriched,
		automation.ApplyOptions{}, activitysync.ReconcileOptions{SyncBestEfforts: true, SkipSidecar: true})
	if changed {
		publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		fresh, err := h.DB.GetActivity(publish, id)
		if err != nil {
			return errors.Join(weatherErr, applyErr, err)
		}
		if fresh != nil && fresh.UserID == userID {
			h.writeFusionMeta(publish, fresh)
		}
	}
	return errors.Join(weatherErr, applyErr)
}

func (h *Handler) writeFusionMeta(cleanupCtx context.Context, freshMerged *model.Activity) {
	if h.ShadowFS == nil {
		return
	}
	// Write .meta companion for merged activity (ShadowFS).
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

// fitLevelMerge lädt die Original-FIT-Dateien (via ShadowFS oder S3-Fallback),
// führt sie auf Protokoll-Ebene zusammen und speichert die neue FIT-Datei zurück.
// targetID ist die originale Ziel-Aktivität (für Map-Lookup + FIT-Lesen).
// mergedID ist die neue zusammengefasste Aktivität (wo das Ergebnis gespeichert wird).
// Unterstützt aktuell nur einen Source (den ersten in der Liste).
func (h *Handler) fitLevelMerge(
	ctx context.Context,
	userID, targetID, mergedID string,
	sourceIDs []string,
	fieldMap map[string]string,
	activities map[string]*model.Activity,
	mergedForTags *model.Activity,
) error {
	if h.ShadowFS == nil {
		return fmt.Errorf("ShadowFS not configured")
	}
	if len(sourceIDs) == 0 {
		return fmt.Errorf("no sources for FIT-level merge")
	}

	target := activities[targetID]
	source := activities[sourceIDs[0]]

	// Beide Aktivitäten müssen FIT-Dateien mit gültigem Hash haben.
	if target.FileHash == nil || strings.HasSuffix(*target.FileHash, "-missing") {
		return fmt.Errorf("target activity %s has no original FIT file", targetID)
	}
	if source.FileHash == nil || strings.HasSuffix(*source.FileHash, "-missing") {
		return fmt.Errorf("source activity %s has no original FIT file", sourceIDs[0])
	}

	// Dateiformat prüfen — FIT-Level-Merge nur für FIT-Dateien möglich.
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

	// readFITData liest eine FIT-Datei via ShadowFS.
	readFITData := func(activityID, fileHash string) ([]byte, error) {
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

	targetData, err := readFITData(targetID, *target.FileHash)
	if err != nil {
		return fmt.Errorf("read target FIT: %w", err)
	}
	if len(targetData) > maxFITSize {
		return fmt.Errorf("target FIT file too large: %d bytes (max %d)", len(targetData), maxFITSize)
	}

	sourceData, err := readFITData(sourceIDs[0], *source.FileHash)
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

	// FIT-Dateien auf Protokoll-Ebene zusammenführen.
	result, err := fusion.MergeFITFiles(targetData, sourceData, fieldMap, sourceIDs[0])
	if err != nil {
		return fmt.Errorf("FIT-level merge failed: %w", err)
	}

	// Neuen Hash für die zusammengeführte Datei berechnen.
	hashBytes := sha256.Sum256(result.Data)
	newHash := hex.EncodeToString(hashBytes[:])

	// Zusammengeführte FIT-Datei via ShadowFS speichern.
	tagActivity := mergedForTags
	if tagActivity == nil {
		tagActivity = target
	}
	rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "activity",
		ContentType: "application/octet-stream",
		FileName:    fmt.Sprintf("%s.fit", newHash),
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

	// file_hash + file_id der zusammengefassten Aktivität aktualisieren.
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

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// FusionMergeRequest describes the body for POST /api/v1/fusion-merge (no target).
// All sources are equal — the unified timeline is built from ALL timestamps.
type FusionMergeRequest struct {
	Sources         []string              `json:"sources"`   // all equal, min 2, max 6
	FieldMap        map[string]string     `json:"field_map"` // "hr" → "uuid-B", "gps" → "fuse"
	GPSFusionConfig *GPSFusionConfig      `json:"gps_fusion_config,omitempty"`
	Sport           *FusionSportSelection `json:"sport,omitempty"`
	TitleSource     *string               `json:"title_source,omitempty"`
	TagsMerge       bool                  `json:"tags_merge"`
	TagsSource      *string               `json:"tags_source,omitempty"`
	GearSource      *string               `json:"gear_source,omitempty"`
	FitLevel        bool                  `json:"fit_level"`
	GroupID         *string               `json:"group_id,omitempty"` // if fusing from a recording group
}

type FusionSportSelection struct {
	SportType  string `json:"sport_type"`
	SubType    string `json:"sub_type,omitempty"`
	IsElectric *bool  `json:"is_electric,omitempty"`
	IsIndoor   *bool  `json:"is_indoor,omitempty"`
	IsVirtual  *bool  `json:"is_virtual,omitempty"`
}

// Merge and revert share a non-blocking, transaction-scoped lock. The
// caller reports contention as a conflict and holds the lock through commit.
func tryFusionLockTx(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	key := dbutil.AdvisoryLockKey("fusion:" + userID)
	var acquired bool
	err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, key).Scan(&acquired)
	return acquired, err
}

// FusionMerge implements the unified-timeline merge without a target activity.
// POST /api/v1/fusion-merge
// 409 split_in_progress while a split in one step of a source is pending or
// running.
func (h *Handler) FusionMerge(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	input, ok := h.prepareFusionMerge(w, r, userID)
	if !ok {
		return
	}
	req, activities, metadataSource := input.req, input.activities, input.metadataSource
	ctx := r.Context()

	tx, err := h.beginTx(ctx)
	if err != nil {
		slog.Error("fusion-merge: begin transaction failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to begin transaction", r.URL.Path)
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	lockAcquired, err := tryFusionLockTx(ctx, tx, userID)
	if err != nil {
		slog.Error("fusion-merge: advisory lock query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "fusion advisory lock: "+err.Error(), r.URL.Path)
		return
	}
	if !lockAcquired {
		slog.Warn("fusion-merge: advisory lock contention — another merge in progress for this user", "user_id", userID)
		httputil.WriteError(w, http.StatusConflict, "Conflict", "another fusion operation is already in progress for this user", r.URL.Path)
		return
	}

	if !input.checkSourcesTx(w, r, tx) {
		return
	}

	merged, err := createMergedActivity(ctx, tx, metadataSource)
	if err != nil {
		slog.Error("fusion-merge: create merged activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to create merged activity", r.URL.Path)
		return
	}

	earlyWarnings, err := applyFusionMetadataOverrides(ctx, tx, merged.ID, metadataSource.ID, req.FieldMap, activities)
	if err != nil {
		slog.Error("fusion-merge: metadata overrides failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to apply metadata overrides", r.URL.Path)
		return
	}
	if err := applyFusionSportSelection(ctx, tx, h.DB, merged.ID, req.Sport, req.GroupID); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	if err := h.mergeFusionStreamsTx(ctx, tx, input, merged.ID); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}

	fp := input.finalizeParams(merged)
	mergeWarnings, mergedTotals, err := h.applyFusionTxExtras(ctx, tx, fp)
	if err != nil {
		slog.Error("fusion-merge: applyFusionTxExtras failed, rolling back", "merged_id", merged.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "merge finalization failed: "+err.Error(), r.URL.Path)
		return
	}
	// Prepend any warnings from the metadata-override step (runs before applyFusionTxExtras).
	mergeWarnings = append(earlyWarnings, mergeWarnings...)

	// 8. In legacy mode, hide sources via parent_id — single atomic UPDATE.
	// Membership rows (step 9b) are the sole source-of-truth for fusion state.
	legacyMode := !req.hasGroup()
	if legacyMode {
		sourcesToHide := make([]string, 0, len(req.Sources))
		for _, id := range req.Sources {
			if id != merged.ID {
				sourcesToHide = append(sourcesToHide, id)
			}
		}
		if len(sourcesToHide) > 0 {
			if _, err := tx.Exec(ctx,
				`UPDATE activities SET parent_id = $1 WHERE id = ANY($2) AND user_id = $3`,
				merged.ID, sourcesToHide, userID,
			); err != nil {
				slog.Error("fusion-merge: hide sources failed", "error", err)
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "hide sources failed: "+err.Error(), r.URL.Path)
				return
			}
		}
	}

	// 9. Update started_at/ended_at from the unified timeline.
	if _, err := tx.Exec(ctx, `
		UPDATE activities SET
			started_at = COALESCE((SELECT MIN(time) FROM activity_streams WHERE activity_id = $1), started_at),
			ended_at   = COALESCE((SELECT MAX(time) FROM activity_streams WHERE activity_id = $1), ended_at)
		WHERE id = $1`, merged.ID); err != nil {
		slog.Warn("fusion-merge: update time bounds failed", "error", err)
	}

	// 9b. Insert into activity_fusion_memberships — the sole source-of-truth for fusion state
	// since Phase 3. parent_id (step 8) is a UI-visibility hint only; memberships own the data.
	//
	// Group-Mode: set the session flag BEFORE the INSERTs so that the
	// AFTER INSERT trigger fn_fusion_source_removes_group_member (000313/000314)
	// skips its DELETE from recording_group_members.  Without this gate, the
	// trigger would remove all source-activities from the group during the TX,
	// causing the deferred trg_group_members_sync to dissolve 2-member groups
	// at commit time — leaving the post-commit AddRecordingGroupMemberFused with
	// a FK violation (R3-2).
	if req.hasGroup() {
		if _, err := tx.Exec(ctx, `SET LOCAL skadia.skip_rgm_cleanup = 'true'`); err != nil {
			slog.Error("fusion-merge: set group-mode skip flag failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "set group-mode flag: "+err.Error(), r.URL.Path)
			return
		}
	}
	// Snapshot group flags before the memberships and the group primary change.
	// The deferred membership trigger settles them only at commit (group mode
	// demotes the old primary; ad-hoc mode removes sources from their groups and
	// may dissolve them), so the gear and heatmap refresh runs post-commit.
	var snapshotGroupIDs []string
	if req.hasGroup() {
		snapshotGroupIDs = []string{*req.GroupID}
	}
	groupFlagsBefore, err := database.SnapshotRecordingGroupFlags(ctx, tx, userID, snapshotGroupIDs, req.Sources)
	if err != nil {
		slog.Error("fusion-merge: snapshot group flags failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "snapshot group flags: "+err.Error(), r.URL.Path)
		return
	}
	fp.groupFlagsBefore = groupFlagsBefore
	// Ad-hoc mode: the membership trigger takes the sources out of their
	// recording groups, which changes the group candidates of every member
	// of those groups. Queue their re-check while the memberships still
	// show the groups.
	adHocRecheck := false
	if !req.hasGroup() {
		users, err := database.EnqueueGroupPeersValueRecheckTx(ctx, tx, req.Sources)
		if err != nil {
			slog.Error("fusion-merge: queue re-check of group members failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "queue group re-check: "+err.Error(), r.URL.Path)
			return
		}
		adHocRecheck = len(users) > 0
	}
	memberships := deriveFusionMemberships(merged.ID, userID, req.FieldMap, req.Sources)
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		slog.Error("fusion-merge: insert memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "insert memberships: "+err.Error(), r.URL.Path)
		return
	}

	// Group integration — must run inside the merge TX so that a DB failure
	// rolls back the entire merge rather than leaving a partially-committed
	// state (sources in group with skip-flag, merged activity absent, stale
	// primary_activity_id). R4-5.
	if req.hasGroup() {
		if err := h.DB.AddRecordingGroupMemberFusedTx(ctx, tx, *req.GroupID, merged.ID); err != nil {
			slog.Error("fusion-merge: add fused member to group (in tx) failed", "group", *req.GroupID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "add fused group member: "+err.Error(), r.URL.Path)
			return
		}
		// Merged activity als Primary der Gruppe setzen; der Trigger
		// trg_group_primary_sync setzt is_group_secondary für die anderen Members.
		if err := h.DB.SetRecordingGroupPrimaryTx(ctx, tx, *req.GroupID, merged.ID); err != nil {
			slog.Error("fusion-merge: set group primary (in tx) failed", "group", *req.GroupID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "set group primary: "+err.Error(), r.URL.Path)
			return
		}
	}

	// 10. Totals through the totals write path, with the GPS source's
	// distance decision carried over (fused GPS has no single source).
	gpsSourceID := req.FieldMap["gps"]
	if gpsSourceID == "fuse" {
		gpsSourceID = ""
	}
	totalsChange, err := h.applyFusionTotals(ctx, tx, merged.ID, gpsSourceID, mergedTotals)
	if err != nil {
		slog.Error("fusion-merge: apply totals failed", "merged_id", merged.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "apply totals failed", r.URL.Path)
		return
	}

	// Commit transaction.
	if err := tx.Commit(ctx); err != nil {
		slog.Error("fusion-merge: commit transaction failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to commit transaction", r.URL.Path)
		return
	}
	if err := h.DB.AfterTotalsChange(ctx, totalsChange); err != nil {
		slog.Warn("fusion-merge: refresh after totals change failed", "merged_id", merged.ID, "error", err)
	}
	// In group mode the merged activity joined the recording group and the
	// group's sport tuple was synced inside the transaction; the Tx group
	// helpers queued a re-check of the members there. In ad-hoc mode the
	// members of the sources' groups were queued. Start the job now.
	if req.hasGroup() || adHocRecheck {
		h.DB.StartQueuedRecompute(ctx, userID)
	}

	// Post-commit: FIT-level merge, sidecar write, candidate cache cleanup.
	// Runs in shutdown.Go so that a user cancel or client disconnect after commit
	// does not abort track-rebuild, heatmap, or sidecar writes mid-flight.
	// The cleanup function receives a background context managed by the shutdown
	// supervisor, independent of the request lifetime.
	cleanupFP := fp // copy to avoid fp escaping into request scope after return
	shutdown.Go("post-commit-fusion-cleanup:"+merged.ID, func(bgCtx context.Context) {
		h.postCommitFusionCleanup(bgCtx, cleanupFP)
	})

	slog.Info("fusion-merge: completed", "new_id", merged.ID, "sources", req.Sources)
	httputil.WriteJSON(w, http.StatusCreated, fusionMergeResponse{
		ID:       merged.ID,
		Warnings: mergeWarnings,
	})
}

// RevertFusion löscht eine Fusion-Ergebnis-Aktivität und stellt die Quellen wieder her.
// POST /api/v1/activities/{id}/revert-fusion
func (h *Handler) RevertFusion(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	ctx := r.Context()

	activity, err := h.DB.GetActivity(ctx, id)
	if err != nil || activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Pre-check OUTSIDE the advisory lock for fast-path rejection of non-fusion
	// activities. Running on db.Pool (READ COMMITTED) means this is *best-effort*:
	// a concurrent RevertFusion that just committed will be seen as either empty
	// (→ 400 "not a fusion") or non-empty (→ acquire lock → re-read empty → 409
	// Conflict). Both responses are correct; clients should treat 400/409 as
	// "this fusion is already being reverted or doesn't exist anymore".
	// The authoritative check is inside the advisory lock on the GetFusionMembershipsForMergedTx
	// call below (after pg_advisory_xact_lock).
	// user_id filter: defense-in-depth — a second call-site that omits the prior GetActivity
	// ownership check must not be able to observe another user's memberships.
	var preCheckCount int
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships
		 WHERE merged_id = $1 AND user_id = $2`,
		id, userID,
	).Scan(&preCheckCount); err != nil {
		slog.Error("revert-fusion: pre-check get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return
	}
	if preCheckCount == 0 {
		// No memberships outside the lock → definitively not a fusion result.
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity is not a fusion result", r.URL.Path)
		return
	}

	// Best-effort cancel any same-pod postCommitFusionCleanup before acquiring
	// the outer per-activity postprocess lock so we don't wait for remaining
	// enrichment phases. Acquiring activity_postprocess:<id> BEFORE flipTx
	// ensures no DB state is mutated if waiting is cancelled or times out,
	// prevents flipTx from racing with DeleteActivity or postCommitFusionCleanup,
	// and preserves the acyclic lock order activity_postprocess -> fusion:<user>
	// (non-blocking try-xact) -> activity_streams.
	shutdown.Cancel("post-commit-fusion-cleanup:" + id)
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if lockErr != nil {
		slog.Error("revert-fusion: acquire postprocess lock failed", "id", id, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock fusion result", r.URL.Path)
		return
	}
	defer unlockPostProcess()

	// ── Atomic state-flip: parent_id + memberships ────────────────────────────
	// Advisory lock MUST be acquired BEFORE re-reading memberships to eliminate the
	// race between concurrent RevertFusion calls for the same user:
	//   Without the lock-before-reread, two concurrent requests can both read non-empty
	//   memberships, both enter the flip, and the second hits a 500 on DeleteActivity
	//   (already deleted by the first). With the lock-before-reread, the second request
	//   reads empty memberships under the lock and returns 409 Conflict (idempotent).
	flipTx, err := h.beginTx(ctx)
	if err != nil {
		slog.Error("revert-fusion: begin tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to begin revert tx", r.URL.Path)
		return
	}
	defer flipTx.Rollback(ctx)

	// pg_try_advisory_xact_lock returns immediately: true = lock acquired, false = contention.
	// On contention we return 409 immediately instead of blocking the connection indefinitely.
	revertLockAcquired, err := tryFusionLockTx(ctx, flipTx, userID)
	if err != nil {
		slog.Error("revert-fusion: advisory lock query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lock failed", r.URL.Path)
		return
	}
	if !revertLockAcquired {
		slog.Warn("revert-fusion: advisory lock contention — another fusion operation in progress for this user", "user_id", userID)
		httputil.WriteError(w, http.StatusConflict, "Conflict", "another fusion operation is already in progress for this user", r.URL.Path)
		return
	}

	// Re-read memberships INSIDE the advisory lock.
	// If empty now but non-empty in the pre-check, a concurrent revert completed
	// while we were waiting for the lock — return 409 Conflict (idempotent).
	memberships, err := h.DB.GetFusionMembershipsForMergedTx(ctx, flipTx, id)
	if err != nil {
		slog.Error("revert-fusion: get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return
	}
	if len(memberships) == 0 {
		// Pre-check had memberships; under-lock they are gone — concurrent revert won.
		httputil.WriteError(w, http.StatusConflict, "Conflict", "activity already reverted by concurrent request", r.URL.Path)
		return
	}

	// Collect source IDs via zwei Wege:
	// 1. parent_id-Query (V1-Sources haben parent_id = id) — must run inside lock TX
	// 2. Memberships already read above (V2-Sources haben parent_id=NULL)
	seenIDs := make(map[string]struct{})
	var sourceIDs []string

	// Weg 1: parent_id (V1) — read inside the TX so we see consistent state
	v1Rows, qErr := flipTx.Query(ctx,
		`SELECT id FROM activities WHERE parent_id = $1 AND user_id = $2`, id, userID,
	)
	if qErr != nil {
		slog.Error("revert-fusion: query parent_id children failed", "merged_id", id, "error", qErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "query V1 sources failed", r.URL.Path)
		return
	}
	for v1Rows.Next() {
		var sid string
		if err := v1Rows.Scan(&sid); err == nil {
			if _, dup := seenIDs[sid]; !dup {
				seenIDs[sid] = struct{}{}
				sourceIDs = append(sourceIDs, sid)
			}
		}
	}
	v1Rows.Close()

	// Weg 2: Memberships (V2 — sources haben keine parent_id)
	for _, m := range memberships {
		if _, dup := seenIDs[m.SourceID]; !dup {
			seenIDs[m.SourceID] = struct{}{}
			sourceIDs = append(sourceIDs, m.SourceID)
		}
	}

	// (a) Only undo links to this fusion. A group-mode membership may
	// predate the leg guard and still have its original multisport parent.
	// NOT EXISTS guard: if a source is also referenced by another fusion (merged_id != id),
	// its parent_id is left unchanged — it remains hidden under that other merged activity.
	// The cross-fusion guard reads activity_fusion_memberships directly.
	if len(sourceIDs) > 0 {
		if _, err := flipTx.Exec(ctx,
			`UPDATE activities SET parent_id = NULL
			 WHERE id = ANY($1) AND user_id = $2 AND parent_id = $3::uuid
			   AND NOT EXISTS (
			       SELECT 1 FROM activity_fusion_memberships
			       WHERE source_id = activities.id AND merged_id != $3::uuid
			   )`,
			sourceIDs, userID, id,
		); err != nil {
			slog.Error("revert-fusion: reset V2 sources failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "reset V2 failed", r.URL.Path)
			return
		}
	}

	// (b) Reset parent_id on any source that still points at the merged activity.
	// Applies to both V1 (always set parent_id=merged on sources) and V2-legacy-mode
	// (the default V2 path without group context, which also sets parent_id).
	// For V2-group-mode (group_id in the request), parent_id was never set and this UPDATE is a no-op.
	// CASCADE on DELETE activities removes the fusion from recording_group_members; the DEFERRED
	// trigger recomputes is_group_secondary + primary_activity_id.
	if _, err := flipTx.Exec(ctx,
		`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore V1 sources failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "restore V1 failed", r.URL.Path)
		return
	}

	// (c) Restore photos to their original source activities so the subsequent
	// DeleteActivity(mergedID) does NOT CASCADE-delete them. Runs inside flipTx to
	// preserve atomicity — if the restore fails the entire revert rolls back, memberships
	// remain intact, and the user gets a 500 they can retry. Photos without
	// source_activity_id (uploaded directly to the merged activity, not reassigned during
	// fusion) have no origin to restore to and will be CASCADE-deleted when the merged
	// activity row is deleted post-commit.
	// user_id filter: defense-in-depth, mirrors the copyRelatedTablesUnion reassign.
	if _, err := flipTx.Exec(ctx,
		`UPDATE activity_photos
		 SET activity_id = source_activity_id,
		     source_activity_id = NULL
		 WHERE activity_id = $1
		   AND user_id = $2
		   AND source_activity_id IS NOT NULL`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore photos failed", "merged_id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error",
			"restore photos failed", r.URL.Path)
		return
	}

	// (d) Memberships DELETE runs before DeleteActivity so RevertFusion leaves the DB in a
	// consistent state for any observer (tests, operators) between the two steps.
	if err := database.DeleteFusionMembershipsForMerged(ctx, flipTx, id); err != nil {
		slog.Error("revert-fusion: delete memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "delete memberships failed", r.URL.Path)
		return
	}

	// Commit — parent_id flip + photo-restore + memberships-delete happen atomically.
	// Post-commit work (cleanupActivityFiles, DELETE streams, DeleteActivity,
	// candidate + cache invalidation, best-efforts recompute) runs outside the tx.
	// If the process crashes after this Commit but before DeleteActivity the merged
	// activity is orphaned — the Exit-Gate SQL (Task 8) detects this; recovery is manual.
	if err := flipTx.Commit(ctx); err != nil {
		slog.Error("revert-fusion: commit flip tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "commit failed", r.URL.Path)
		return
	}

	// Use a fresh bounded non-cancellable context after flipTx has committed so
	// a client disconnect cannot orphan the merged activity row, and lock wait
	// time never consumes the file/stream/row deletion budget.
	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer deleteCancel()

	// Clean up ShadowFS files before deleting the fusion result.
	h.cleanupActivityFiles(deleteCtx, userID, id)

	// Delete streams explicitly under the activity's stream lock before deleting
	// the activity row (reliable on compressed TimescaleDB chunks). Non-fatal:
	// activity deletion is still attempted on error.
	if err := h.DB.DeleteStreamsLocked(deleteCtx, id); err != nil {
		slog.Warn("revert-fusion: delete streams failed (continuing with activity delete)", "error", err)
	}

	// Delete the merged activity row; activities whose group decision uses
	// it as source are queued for a re-check in the same transaction. Treat
	// ErrActivityNotFound as idempotent success in case an out-of-band
	// deletion removed the row already.
	if err := h.DB.DeleteActivity(deleteCtx, userID, id); err != nil && !errors.Is(err, database.ErrActivityNotFound) {
		slog.Error("revert-fusion: delete result failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete fusion result", r.URL.Path)
		return
	}
	unlockPostProcess()

	// Remove cached fusion candidate entries and invalidate heatmap coverage
	// cache using a fresh short budget independent of deletion duration.
	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cacheCancel()
	if err := h.DB.DeleteFusionCandidatesForActivity(cacheCtx, id); err != nil {
		slog.Warn("revert-fusion: delete cached candidates failed", "id", id, "error", err)
	}
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)

	// Recompute best efforts for restored source activities sequentially in a
	// single background job to avoid competing for the same user lock.
	if h.BestEfforts != nil && len(sourceIDs) > 0 {
		restoreIDs := append([]string(nil), sourceIDs...)
		svc := h.BestEfforts
		shutdown.Go("best-efforts-fusion-restore:"+id, func(bgCtx context.Context) {
			jobCtx, jobCancel := context.WithTimeout(bgCtx, 2*time.Minute)
			defer jobCancel()
			for _, actID := range restoreIDs {
				if jobCtx.Err() != nil {
					return
				}
				func(targetID string) {
					unlockRestore, err := h.DB.AcquireActivityPostProcessLock(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: acquire postprocess lock for best efforts failed", "id", targetID, "error", err)
						return
					}
					defer unlockRestore()

					info, err := h.DB.GetBestEffortActivityInfo(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: get best effort info failed", "id", targetID, "error", err)
						return
					}
					if info == nil {
						return
					}
					stream, _, err := h.DB.GetEffectiveStreamPoints(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: get stream points failed", "id", targetID, "error", err)
						return
					}
					if _, err := svc.ComputeForActivity(jobCtx, *info, stream); err != nil {
						slog.Warn("revert-fusion: compute best efforts failed", "id", targetID, "error", err)
					}
				}(actID)
			}
		})
	}

	w.WriteHeader(http.StatusNoContent)
}
