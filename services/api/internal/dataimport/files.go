package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// userFileRecord is the JSON shape of each entry in data/user_files.json.
type userFileRecord struct {
	ID             string  `json:"id"`
	UserID         string  `json:"user_id"`
	StorageBackend string  `json:"storage_backend"`
	StoragePath    string  `json:"storage_path"`
	FileType       string  `json:"file_type"`
	ContentType    string  `json:"content_type"`
	FileName       string  `json:"file_name"`
	SizeBytes      int64   `json:"size_bytes"`
	FileHash       *string `json:"file_hash"`
	ParentType     *string `json:"parent_type"`
	ParentID       *string `json:"parent_id"`
	HasSidecar     bool    `json:"has_sidecar"`
	Status         string  `json:"status"`
	ReplacedBy     *string `json:"replaced_by"`
}

type shadowFSPutStreamer interface {
	PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error)
}

// loadUserFilesIndex reads data/user_files.json from source and returns an
// ID-keyed map of all records.
func loadUserFilesIndex(source Source) (map[string]userFileRecord, error) {
	if err := validateAttachmentMetadata(source); err != nil {
		return nil, err
	}
	rc, err := source.OpenDataStream("data/user_files.json")
	if err != nil {
		// Missing file index is not fatal — export may simply have no files.
		return make(map[string]userFileRecord), nil
	}
	defer rc.Close()

	dec := json.NewDecoder(rc)
	token, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("dataimport: decode user_files.json: %w", err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return nil, fmt.Errorf("dataimport: user_files.json is not a JSON array")
	}
	index := make(map[string]userFileRecord)
	seenIDs := make(map[string]bool)
	for dec.More() {
		var rec userFileRecord
		if err := dec.Decode(&rec); err != nil {
			return nil, fmt.Errorf("dataimport: decode user_files.json row: %w", err)
		}
		identity := rec.ID
		if id, err := uuid.Parse(rec.ID); err == nil {
			identity = id.String()
		}
		if seenIDs[identity] {
			return nil, fmt.Errorf("dataimport: duplicate user_files identity")
		}
		seenIDs[identity] = true
		index[rec.ID] = rec
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("dataimport: decode user_files.json end: %w", err)
	}
	return index, nil
}

func quotaRelevantUserFileBytes(source Source) (int64, error) {
	fileIndex, err := loadUserFilesIndex(source)
	if err != nil {
		return 0, err
	}

	var total int64
	for _, rec := range fileIndex {
		if rec.Status != "active" {
			continue
		}
		if rec.FileType == "thumb" || rec.FileType == "preview" {
			continue
		}
		if rec.SizeBytes > 0 {
			total += rec.SizeBytes
		}
	}
	return total, nil
}

type exportedActivityFileTags struct {
	FileID             *string   `json:"file_id"`
	OriginalFileFormat string    `json:"original_file_format"`
	Source             string    `json:"source"`
	SportType          string    `json:"sport_type"`
	SubType            string    `json:"sub_type"`
	StartedAt          time.Time `json:"started_at"`
	Title              string    `json:"title"`
	TitleAuto          string    `json:"title_auto"`
	StartCity          string    `json:"start_city"`
	StartCountry       string    `json:"start_country"`
	DistanceM          float64   `json:"distance_m"`
	ElapsedTimeS       int       `json:"elapsed_time_s"`
	ElevationGainM     float64   `json:"elevation_gain_m"`
	IsElectric         bool      `json:"is_electric"`
	IsIndoor           bool      `json:"is_indoor"`
	IsVirtual          bool      `json:"is_virtual"`
	IsCommute          bool      `json:"is_commute"`
}

func loadActivityFileTagIndex(source Source) (map[string]shadowfs.ActivitySchemaTagsInput, []string, error) {
	rc, err := source.OpenDataStream("data/activities.json")
	if err != nil {
		return map[string]shadowfs.ActivitySchemaTagsInput{}, nil, nil
	}
	defer rc.Close()

	dec := json.NewDecoder(rc)
	token, err := dec.Token()
	if err != nil {
		return map[string]shadowfs.ActivitySchemaTagsInput{}, []string{
			fmt.Sprintf("activity file tag index skipped: decode activities.json: %v", err),
		}, nil
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return map[string]shadowfs.ActivitySchemaTagsInput{}, []string{
			"activity file tag index skipped: data/activities.json is not a JSON array",
		}, nil
	}

	index := make(map[string]shadowfs.ActivitySchemaTagsInput)
	var warnings []string
	rowNumber := 0
	for dec.More() {
		rowNumber++
		var row exportedActivityFileTags
		if err := dec.Decode(&row); err != nil {
			warnings = append(warnings, fmt.Sprintf("activity file tag index skipped remaining rows after row %d: %v", rowNumber, err))
			return index, warnings, nil
		}
		if row.FileID == nil {
			continue
		}
		fileID := strings.TrimSpace(*row.FileID)
		if fileID == "" {
			warnings = append(warnings, fmt.Sprintf("activity file tag index row %d has blank file_id and was skipped", rowNumber))
			continue
		}
		if _, exists := index[fileID]; exists {
			warnings = append(warnings, fmt.Sprintf("activity file tag index row %d has duplicate file_id %q and was skipped", rowNumber, fileID))
			continue
		}
		index[fileID] = shadowfs.ActivitySchemaTagsInput{
			Format:         row.OriginalFileFormat,
			Source:         row.Source,
			StartedAt:      row.StartedAt,
			SportType:      row.SportType,
			SubType:        row.SubType,
			Title:          firstNonBlankActivityFileText(row.Title, row.TitleAuto),
			TitleAuto:      row.TitleAuto,
			City:           row.StartCity,
			Country:        row.StartCountry,
			DistanceM:      row.DistanceM,
			ElapsedTimeS:   row.ElapsedTimeS,
			ElevationGainM: row.ElevationGainM,
			IsElectric:     row.IsElectric,
			IsIndoor:       row.IsIndoor,
			IsVirtual:      row.IsVirtual,
			IsCommute:      row.IsCommute,
		}
	}
	if _, err := dec.Token(); err != nil {
		warnings = append(warnings, fmt.Sprintf("activity file tag index ended with malformed JSON: %v", err))
	}
	return index, warnings, nil
}

func firstNonBlankActivityFileText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// importFileByID imports a single file from the export into ShadowFS and
// updates the IDMap with the new ShadowFS-assigned file ID.
func (e *Engine) importFileByID(
	ctx context.Context,
	resolver *attachmentResolver,
	idMap *IDMap,
	userID, oldFileID string,
	fileIndex map[string]userFileRecord,
	activityTags map[string]shadowfs.ActivitySchemaTagsInput,
	result *ImportResult,
) error {
	rec, ok := fileIndex[oldFileID]
	if !ok {
		slog.WarnContext(ctx, "dataimport: file not found in index, skipping",
			"old_file_id", oldFileID)
		return nil
	}

	fileRC, filePath, err := resolver.Open(rec)
	if errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "dataimport: file blob not found in source, skipping",
			"old_file_id", oldFileID,
			"file_type", rec.FileType,
			"file_name", rec.FileName)
		if result != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("Phase 0 file %s (%s): file blob not found in source", oldFileID, rec.FileName))
		}
		return nil
	}

	if err != nil {
		return fmt.Errorf("dataimport: open file %q: %w", filePath, err)
	}
	defer fileRC.Close()

	fileHash := ""
	if rec.FileHash != nil {
		fileHash = *rec.FileHash
	}

	// Finding 11: remap ParentID via IDMap only if parent is already imported.
	var parentType *string
	var parentID *string
	if rec.ParentType != nil && rec.ParentID != nil {
		parentType = rec.ParentType
		if newID, ok := idMap.GetIfExists(*rec.ParentID); ok {
			parentID = &newID
		}
	}

	entry := shadowfs.FileEntry{
		UserID:         userID,
		FileType:       rec.FileType,
		ContentType:    rec.ContentType,
		FileName:       rec.FileName,
		SizeBytes:      rec.SizeBytes,
		FileHash:       fileHash,
		ParentType:     parentType,
		ParentID:       parentID,
		DistinctUpload: true,
	}
	if isActivityFileRecord(rec) {
		if input, ok := activityTags[oldFileID]; ok {
			if input.Format == "" {
				input.Format = inferFileFormat(rec.FileName)
			}
			entry.Tags = shadowfs.ActivitySchemaTags(input)
		} else if format := inferFileFormat(rec.FileName); format != "" {
			entry.Tags = map[string]string{"format": format}
		}
	}

	var fileRecord shadowfs.FileRecord
	if streamingFS, ok := e.ShadowFS.(shadowFSPutStreamer); ok {
		fileRecord, err = streamingFS.PutStream(ctx, entry, fileRC)
	} else {
		fileRecord, err = e.ShadowFS.Put(ctx, entry, fileRC)
	}
	if err != nil {
		return fmt.Errorf("dataimport: ShadowFS restore for old_file_id=%q: %w", oldFileID, err)
	}

	// CRITICAL: map old export ID → new ShadowFS-assigned ID.
	idMap.Set(oldFileID, fileRecord.ID)
	result.importedFileIDs = append(result.importedFileIDs, fileRecord.ID)

	result.FilesImported++
	result.BytesImported += rec.SizeBytes

	// Finding 13: set status='archived' after Put (which creates with status='active').
	if rec.Status == "archived" {
		if _, err := e.DB.Exec(ctx, "UPDATE user_files SET status = 'archived' WHERE id = $1", fileRecord.ID); err != nil {
			return fmt.Errorf("dataimport: set archived status for file %q: %w", fileRecord.ID, err)
		}
	}

	if rec.HasSidecar {
		// Finding 14: use the actual resolved filePath for the companion, not a reconstructed path.
		metaPath := filePath + ".meta"
		if err := e.importCompanionFrom(ctx, func(name string) (io.ReadCloser, error) { return resolver.openCompanion(rec, name) }, userID, fileRecord.ID, metaPath); err != nil {
			return fmt.Errorf("dataimport: importCompanion for file %q: %w", fileRecord.ID, err)
		}
	}

	return nil
}

// importCompanion imports the .meta sidecar companion for a file.
// A missing companion file is treated as non-fatal (returns nil).
func (e *Engine) importCompanion(
	ctx context.Context,
	source Source,
	userID, newFileID, metaPath string,
) error {
	err := e.importCompanionFrom(ctx, source.OpenFile, userID, newFileID, metaPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (e *Engine) importCompanionFrom(ctx context.Context, open func(string) (io.ReadCloser, error), userID, newFileID, metaPath string) error {
	rc, err := open(metaPath)
	if err != nil {
		return fmt.Errorf("dataimport: companion unavailable: %w", err)
	}
	defer rc.Close()

	data, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("dataimport: read companion %q: %w", metaPath, err)
	}

	if err := e.ShadowFS.PutCompanion(ctx, userID, newFileID, ".meta", data); err != nil {
		return fmt.Errorf("dataimport: PutCompanion for file %q: %w", newFileID, err)
	}

	return nil
}

func isActivityFileRecord(rec userFileRecord) bool {
	if rec.FileType == "activity" {
		return true
	}
	if rec.FileType == "original" || rec.FileType == "" {
		return inferFileFormat(rec.FileName) != ""
	}
	return false
}

func inferFileFormat(fileName string) string {
	fileName = strings.TrimSpace(fileName)
	idx := strings.LastIndex(fileName, ".")
	if idx < 0 || idx == len(fileName)-1 {
		return ""
	}
	switch format := strings.ToLower(fileName[idx+1:]); format {
	case "fit", "gpx", "tcx":
		return format
	default:
		return ""
	}
}

// importAllFiles imports ALL user files from the export into ShadowFS (Phase 0).
// Edit-sidecars (file_type="edit") are skipped — they require ParentID=activity_id
// which is not yet available. Use importEditSidecars after activities are imported.
// Returns the fileIndex for use by importEditSidecars in Phase 6.
func (e *Engine) importAllFiles(
	ctx context.Context,
	source Source,
	idMap *IDMap,
	userID string,
	result *ImportResult,
	onProgress func(ProgressEvent),
	activityTags map[string]shadowfs.ActivitySchemaTagsInput,
) (map[string]userFileRecord, error) {
	fileIndex, err := loadUserFilesIndex(source)
	if err != nil {
		return nil, err
	}

	resolver, err := newAttachmentResolver(source, fileIndex)
	if err != nil {
		return nil, err
	}
	defer resolver.Close()

	total := 0
	for _, rec := range fileIndex {
		if rec.FileType != "edit" {
			total++
		}
	}
	imported := 0

	for oldFileID, rec := range fileIndex {
		// Skip edit-sidecars — they need ParentID=activity_id (Phase 6).
		if rec.FileType == "edit" {
			continue
		}

		if err := e.importFileByID(ctx, resolver, idMap, userID, oldFileID, fileIndex, activityTags, result); err != nil {
			if errors.Is(err, shadowfs.ErrQuotaExceeded) {
				return fileIndex, fmt.Errorf("phase 0 file %s (%s): %w", oldFileID, rec.FileName, err)
			}
			result.warnFailure(fmt.Sprintf("Phase 0 file %s (%s)", oldFileID, rec.FileName), err)
			continue // Non-fatal: skip this file, continue with others.
		}

		imported++
		if onProgress != nil && imported%100 == 0 {
			onProgress(ProgressEvent{
				Phase:         0,
				PhaseName:     "files",
				Message:       fmt.Sprintf("Importing files... %d/%d", imported, total),
				FilesImported: result.FilesImported,
				BytesImported: result.BytesImported,
			})
		}
	}

	if err := restoreFileReplacements(ctx, e.DB, userID, fileIndex, idMap); err != nil {
		return fileIndex, fmt.Errorf("restore file replacement links: %w", err)
	}

	return fileIndex, nil
}

// restoreFileReplacements restores user_files.replaced_by pointers for
// activity original files once Phase 0 files have been assigned new IDs.
func restoreFileReplacements(ctx context.Context, pool *pgxpool.Pool, userID string, fileIndex map[string]userFileRecord, idMap *IDMap) error {
	type replacementLink struct {
		fileID     string
		replacedBy string
	}
	var links []replacementLink
	for oldFileID, rec := range fileIndex {
		if rec.FileType != "activity" || rec.ReplacedBy == nil || *rec.ReplacedBy == "" {
			continue
		}
		targetRec, ok := fileIndex[*rec.ReplacedBy]
		if !ok || targetRec.FileType != "activity" {
			continue
		}
		newFileID, ok1 := idMap.GetIfExists(oldFileID)
		newReplacedBy, ok2 := idMap.GetIfExists(*rec.ReplacedBy)
		if !ok1 || !ok2 || newFileID == newReplacedBy {
			continue
		}
		links = append(links, replacementLink{fileID: newFileID, replacedBy: newReplacedBy})
	}
	if len(links) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := setImportUserRLS(ctx, tx, userID); err != nil {
			return err
		}
		for _, link := range links {
			if _, err := tx.Exec(ctx, `
				UPDATE user_files f
				SET replaced_by = $3, updated_at = NOW()
				WHERE f.user_id = $1 AND f.id = $2 AND f.file_type = 'activity'
				  AND EXISTS (
					SELECT 1 FROM user_files target
					WHERE target.user_id = $1 AND target.id = $3 AND target.file_type = 'activity'
				  )`,
				userID, link.fileID, link.replacedBy); err != nil {
				return err
			}
		}
		return nil
	})
}

// restoreActivityOriginalOwners records the owning activity of original files
// once activities and deferred parent_id links are present.
func (e *Engine) restoreActivityOriginalOwners(ctx context.Context, userID string, fileIndex map[string]userFileRecord, idMap *IDMap) error {
	if len(fileIndex) == 0 {
		return nil
	}
	type exportedOwner struct {
		fileID     string
		activityID string
	}
	var owners []exportedOwner
	for oldFileID, rec := range fileIndex {
		if rec.FileType != "activity" || rec.ParentType == nil || *rec.ParentType != "activity" || rec.ParentID == nil || *rec.ParentID == "" {
			continue
		}
		newFileID, ok1 := idMap.GetIfExists(oldFileID)
		newActID, ok2 := idMap.GetIfExists(*rec.ParentID)
		if !ok1 || !ok2 {
			continue
		}
		owners = append(owners, exportedOwner{fileID: newFileID, activityID: newActID})
	}
	unownedF := database.ActivityOriginalUnownedSQL("f")
	return pgx.BeginFunc(ctx, e.DB, func(tx pgx.Tx) error {
		if err := setImportUserRLS(ctx, tx, userID); err != nil {
			return err
		}
		for _, o := range owners {
			if _, err := tx.Exec(ctx, `
				UPDATE user_files f
				SET parent_type = 'activity', parent_id = $3, updated_at = NOW()
				WHERE f.user_id = $1 AND f.id = $2 AND f.file_type = 'activity'
				  AND EXISTS (SELECT 1 FROM activities a WHERE a.id = $3 AND a.user_id = $1)
				  AND `+unownedF,
				userID, o.fileID, o.activityID); err != nil {
				return fmt.Errorf("restore exported activity original owner: %w", err)
			}
		}
		return database.BackfillActivityOriginalOwnersTx(ctx, tx, userID)
	})
}

// importEditSidecars imports edit-sidecar files (file_type="edit") that were
// skipped in Phase 0. Called in Phase 6 after activities exist in the IDMap.
// fileIndex is the same map returned by importAllFiles.
func (e *Engine) importEditSidecars(
	ctx context.Context,
	source Source,
	idMap *IDMap,
	userID string,
	fileIndex map[string]userFileRecord,
	result *ImportResult,
) error {
	resolver, err := newAttachmentResolver(source, fileIndex)
	if err != nil {
		return err
	}
	defer resolver.Close()
	for oldFileID, rec := range fileIndex {
		if rec.FileType != "edit" {
			continue
		}
		// Skip if already imported (shouldn't happen but be safe).
		if _, exists := idMap.GetIfExists(oldFileID); exists {
			continue
		}
		// importFileByID handles ParentID remapping via idMap.GetIfExists — no
		// pre-remap needed here. The activity is in IDMap after Phase 5, so
		// importFileByID will find actOldID → actNewID correctly.
		if err := e.importFileByID(ctx, resolver, idMap, userID, oldFileID, fileIndex, nil, result); err != nil {
			result.warnFailure("Edit sidecar "+oldFileID, err)
		}
	}
	if err := linkEditSidecars(ctx, e.DB, userID); err != nil {
		return fmt.Errorf("link edits to their activities: %w", err)
	}
	return nil
}

// linkEditSidecars lets the activities refer to their edit files. Their rows are
// stored first, because the files need the new activity IDs. The owner recorded
// with the file decides, not the exported reference: that is empty in exports of
// accounts restored without it, and a merged activity can name the file of its
// source. Edits that the user has saved in the meantime stay.
func linkEditSidecars(ctx context.Context, pool *pgxpool.Pool, userID string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := setImportUserRLS(ctx, tx, userID); err != nil {
			return err
		}
		// Match the editor's lock order. Take the activity before protecting
		// its file against deletion, even when restoring several activities.
		_, err := tx.Exec(ctx, `
			WITH owners AS MATERIALIZED (
			    SELECT a.id, f.id AS file_id FROM activities a
			    JOIN user_files f ON f.parent_id = a.id AND f.user_id = a.user_id
			    WHERE a.user_id = $1 AND a.sidecar_file_id IS NULL
			      AND f.file_type = 'edit' AND f.parent_type = 'activity'
			    ORDER BY a.id FOR UPDATE OF a
			), edits AS (
			    SELECT f.id, f.parent_id FROM owners o
			    JOIN user_files f ON f.id = o.file_id AND f.parent_id = o.id
			    WHERE f.user_id = $1 AND f.file_type = 'edit' AND f.parent_type = 'activity'
			    FOR KEY SHARE OF f
			)
			UPDATE activities a SET sidecar_file_id = edits.id FROM edits
			WHERE a.id = edits.parent_id AND a.user_id = $1 AND a.sidecar_file_id IS NULL`, userID)
		return err
	})
}
