package database

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ImportTracker wraps a single import_log entry and provides a clean API
// for state transitions. All methods are safe to call with a nil tracker
// (when InsertImportLog failed at creation).
type ImportTracker struct {
	db    *DB
	logID string
	start time.Time
	// skipReason makes the outcome skipped for this reason, see KeptEdits and
	// SharedRecording.
	skipReason string
}

// NewImportTracker inserts a new import_log entry (status=pending) and returns
// a tracker for it. importType should be one of the model.ImportType* constants.
// Unknown values are accepted but logged as a warning (no DB CHECK constraint).
// batchID may be nil for single-file imports (hotfolder, HTTP upload).
// The tracker is always non-nil; if the DB insert fails, subsequent calls are no-ops.
func (db *DB) NewImportTracker(ctx context.Context, userID, platform, filename string, fileSize *int64, batchID *string, importType string) *ImportTracker {
	if importType != "" && !model.IsValidImportType(importType) {
		slog.Warn("import_log: unknown import_type")
	}
	// Empty-string guard — otherwise "" lands in the column instead of NULL.
	var importTypePtr *string
	if importType != "" {
		v := importType
		importTypePtr = &v
	}
	entry := model.ImportLogEntry{
		UserID:         userID,
		SourcePlatform: platform,
		Filename:       filename,
		FileSizeBytes:  fileSize,
		Status:         "pending",
		BatchID:        batchID,
		ImportType:     importTypePtr,
	}
	logID, err := db.InsertImportLog(ctx, entry)
	if err != nil {
		slog.Warn("import_log: failed to create tracker", "reason", importdiag.LogReason(err))
		logID = ""
	}
	return &ImportTracker{db: db, logID: logID, start: time.Now()}
}

// SetImportType updates the import_type for this tracker entry.
// Use when the type isn't known at tracker creation time.
// An empty importType writes NULL (same coercion as NewImportTracker).
func (t *ImportTracker) SetImportType(ctx context.Context, importType string) {
	if t.logID == "" {
		return
	}
	if importType != "" && !model.IsValidImportType(importType) {
		slog.Warn("import_log: unknown import_type in SetImportType", "id", t.logID)
	}
	var importTypePtr *string
	if importType != "" {
		v := importType
		importTypePtr = &v
	}
	if _, err := t.db.Pool.Exec(ctx,
		`UPDATE import_log SET import_type = $2 WHERE id = $1`,
		t.logID, importTypePtr,
	); err != nil {
		slog.Warn("import_log: failed to set import_type", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}

// SetStartedAt notes when the recording began. It tells the entries of imports
// apart that failed or whose activity was deleted.
func (t *ImportTracker) SetStartedAt(ctx context.Context, at time.Time) {
	if t.logID == "" || at.IsZero() {
		return
	}
	if _, err := t.db.Pool.Exec(ctx, `
		UPDATE import_log SET metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object('started_at', $2::text)
		WHERE id = $1`, t.logID, historyTime(at),
	); err != nil {
		slog.Warn("import_log: failed to set the start", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}

// importOutcomeTimeout limits how long writing the outcome of an import takes.
const importOutcomeTimeout = 30 * time.Second

// outcomeContext lets an entry get its outcome although the request or job has
// been canceled meanwhile. Otherwise it would stay in progress forever.
func outcomeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), importOutcomeTimeout)
}

// Queued marks the entry as 'queued' — a terminal status for files stored in
// import_queue awaiting manual type/activity assignment. Unlike 'pending',
// this is NOT picked up by useImportQueue (which polls 'pending,processing'),
// so the "currently importing" indicator stays clean.
// queueID is merged into metadata under "queue_id" — pre-existing metadata
// (e.g. candidate_ids from queueMediaFile) is preserved.
func (t *ImportTracker) Queued(ctx context.Context, queueID string) {
	if t.logID == "" {
		return
	}
	ctx, cancel := outcomeContext(ctx)
	defer cancel()
	if err := t.queueTx(ctx, t.db.Pool, queueID); err != nil {
		slog.Warn("import_log: failed to set queued", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}

// LogID returns the import_log row ID (empty string if creation failed).
func (t *ImportTracker) LogID() string { return t.logID }

// Processing transitions the entry to "processing". Call this before heavy I/O.
func (t *ImportTracker) Processing(ctx context.Context) {
	if t.logID == "" {
		return
	}
	if err := t.db.UpdateImportLogStatus(ctx, t.logID, "processing", nil, nil, nil); err != nil {
		slog.Warn("import_log: failed to set processing", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}

// SetFileHash writes the computed file hash back to the DB.
// Call this as soon as the hash is available (after reading the file).
func (t *ImportTracker) SetFileHash(ctx context.Context, hash string) {
	if t.logID == "" || hash == "" {
		return
	}
	if err := t.db.UpdateImportLogFileHash(ctx, t.logID, hash); err != nil {
		slog.Warn("import_log: failed to set file_hash", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}

// KeptEdits tells whether the file did not replace the recording of an activity
// because the user has trimmed or split it. The entry then names this as the
// reason, whether or not the file added details.
func (t *ImportTracker) KeptEdits(kept bool) {
	if kept {
		t.skipReason = "edits_kept"
	}
}

// SharedRecording tells that the recording belongs to another activity of the
// same export, so this one was not created. The entry names this as the
// reason, whether or not the file added details.
func (t *ImportTracker) SharedRecording(shared bool) {
	if shared {
		t.skipReason = "shared_recording"
	}
}

// Completed marks the entry as completed. activityID may be empty (e.g. monitoring FITs).
func (t *ImportTracker) Completed(ctx context.Context, activityID string) {
	t.CompletedWithWarning(ctx, activityID, nil)
}

// CompletedWithWarning preserves a successful fallback alongside its diagnostic.
// A warning says more than the reason to skip the recording.
func (t *ImportTracker) CompletedWithWarning(ctx context.Context, activityID string, warning error) {
	if t.skipReason != "" && warning == nil {
		t.Skipped(ctx, t.skipReason, &activityID)
		return
	}
	var msg *string
	if warning != nil {
		msg = new(importdiag.SafeErrorReason(warning))
	}
	if t.logID == "" {
		return
	}
	elapsed := int(time.Since(t.start).Milliseconds())
	var actPtr *string
	if activityID != "" {
		actPtr = &activityID
	}
	ctx, cancel := outcomeContext(ctx)
	defer cancel()
	if err := t.db.UpdateImportLogStatus(ctx, t.logID, "completed", msg, actPtr, &elapsed); err != nil {
		slog.Warn("import_log: failed to set completed", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}

// Skipped marks the entry as skipped. reason identifies why (e.g. "duplicate",
// "deleted", "recording_deleted", "date_filtered", "format_unsupported", "not_activity_type").
// activityID may be nil; for duplicates pass the existing activity's ID.
// status, skip_reason, activity_id and duration_ms are written in a single UPDATE.
func (t *ImportTracker) Skipped(ctx context.Context, reason string, activityID *string) {
	if t.logID == "" {
		return
	}
	elapsed := int(time.Since(t.start).Milliseconds())
	reason = cmp.Or(t.skipReason, reason)
	var reasonPtr *string
	if reason != "" {
		reasonPtr = new(importdiag.SkipReason(reason))
	}
	ctx, cancel := outcomeContext(ctx)
	defer cancel()
	_, err := t.db.Pool.Exec(ctx, `
		UPDATE import_log
		SET status = 'skipped', activity_id = $2, skip_reason = $3, duration_ms = $4
		WHERE id = $1`,
		t.logID, activityID, reasonPtr, elapsed,
	)
	if err != nil {
		slog.Warn("import_log: failed to set skipped", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}

// Error marks the entry as error with a sanitized diagnostic message so
// filesystem paths and request URLs are never persisted in import_log.
func (t *ImportTracker) Error(ctx context.Context, err error) {
	if t.logID == "" {
		return
	}
	elapsed := int(time.Since(t.start).Milliseconds())
	msg := importdiag.SafeErrorReason(err)
	ctx, cancel := outcomeContext(ctx)
	defer cancel()
	if dbErr := t.db.UpdateImportLogStatus(ctx, t.logID, "error", &msg, nil, &elapsed); dbErr != nil {
		slog.Warn("import_log: failed to set error", "id", t.logID, "reason", importdiag.LogReason(dbErr))
	}
}

// Finish marks an entry without an activity by its outcome: an error, the
// reason why nothing was imported, or neither.
func (t *ImportTracker) Finish(ctx context.Context, skipped string, err error) {
	switch {
	case err != nil:
		t.Error(ctx, err)
	case skipped != "":
		t.Skipped(ctx, skipped, nil)
	default:
		t.Completed(ctx, "")
	}
}

// SetMetadata writes JSONB metadata to the entry.
func (t *ImportTracker) SetMetadata(ctx context.Context, metadata []byte) {
	if t.logID == "" {
		return
	}
	if err := t.db.UpdateImportLogMetadata(ctx, t.logID, metadata); err != nil {
		slog.Warn("import_log: failed to set metadata", "id", t.logID, "reason", importdiag.LogReason(err))
	}
}
