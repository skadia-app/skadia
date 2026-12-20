package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

// UploadFromFile imports a single activity file from disk on behalf of userID.
// This is used by the hotfolder watcher.
func (h *Handler) UploadFromFile(ctx context.Context, userID, filePath string) error {
	// Another process may have changed the account since this watcher started.
	// Check before touching the file or creating an import record.
	eligible, err := h.DB.HotfolderEligible(ctx, userID)
	if err != nil {
		return fmt.Errorf("check hotfolder eligibility: %w", err)
	}
	mode, err := h.Settings.HotfolderMode(ctx)
	if err != nil {
		return fmt.Errorf("check hotfolder mode: %w", err)
	}
	if !eligible || mode == "disabled" {
		return fmt.Errorf("hotfolder inactive")
	}
	filename := filepath.Base(filePath)

	// 1. File size check via os.Stat before reading
	info, err := os.Lstat(filePath)
	if err != nil {
		return fmt.Errorf("stat file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hotfolder input must be a regular file")
	}
	fileSize := info.Size()

	// 2. Insert import_log entry (status=pending) + transition to processing
	tracker := h.DB.NewImportTracker(ctx, userID, "hotfolder", filename, &fileSize, nil, model.ImportTypeActivity)
	tracker.Processing(ctx)

	if fileSize == 0 {
		tracker.Error(ctx, io.ErrUnexpectedEOF)
		return io.ErrUnexpectedEOF
	}
	maxSize, _ := strconv.ParseInt(h.Settings.Get("limits.max_upload_bytes").Value, 10, 64)
	if maxSize <= 0 {
		maxSize = 52428800 // default 50 MB
	}
	if fileSize > maxSize {
		tracker.Error(ctx, importdiag.ErrFileTooLarge)
		return importdiag.ErrFileTooLarge
	}

	// 3. Read file
	f, err := os.Open(filePath)
	if err != nil {
		tracker.Error(ctx, err)
		return err
	}
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		f.Close()
		if err == nil {
			err = fmt.Errorf("file access failed")
		}
		tracker.Error(ctx, err)
		return err
	}
	fileBytes, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	f.Close()
	if int64(len(fileBytes)) > maxSize {
		err = importdiag.ErrFileTooLarge
	}
	if err != nil {
		tracker.Error(ctx, fmt.Errorf("read file: %w", err))
		return fmt.Errorf("read file: %w", err)
	}

	// 4. Detect format + decompress .gz if needed
	decompressed, format, err := detectFormatAndDecompress(fileBytes, filename, maxSize*10)
	if err != nil {
		tracker.Error(ctx, err)
		return err
	}

	// 5. SHA256 hash (of decompressed bytes)
	hashArr := sha256.Sum256(decompressed)
	hashStr := hex.EncodeToString(hashArr[:])
	tracker.SetFileHash(ctx, hashStr)

	// 6. FIT file type routing — non-activity FITs go to health tables, not activity import
	if format == "fit" {
		ftype := garmin.ReadFITFileType(decompressed)
		handled, routeErr := garmin.RouteFITByType(ctx, h.DB, h.ShadowFS, decompressed, userID, ftype)
		if routeErr != nil {
			tracker.Error(ctx, routeErr)
			return routeErr
		}
		if handled {
			tracker.SetImportType(ctx, garmin.ImportTypeForFITType(ftype))
			tracker.Completed(ctx, "")
			meta, _ := json.Marshal(map[string]any{
				"fit_file_type": ftype,
				"data_type":     "non_activity",
			})
			tracker.SetMetadata(ctx, meta)
			if removeErr := removeImportedInput(filePath, info, fileBytes); removeErr != nil {
				slog.Warn("hotfolder: failed to delete FIT after import", "reason", importdiag.LogReason(removeErr))
			}
			slog.Info("hotfolder: non-activity FIT processed")
			return nil
		}
		// handled==false → continue to activity import
	}

	// 7. Prepare activity file metadata. Single-session files are stored only
	// after duplicate detection so skipped duplicates do not create ShadowFS files.
	contentType := "application/octet-stream"
	if format == "gpx" || format == "tcx" {
		contentType = "application/xml"
	}

	// 8. Get user's conflict strategy
	var conflictStrategy importer.ConflictStrategy
	if importSettings, settErr := h.DB.GetImportSettings(ctx, userID); settErr == nil && importSettings != nil {
		conflictStrategy = importer.ConflictStrategy(importSettings.ConflictStrategy)
	}

	// 9. For FIT files: try multi-session parsing
	var data *model.ActivityData
	if format == "fit" {
		sessions, multiErr := fitimport.ParseMultiSessionFIT(decompressed, filename)
		if multiErr != nil {
			tracker.Error(ctx, multiErr)
			return fmt.Errorf("parse fit: %w", multiErr)
		}
		if len(sessions) == 1 {
			data = sessions[0]
		}
		if len(sessions) >= 2 {
			rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID:      userID,
				FileType:    "activity",
				ContentType: contentType,
				FileName:    filename,
				SizeBytes:   int64(len(decompressed)),
				FileHash:    hashStr,
				Tags:        shadowfs.ActivitySchemaTags(importer.MultisportActivitySchemaTagsInput(format, "hotfolder", sessions)),
			}, bytes.NewReader(decompressed))
			if putErr != nil {
				importErr := fmt.Errorf("ShadowFS upload: %w", putErr)
				tracker.Error(ctx, importErr)
				return importErr
			}

			msResult, msErr := h.ImportService.ProcessMultisport(
				ctx, userID, sessions, decompressed, hashStr,
				rec.ID, format, filename,
				importer.ImportMetadata{
					SourcePlatform:   "hotfolder",
					ConflictStrategy: conflictStrategy,
				},
			)
			if msErr != nil {
				importErr := fmt.Errorf("process multisport: %w", msErr)
				tracker.Error(ctx, importErr)
				return importErr
			}
			if msResult.Status == "skipped" {
				tracker.Skipped(ctx, "duplicate", &msResult.ParentID)
				return nil
			}
			slog.Info("hotfolder: multisport activity processed",
				"parent_id", msResult.ParentID,
				"children", len(msResult.Children),
			)
			tracker.Completed(ctx, msResult.ParentID)
			// Delete source file
			if removeErr := removeImportedInput(filePath, info, fileBytes); removeErr != nil {
				slog.Warn("hotfolder: failed to delete source file after multisport import", "reason", importdiag.LogReason(removeErr))
			} else {
				slog.Info("hotfolder: source file deleted after multisport import")
			}
			return nil
		}
	}

	// 10. Single-session parsing

	switch format {
	case "gpx":
		data, err = gpximport.ParseGPX(bytes.NewReader(decompressed), filename)
	case "tcx":
		data, err = tcximport.ParseTCX(bytes.NewReader(decompressed), filename)
	}
	if err != nil {
		importErr := fmt.Errorf("parse %s: %w", format, err)
		tracker.Error(ctx, importErr)
		return importErr
	}

	data.FileHash = hashStr

	// 11. Run duplicate detection + DB insert via ImportService
	result, err := h.ImportService.ProcessActivity(ctx, userID, data, decompressed, importer.ImportMetadata{
		SourcePlatform:   "hotfolder",
		ConflictStrategy: conflictStrategy,
	})
	if err != nil {
		importErr := fmt.Errorf("process activity: %w", err)
		tracker.Error(ctx, importErr)
		slog.Error("hotfolder: ProcessActivity failed", "reason", importdiag.LogReason(err))
		return importErr
	}

	slog.Info("hotfolder: activity processed", "id", result.ActivityID, "format", importdiag.FileFormat(format))

	// 12. Store and PostProcess only when child data must be written.
	if result.Status == "created" || result.ShouldPostProcess() {
		rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "activity",
			ContentType: contentType,
			FileName:    filename,
			SizeBytes:   int64(len(decompressed)),
			FileHash:    hashStr,
			Tags: shadowfs.ActivitySchemaTags(shadowfs.ActivitySchemaTagsInput{
				Format:         format,
				Source:         "hotfolder",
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
			importErr := fmt.Errorf("ShadowFS upload: %w", putErr)
			tracker.Error(ctx, importErr)
			return importErr
		}
		if err := h.ImportService.PostProcess(ctx, userID, result.ActivityID, data, rec.ID, format, filename, result.Origin()); err != nil {
			tracker.Error(ctx, err)
			return fmt.Errorf("post-process activity: %w", err)
		}
		// Delete source file after successful import
		if removeErr := removeImportedInput(filePath, info, fileBytes); removeErr != nil {
			slog.Warn("hotfolder: failed to delete source file after import", "reason", importdiag.LogReason(removeErr))
		} else {
			slog.Info("hotfolder: source file deleted after import")
		}
		tracker.Completed(ctx, result.ActivityID)
	} else if result.Status == "enriched" || result.Status == "replaced" {
		if removeErr := removeImportedInput(filePath, info, fileBytes); removeErr != nil {
			slog.Warn("hotfolder: failed to delete source file after duplicate enrichment", "reason", importdiag.LogReason(removeErr))
		} else {
			slog.Info("hotfolder: source file deleted after duplicate enrichment")
		}
		tracker.Completed(ctx, result.ActivityID)
	} else if result.Status == "skipped" {
		// Duplicate — keep file in place so user notices
		var existingID *string
		if result.ActivityID != "" {
			existingID = &result.ActivityID
		}
		tracker.Skipped(ctx, "duplicate", existingID)
	}

	return nil
}

// Remove only the exact file that was read. A producer can publish a new
// recording under the same name while storage or enrichment is running.
// Move the directory entry out of the way before comparing it so a second
// rename cannot redirect the final unlink to a different file.
func removeImportedInput(path string, original os.FileInfo, content []byte) error {
	dir, err := os.MkdirTemp(filepath.Dir(path), ".imported-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	held := filepath.Join(dir, filepath.Base(path))
	if err := os.Rename(path, held); err != nil {
		return err
	}
	info, err := os.Lstat(held)
	if err == nil && os.SameFile(info, original) && info.Size() == int64(len(content)) && info.ModTime().Equal(original.ModTime()) {
		var current []byte
		current, err = os.ReadFile(held)
		if err == nil && bytes.Equal(current, content) {
			return os.Remove(held)
		}
	}
	// Linking a changed file back creates a fresh watcher event and never
	// overwrites a third file. Retain the held copy if the name is busy.
	if linkErr := os.Link(held, path); linkErr != nil {
		return fmt.Errorf("changed input retained at %s: %w", held, linkErr)
	}
	if removeErr := os.Remove(held); removeErr != nil {
		return removeErr
	}
	return err
}
