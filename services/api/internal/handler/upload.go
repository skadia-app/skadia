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
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

func (h *Handler) Upload(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	idempKey, idempPresent, idempErr := parseIdempotencyKeyHeader(r)
	if idempErr != "" {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": idempErr})
		return
	}

	var maxUpload int64
	if h.Settings != nil {
		maxUpload, _ = strconv.ParseInt(h.Settings.Get("limits.max_upload_bytes").Value, 10, 64)
	}
	if maxUpload <= 0 {
		maxUpload = 52428800
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(min(maxUpload, 32<<20)); err != nil {
		if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); isTooLarge || strings.Contains(err.Error(), "http: request body too large") {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file exceeds maximum upload size", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "file too large or invalid multipart form", r.URL.Path)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing 'file' field", r.URL.Path)
		return
	}
	defer file.Close()

	fileBytes, err := io.ReadAll(file)
	if err != nil {
		if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); isTooLarge {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file exceeds maximum upload size", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read file", r.URL.Path)
		return
	}

	if idempPresent {
		reqHash := computeUploadRequestHash(header.Filename, fileBytes)
		h.executeWithIdempotency(w, r, userID, routeActivitiesUpload, idempKey, reqHash, func(w http.ResponseWriter, r *http.Request) {
			h.processUploadBytes(w, r, userID, header.Filename, fileBytes, maxUpload)
		})
		return
	}
	h.processUploadBytes(w, r, userID, header.Filename, fileBytes, maxUpload)
}

func (h *Handler) processUploadBytes(w http.ResponseWriter, r *http.Request, userID, filename string, fileBytes []byte, maxSize int64) {
	// Detect format + decompress .gz if needed
	decompressed, format, decompErr := detectFormatAndDecompress(fileBytes, filename, maxSize*10)
	if decompErr != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", fmt.Sprintf("unsupported or unreadable file: %s", decompErr), r.URL.Path)
		return
	}

	// Calculate SHA256 hash on decompressed bytes
	hash := sha256.Sum256(decompressed)
	hashStr := hex.EncodeToString(hash[:])

	// Resolve user's conflict strategy for duplicate handling
	var conflictStrategy importer.ConflictStrategy
	if importSettings, settErr := h.DB.GetImportSettings(r.Context(), userID); settErr == nil && importSettings != nil {
		conflictStrategy = importer.ConflictStrategy(importSettings.ConflictStrategy)
	}

	// Route monitoring FIT files (health data, no activity created)
	if format == "fit" {
		ftype := garmin.ReadFITFileType(decompressed)
		handled, routeErr := garmin.RouteFITByType(r.Context(), h.DB, h.ShadowFS, decompressed, userID, ftype)
		if routeErr != nil {
			sz := int64(len(decompressed))
			tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, garmin.ImportTypeForFITType(ftype))
			tracker.Processing(r.Context())
			tracker.SetFileHash(r.Context(), hashStr)
			tracker.Error(r.Context(), routeErr)
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Process Error",
				fmt.Sprintf("failed to process FIT type %d: %s", ftype, routeErr), r.URL.Path)
			return
		}
		if handled {
			sz := int64(len(decompressed))
			tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, garmin.ImportTypeForFITType(ftype))
			tracker.Processing(r.Context())
			tracker.SetFileHash(r.Context(), hashStr)
			tracker.Completed(r.Context(), "")
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":    "completed",
				"data_type": "non_activity",
				"fit_type":  ftype,
			})
			return
		}
		// handled==false → activity or unknown → continue to activity import below
	}

	// For FIT files try multi-session parsing to detect multisport activities.
	// GPX and TCX always produce a single activity.
	if format == "fit" {
		activities, parseErr := fitimport.ParseMultiSessionFIT(decompressed, filename)
		if parseErr != nil || len(activities) == 0 {
			// Fall back to single-session parse for error reporting
			singleData, singleErr := fitimport.ParseFIT(bytes.NewReader(decompressed), filename)
			if singleErr != nil {
				slog.Error("parse FIT failed", "error", singleErr)
				httputil.WriteError(w, http.StatusUnprocessableEntity, "Parse Error",
					fmt.Sprintf("failed to parse FIT file: %s", singleErr), r.URL.Path)
				return
			}
			activities = []*model.ActivityData{singleData}
		}

		if len(activities) > 1 {
			// Import log for multisport FIT activity
			msSz := int64(len(decompressed))
			msTracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &msSz, nil, model.ImportTypeActivity)
			msTracker.Processing(r.Context())
			msTracker.SetFileHash(r.Context(), hashStr)

			// Upload file to ShadowFS.
			var msFileID string
			rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
				UserID:      userID,
				FileType:    "activity",
				ContentType: "application/octet-stream",
				FileName:    filename,
				SizeBytes:   int64(len(decompressed)),
				FileHash:    hashStr,
				Tags:        shadowfs.ActivitySchemaTags(importer.MultisportActivitySchemaTagsInput(format, "upload", activities)),
			}, bytes.NewReader(decompressed))
			if putErr != nil {
				slog.Error("shadowfs upload for multisport failed", "error", putErr)
				msTracker.Error(r.Context(), fmt.Errorf("ShadowFS upload: %w", putErr))
				httputil.WriteError(w, http.StatusInternalServerError, "Upload Error", "failed to store file", r.URL.Path)
				return
			}
			msFileID = rec.ID

			msResult, msErr := h.ImportService.ProcessMultisport(
				r.Context(), userID, activities, decompressed, hashStr,
				msFileID, format, filename,
				importer.ImportMetadata{SourcePlatform: "webui", ConflictStrategy: conflictStrategy},
			)
			if msErr != nil {
				msTracker.Error(r.Context(), msErr)
				httputil.WriteError(w, http.StatusInternalServerError, "Import Error", msErr.Error(), r.URL.Path)
				return
			}

			msTracker.Completed(r.Context(), msResult.ParentID)

			// Return parent activity
			parentAct, _ := h.DB.GetActivity(r.Context(), msResult.ParentID)
			if parentAct != nil {
				httputil.WriteJSON(w, http.StatusCreated, parentAct)
			} else {
				httputil.WriteJSON(w, http.StatusCreated, map[string]string{"parent_id": msResult.ParentID})
			}

			return
		}

		// Single-session FIT — fall through with the parsed data
		data := activities[0]

		data.FileHash = hashStr
		if data.SportType == "unknown" {
			slog.Warn("sport type unknown", "filename", filename, "format", format)
		}

		// Time overlap check
		var warnings []string
		if !data.StartedAt.IsZero() && !data.EndedAt.IsZero() {
			if overlap, oErr := h.DB.CheckTimeOverlap(r.Context(), userID, data.StartedAt, data.EndedAt); oErr != nil {
				slog.Error("time overlap check failed", "error", oErr)
			} else if overlap != nil {
				warnings = append(warnings, "time_overlap:"+overlap.ID)
			}
		}

		// Import log for single-session FIT activity
		sz := int64(len(decompressed))
		tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, model.ImportTypeActivity)
		tracker.Processing(r.Context())
		tracker.SetFileHash(r.Context(), hashStr)

		fitResult, processErr := h.ImportService.ProcessActivity(r.Context(), userID, data, decompressed, importer.ImportMetadata{SourcePlatform: "webui", ConflictStrategy: conflictStrategy})
		if processErr != nil {
			slog.Error("process activity failed", "error", processErr)
			tracker.Error(r.Context(), processErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to process activity", r.URL.Path)
			return
		}

		if fitResult.Status == "skipped" {
			tracker.Skipped(r.Context(), "duplicate", &fitResult.ActivityID)
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":      "duplicate",
				"activity_id": fitResult.ActivityID,
			})
			return
		}
		if fitResult.Status != "created" && !fitResult.ShouldPostProcess() {
			tracker.Completed(r.Context(), fitResult.ActivityID)
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":      fitResult.Status,
				"activity_id": fitResult.ActivityID,
			})
			return
		}

		// For created/replaced: upload to ShadowFS.
		// Look up existing file_id before Put so we can archive it on replacement.
		var fitOldFileID string
		if fitResult.Status != "created" {
			_ = h.DB.Pool.QueryRow(r.Context(),
				`SELECT COALESCE(file_id, '') FROM activities WHERE id = $1`,
				fitResult.ActivityID,
			).Scan(&fitOldFileID)
		}

		var fitFileID string
		{
			rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
				UserID:      userID,
				FileType:    "activity",
				ContentType: "application/octet-stream",
				FileName:    filename,
				SizeBytes:   int64(len(decompressed)),
				FileHash:    hashStr,
				Tags: shadowfs.ActivitySchemaTags(shadowfs.ActivitySchemaTagsInput{
					Format:         format,
					Source:         "upload",
					StartedAt:      data.StartedAt,
					SportType:      data.SportType,
					SubType:        data.SubType,
					Title:          data.Title,
					DistanceM:      data.DistanceM,
					ElapsedTimeS:   data.ElapsedTimeS,
					ElevationGainM: data.ElevationGainM,
					IsElectric:     data.IsElectric,
					IsIndoor:       data.IsIndoor,
					IsVirtual:      data.IsVirtual,
				}),
			}, bytes.NewReader(decompressed))
			if putErr != nil {
				slog.Error("shadowfs upload failed", "error", putErr)
				tracker.Error(r.Context(), fmt.Errorf("ShadowFS upload: %w", putErr))
				httputil.WriteError(w, http.StatusInternalServerError, "Storage Error", "failed to store original file", r.URL.Path)
				return
			}
			fitFileID = rec.ID
			// Archive the old file now that the new one is stored.
			// T31 (Reconciliation) will enforce retention limits.
			if fitOldFileID != "" {
				if archErr := h.ShadowFS.Archive(r.Context(), userID, fitOldFileID, fitFileID); archErr != nil {
					slog.Warn("archive old activity file failed", "old_file_id", fitOldFileID, "new_file_id", fitFileID, "err", archErr)
				}
			}
		}

		fitActivity, _ := h.DB.GetActivity(r.Context(), fitResult.ActivityID)
		if fitActivity == nil {
			tracker.Error(r.Context(), fmt.Errorf("failed to fetch inserted activity"))
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to fetch inserted activity", r.URL.Path)
			return
		}

		h.postInsertActivity(r.Context(), userID, fitActivity, data, fitFileID, format, filename)

		tracker.Completed(r.Context(), fitResult.ActivityID)

		switch fitResult.Status {
		case "enriched", "replaced":
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":      fitResult.Status,
				"activity_id": fitResult.ActivityID,
			})
			return
		}

		// "created": physiological profile + full response
		if data.UserProfileImport != nil {
			if profErr := h.DB.SetUserProfileFieldsIfNull(r.Context(), userID, data.UserProfileImport); profErr != nil {
				slog.Warn("set user profile fields failed", "error", profErr)
			}
		}

		full, _ := h.DB.GetActivity(r.Context(), fitResult.ActivityID)
		if full == nil {
			full = fitActivity
		}
		httputil.WriteJSON(w, http.StatusCreated, model.UploadResponse{Activity: full, Warnings: warnings})
		h.MaybeTriggerFusionQueueCompute(r.Context(), userID)
		return
	}

	// GPX / TCX path
	var data *model.ActivityData
	var err error
	switch format {
	case "gpx":
		data, err = gpximport.ParseGPX(bytes.NewReader(decompressed), filename)
	case "tcx":
		data, err = tcximport.ParseTCX(bytes.NewReader(decompressed), filename)
	}
	if err != nil {
		slog.Error("parse failed", "format", format, "error", err)
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Parse Error",
			fmt.Sprintf("failed to parse %s file: %s", format, err), r.URL.Path)
		return
	}

	data.FileHash = hashStr

	// Warn if sport type could not be determined
	if data.SportType == "unknown" {
		slog.Warn("sport type unknown, manual classification required",
			"filename", filename, "format", format)
	}

	// Time overlap check
	var warnings []string
	if !data.StartedAt.IsZero() && !data.EndedAt.IsZero() {
		overlap, overlapErr := h.DB.CheckTimeOverlap(r.Context(), userID, data.StartedAt, data.EndedAt)
		if overlapErr != nil {
			slog.Error("time overlap check failed", "error", overlapErr)
		} else if overlap != nil {
			warnings = append(warnings, "time_overlap:"+overlap.ID)
			slog.Warn("activity time overlaps with existing",
				"existing_id", overlap.ID, "filename", filename)
		}
	}

	// Import log for GPX/TCX activity
	sz := int64(len(decompressed))
	tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, model.ImportTypeActivity)
	tracker.Processing(r.Context())
	tracker.SetFileHash(r.Context(), hashStr)

	gpxResult, processErr := h.ImportService.ProcessActivity(r.Context(), userID, data, decompressed, importer.ImportMetadata{SourcePlatform: "webui", ConflictStrategy: conflictStrategy})
	if processErr != nil {
		slog.Error("process activity failed", "error", processErr)
		tracker.Error(r.Context(), processErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to process activity", r.URL.Path)
		return
	}

	if gpxResult.Status == "skipped" {
		tracker.Skipped(r.Context(), "duplicate", &gpxResult.ActivityID)
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status":      "duplicate",
			"activity_id": gpxResult.ActivityID,
		})
		return
	}
	if gpxResult.Status != "created" && !gpxResult.ShouldPostProcess() {
		tracker.Completed(r.Context(), gpxResult.ActivityID)
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status":      gpxResult.Status,
			"activity_id": gpxResult.ActivityID,
		})
		return
	}

	// For created/replaced: upload to ShadowFS.
	// Look up existing file_id before Put so we can archive it on replacement.
	var gpxOldFileID string
	if gpxResult.Status != "created" {
		_ = h.DB.Pool.QueryRow(r.Context(),
			`SELECT COALESCE(file_id, '') FROM activities WHERE id = $1`,
			gpxResult.ActivityID,
		).Scan(&gpxOldFileID)
	}

	contentType := "application/xml"

	var gpxFileID string
	{
		rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "activity",
			ContentType: contentType,
			FileName:    filename,
			SizeBytes:   int64(len(decompressed)),
			FileHash:    hashStr,
			Tags: shadowfs.ActivitySchemaTags(shadowfs.ActivitySchemaTagsInput{
				Format:         format,
				Source:         "upload",
				StartedAt:      data.StartedAt,
				SportType:      data.SportType,
				SubType:        data.SubType,
				Title:          data.Title,
				DistanceM:      data.DistanceM,
				ElapsedTimeS:   data.ElapsedTimeS,
				ElevationGainM: data.ElevationGainM,
				IsElectric:     data.IsElectric,
				IsIndoor:       data.IsIndoor,
				IsVirtual:      data.IsVirtual,
			}),
		}, bytes.NewReader(decompressed))
		if putErr != nil {
			slog.Error("shadowfs upload failed", "error", putErr)
			tracker.Error(r.Context(), fmt.Errorf("ShadowFS upload: %w", putErr))
			httputil.WriteError(w, http.StatusInternalServerError, "Storage Error", "failed to store original file", r.URL.Path)
			return
		}
		gpxFileID = rec.ID
		// Archive the old file now that the new one is stored.
		// T31 (Reconciliation) will enforce retention limits.
		if gpxOldFileID != "" {
			if archErr := h.ShadowFS.Archive(r.Context(), userID, gpxOldFileID, gpxFileID); archErr != nil {
				slog.Warn("archive old activity file failed", "old_file_id", gpxOldFileID, "new_file_id", gpxFileID, "err", archErr)
			}
		}
	}

	gpxActivity, _ := h.DB.GetActivity(r.Context(), gpxResult.ActivityID)
	if gpxActivity == nil {
		tracker.Error(r.Context(), fmt.Errorf("failed to fetch inserted activity"))
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to fetch inserted activity", r.URL.Path)
		return
	}

	h.postInsertActivity(r.Context(), userID, gpxActivity, data, gpxFileID, format, filename)

	tracker.Completed(r.Context(), gpxResult.ActivityID)

	if gpxResult.Status == "enriched" || gpxResult.Status == "replaced" {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status":      gpxResult.Status,
			"activity_id": gpxResult.ActivityID,
		})
		return
	}

	// "created": re-fetch full activity for response
	full, err := h.DB.GetActivity(r.Context(), gpxResult.ActivityID)
	if err != nil || full == nil {
		full = gpxActivity
	}

	resp := model.UploadResponse{
		Activity: full,
		Warnings: warnings,
	}
	httputil.WriteJSON(w, http.StatusCreated, resp)
	h.MaybeTriggerFusionQueueCompute(r.Context(), userID)
}

// postInsertActivity runs all post-insert steps by delegating to the shared
// ImportService.PostProcess pipeline. This ensures that the upload handler and
// the cross-platform import pipeline use identical post-processing logic.
func (h *Handler) postInsertActivity(
	ctx context.Context,
	userID string,
	activity *model.Activity,
	data *model.ActivityData,
	fileID string,
	format string,
	filename string,
) {
	if err := h.ImportService.PostProcess(ctx, userID, activity.ID, data, fileID, format, filename); err != nil {
		slog.Error("post-process activity failed", "id", activity.ID, "error", err)
	}
}

func detectFormat(data []byte, filename string) string {
	return importutil.DetectFormat(data, filename)
}
