package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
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

	// Reject symlinks before opening the input.
	info, err := os.Lstat(filePath)
	if err != nil {
		return fmt.Errorf("stat file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hotfolder input must be a regular file")
	}
	maxSize := h.effectiveMaxUploadBytes(defaultActivityUploadLimit)
	fileBytes, err := readHotfolderInput(filePath, info, maxSize)
	if err != nil {
		// The folder has no HTTP response to report a failed read.
		write := fileHistoryWriter(ctx)
		tracker := h.startFileImport(write, userID, fileHotfolder, filename, info.Size())
		write(func(ctx context.Context) { tracker.Error(ctx, err) })
		return err
	}
	result, importErr := h.importSingleFile(ctx, userID, fileHotfolder, filename, fileBytes, maxSize)
	if importErr != nil {
		return importErr.cause
	}
	if result.nonActivityFIT == nil && (!result.accepted || !h.hasStoredInput(ctx, userID, result)) {
		return nil
	}
	if err := removeImportedInput(filePath, info, fileBytes); err != nil {
		slog.Warn("hotfolder: failed to delete source file after import", "reason", importdiag.LogReason(err))
	}
	return nil
}

func readHotfolderInput(filePath string, info os.FileInfo, maxSize int64) ([]byte, error) {
	if info.Size() == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if info.Size() > maxSize {
		return nil, importdiag.ErrFileTooLarge
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, current) {
		return nil, fmt.Errorf("file access failed")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if int64(len(raw)) > maxSize {
		return nil, importdiag.ErrFileTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}
	return raw, nil
}

func (h *Handler) hasStoredInput(ctx context.Context, userID string, result singleFileResult) bool {
	if !result.recordingStored {
		return false
	}
	// The active original may have changed since the import completed.
	ok, err := h.DB.HasRecordingOriginal(ctx, userID, result.id, result.hash)
	if err != nil {
		slog.Warn("hotfolder: could not confirm stored original", "reason", importdiag.LogReason(err))
	}
	return err == nil && ok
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
