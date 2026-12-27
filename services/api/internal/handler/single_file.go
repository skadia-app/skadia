package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

const defaultActivityUploadLimit = 50 << 20

type fileSource string

const (
	fileUpload    fileSource = "upload"
	fileURL       fileSource = "url"
	fileHotfolder fileSource = "hotfolder"
)

// The history, activity and original have distinct source vocabularies.
func (source fileSource) origins() (platform, storage string) {
	switch source {
	case fileUpload:
		return "webui", "upload"
	case fileURL:
		return "url", "url_import"
	default:
		return string(source), string(source)
	}
}

type singleFileResult struct {
	nonActivityFIT                       *garmin.FITResult
	id, status, hash                     string
	multisport, editsKept, resumeStorage bool
	accepted, recordingStored            bool
	overlapID                            string
	fallback                             *model.Activity
}

// Give each history write its own deadline. A canceled request or a slow
// previous write must not prevent the final status from being recorded.
type historyWriter func(func(context.Context))

func fileHistoryWriter(ctx context.Context) historyWriter {
	return func(write func(context.Context)) {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		write(writeCtx)
	}
}

func (h *Handler) startFileImport(write historyWriter, userID string, source fileSource, name string, size int64) *database.ImportTracker {
	var tracker *database.ImportTracker
	write(func(ctx context.Context) {
		tracker = h.DB.NewImportTracker(ctx, userID, string(source), name, &size, nil, model.ImportTypeActivity)
	})
	write(tracker.Processing)
	return tracker
}

func (source fileSource) logFailure(format string, fit *garmin.FITResult, failure *importError) {
	// The folder watcher logs the returned error itself.
	if failure == nil || source == fileHotfolder {
		return
	}
	detail := slog.String("format", importdiag.FileFormat(format))
	if fit != nil {
		detail = slog.Int("fit_type", int(fit.Type))
	}
	slog.Error("file import failed", "source", source, detail, "reason", importdiag.LogReason(failure.cause))
}

func (h *Handler) importSingleFile(ctx context.Context, userID string, source fileSource, name string, raw []byte, maxSize int64) (out singleFileResult, failure *importError) {
	filename := name
	packed := strings.HasSuffix(strings.ToLower(name), ".gz")
	if packed {
		filename = name[:len(name)-len(".gz")]
	}
	content, format, err := detectFormatAndDecompress(raw, filename, packed, maxSize)
	if err == nil && filename == "" {
		filename = "imported." + format
	}
	defer func() { source.logFailure(format, out.nonActivityFIT, failure) }()
	// HTTP size rejections have no history entry, even when only
	// decompression reveals that the input exceeds the limit.
	if source != fileHotfolder && errors.Is(err, importdiag.ErrFileTooLarge) {
		return singleFileResult{}, &importError{importErrBadFormat, err}
	}
	size := int64(len(raw))
	if err == nil && source != fileHotfolder {
		size = int64(len(content))
	}
	write := fileHistoryWriter(ctx)
	tracker := h.startFileImport(write, userID, source, filename, size)
	if err != nil {
		write(func(ctx context.Context) { tracker.Error(ctx, err) })
		return singleFileResult{}, &importError{importErrBadFormat, err}
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(content))
	write(func(ctx context.Context) { tracker.SetFileHash(ctx, hash) })
	if format == "fit" {
		fit, routeErr := h.routeFIT(ctx, userID, content)
		if fit.Handled {
			fit.RecordWith(tracker, routeErr, write)
			if routeErr != nil {
				return singleFileResult{nonActivityFIT: &fit}, &importError{importErrFIT, routeErr}
			}
			return singleFileResult{nonActivityFIT: &fit}, nil
		}
	}
	sessions, err := parseSingleFile(content, filename, format)
	if err != nil {
		write(func(ctx context.Context) { tracker.Error(ctx, err) })
		return singleFileResult{}, &importError{importErrParse, err}
	}
	result, err := h.finishFileActivities(ctx, userID, source, filename, format, hash, content, sessions)
	if err != nil {
		write(func(ctx context.Context) { tracker.Error(ctx, err) })
		return singleFileResult{}, activityImportError(len(sessions) > 1, err)
	}
	tracker.KeptEdits(result.editsKept)
	write(func(ctx context.Context) {
		if result.status == "skipped" {
			tracker.Skipped(ctx, "duplicate", &result.id)
		} else {
			tracker.Completed(ctx, result.id)
		}
	})
	result.hash = hash
	return result, nil
}

func parseSingleFile(content []byte, filename, format string) ([]*model.ActivityData, error) {
	var data *model.ActivityData
	var err error
	switch format {
	case "fit":
		return fitimport.ParseMultiSessionFIT(content, filename)
	case "gpx":
		data, err = gpximport.ParseGPX(bytes.NewReader(content), filename)
	case "tcx":
		data, err = tcximport.ParseTCX(bytes.NewReader(content), filename)
	default:
		return nil, errors.New("unsupported format")
	}
	if err != nil {
		return nil, err
	}
	return []*model.ActivityData{data}, nil
}

func (h *Handler) finishFileActivities(ctx context.Context, userID string, source fileSource, name, format, hash string, content []byte, sessions []*model.ActivityData) (singleFileResult, error) {
	platform, storage := source.origins()
	meta := importer.ImportMetadata{SourcePlatform: platform}
	if settings, err := h.DB.GetImportSettings(ctx, userID); err == nil && settings != nil {
		meta.ConflictStrategy = importer.ConflictStrategy(settings.ConflictStrategy)
	}
	if len(sessions) > 1 {
		tags := importer.MultisportActivitySchemaTagsInput(format, storage, sessions)
		meta.SaveOriginal = importer.RecordingStore(h.ShadowFS, userID, name, hash, content, tags)
		m, err := h.ImportService.ProcessMultisport(ctx, userID, sessions, content, hash, format, name, meta)
		if err != nil {
			return singleFileResult{}, err
		}
		return singleFileResult{
			id: m.ParentID, status: m.Status, editsKept: m.EditsKept, multisport: true,
			accepted: acceptedRecording(m.Status, m.RecordingReplaced, m.Completed), recordingStored: m.RecordingStored,
		}, nil
	}
	data := sessions[0]
	if data.SportType == "unknown" {
		slog.Warn("sport type unknown", "format", importdiag.FileFormat(format))
	}
	var overlap string
	if source != fileHotfolder {
		overlap = h.uploadOverlapID(ctx, userID, data)
	}
	if source == fileURL {
		meta.PrepareFirstImport = func(ctx context.Context, _ string) error {
			h.importProfile(ctx, userID, format, data, "import_url: set user profile fields failed")
			return nil
		}
	}
	tags := importer.ActivitySchemaTagsInputFromData(format, storage, data)
	meta.SaveOriginal = importer.RecordingStore(h.ShadowFS, userID, name, hash, content, tags)
	a, err := h.ImportService.FinishActivity(ctx, userID, data, content, format, name, meta)
	if err != nil {
		return singleFileResult{}, err
	}
	if source == fileUpload && a.Status == "created" {
		h.importProfile(ctx, userID, format, data, "set user profile fields failed")
	}
	return singleFileResult{
		id: a.ActivityID, status: a.Status, editsKept: a.EditsKept, resumeStorage: a.ResumeStorage,
		accepted: acceptedRecording(a.Status, a.RecordingReplaced, a.Completed), recordingStored: a.RecordingStored,
		overlapID: overlap,
		fallback:  &model.Activity{ID: a.ActivityID, UserID: userID, SportType: data.SportType, StartedAt: data.StartedAt},
	}, nil
}

// An automatic upgrade may report "enriched". An explicit replacement may
// accept the same recording without changing its hash.
func acceptedRecording(status string, replaced, completed bool) bool {
	return status == "created" || status == "replaced" || replaced || completed
}

func (h *Handler) importedActivity(ctx context.Context, userID string, result singleFileResult) *model.Activity {
	full, err := h.DB.GetActivity(ctx, result.id)
	if err != nil || full == nil || full.UserID != userID {
		slog.Warn("failed to fetch imported activity", "reason", importdiag.LogReason(err))
		return result.fallback
	}
	return full
}

func (h *Handler) importProfile(ctx context.Context, userID, format string, data *model.ActivityData, warning string) {
	if format == "fit" && data.UserProfileImport != nil {
		if err := h.DB.SetUserProfileFieldsIfNull(ctx, userID, data.UserProfileImport); err != nil {
			slog.Warn(warning, "reason", importdiag.LogReason(err))
		}
	}
}

func (h *Handler) uploadOverlapID(ctx context.Context, userID string, data *model.ActivityData) string {
	if data.StartedAt.IsZero() || data.EndedAt.IsZero() {
		return ""
	}
	overlap, err := h.DB.CheckTimeOverlap(ctx, userID, data.StartedAt, data.EndedAt)
	if err != nil {
		slog.Error("time overlap check failed", "reason", importdiag.LogReason(err))
		return ""
	}
	if overlap == nil {
		return ""
	}
	slog.Warn("activity time overlaps with existing", "existing_id", overlap.ID)
	return overlap.ID
}

// routeFIT stores the content of a FIT file that is not an activity.
func (h *Handler) routeFIT(ctx context.Context, userID string, data []byte) (garmin.FITResult, error) {
	result, err := garmin.RouteFITByType(ctx, h.DB, h.ShadowFS, data, userID, garmin.ReadFITFileType(data))
	if err == nil && result.ImportType == model.ImportTypeSegment {
		h.startSegmentRecalculationRuns("segment-import")
	}
	return result, err
}

type importErrKind int

const (
	importErrGeneral importErrKind = iota
	importErrBadFormat
	importErrParse
	importErrStorage
	importErrFIT
	importErrMultisportStorage
	importErrProcessing
)

type importError struct {
	kind  importErrKind
	cause error
}

func (e *importError) Error() string { return importdiag.SafeErrorReason(e.cause) }

func activityImportError(multi bool, err error) *importError {
	if storage := importer.OriginalStorageError(err); storage != nil {
		if multi {
			return &importError{importErrMultisportStorage, storage}
		}
		return &importError{importErrStorage, storage}
	}
	if multi || importer.PendingProcessing(err) {
		return &importError{importErrProcessing, err}
	}
	return &importError{importErrGeneral, err}
}

func (source fileSource) writeImportFileError(w http.ResponseWriter, r *http.Request, err *importError) {
	status, title := http.StatusInternalServerError, "Internal Error"
	switch err.kind {
	case importErrFIT:
		if source == fileUpload {
			status, title = http.StatusUnprocessableEntity, "Process Error"
		}
		if errors.Is(err.cause, shadowfs.ErrQuotaExceeded) {
			writeMediaUploadProblem(w, r, err.cause)
			return
		}
	case importErrBadFormat:
		status, title = http.StatusBadRequest, "Bad Request"
	case importErrParse:
		status, title = http.StatusUnprocessableEntity, "Parse Error"
	case importErrStorage, importErrMultisportStorage:
		title = "Storage Error"
		if source == fileUpload && err.kind == importErrMultisportStorage {
			title = "Upload Error"
		}
	case importErrProcessing:
		if source == fileUpload {
			title = "Import Error"
		}
	}
	httputil.WriteError(w, status, title, err.Error(), "")
}
