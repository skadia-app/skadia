package importutil

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

// RecordingReader recovers an activity from its stored file or parent session.
type RecordingReader struct {
	DB       *database.DB
	ShadowFS OriginalFileReader
	// MaxBytes limits in-memory parsing of restored attachments. Zero keeps
	// the size policy of the original upload.
	MaxBytes int64
}

// ErrReprocessParse marks the failure to parse the stored original.
var ErrReprocessParse = errors.New("original file could not be parsed")

// ErrNoOriginalFile reports that an activity has no stored original file.
var ErrNoOriginalFile = errors.New("no original file stored")

// ErrMultisportParentOriginal reports that an activity is a multisport
// parent. Its stored original holds every session; re-parsing it as one
// activity would overwrite the parent with whole-file data, so it is only
// reprocessed through its children.
var ErrMultisportParentOriginal = errors.New("multisport parent original is not re-parsed as one activity")

// LoadOriginalActivityFile returns the reprocess info of an activity and the
// bytes of its original file, read from ShadowFS under the activity owner's
// user ID. ErrNoOriginalFile is wrapped when the activity has no file_id,
// ErrMultisportParentOriginal when it is a multisport parent.
func (s *RecordingReader) LoadOriginalActivityFile(ctx context.Context, activityID string) (*database.ReprocessInfo, []byte, error) {
	info, err := s.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return nil, nil, fmt.Errorf("load reprocess info: %w", err)
	}
	if info != nil && info.ImportPending {
		return nil, nil, activityedit.ErrImportPending
	}
	return s.readOriginal(ctx, activityID, info)
}

func (s *RecordingReader) readOriginal(ctx context.Context, activityID string, info *database.ReprocessInfo) (*database.ReprocessInfo, []byte, error) {
	if info == nil || info.FileID == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", ErrNoOriginalFile, activityID)
	}
	if info.SportType == "multisport" {
		return nil, nil, fmt.Errorf("%w (activity %s)", ErrMultisportParentOriginal, activityID)
	}
	if s.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available; cannot reprocess activity %s", activityID)
	}
	rc, err := s.ShadowFS.Get(ctx, info.UserID, info.FileID)
	if err != nil {
		return nil, nil, fmt.Errorf("ShadowFS.Get failed for activity %s (file_id=%s): %w", activityID, info.FileID, err)
	}
	fileBytes, err := s.readBytes(rc)
	rc.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("read ShadowFS entry %s: %w", info.FileID, err)
	}
	// The stored label can disagree with the stored bytes (older imports
	// relabeled activities without replacing their original). Parse what the
	// file actually is.
	if info.FileFormat == "" {
		info.FileFormat = DetectContentFormat(fileBytes)
	} else if resolved, corrected := ResolveStoredFileFormat(info.FileFormat, fileBytes); corrected {
		slog.Warn("reprocess: stored file format label does not match file content",
			"activity_id", activityID, "label", info.FileFormat, "content", resolved)
		info.FileFormat = resolved
	}
	return info, fileBytes, nil
}

// LoadMultisportLeg reads the parent original without ever exposing it as
// the child's file. A missing or changed session identity is a hard failure
// before any stored streams, metrics or laps are replaced.
func (s *RecordingReader) LoadMultisportLeg(ctx context.Context, userID, childID string) (*database.ReprocessInfo, *model.ActivityData, error) {
	info, err := s.DB.GetActivityReprocessInfo(ctx, childID)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve multisport original: %w", err)
	}
	if info == nil || info.UserID != userID || info.FileID != "" {
		return nil, nil, fmt.Errorf("%w for activity %s", ErrNoOriginalFile, childID)
	}
	if info.ImportPending {
		return nil, nil, activityedit.ErrImportPending
	}
	if info.ParentFileID != "" && (info.ParentFileHash == "" || info.FileHash == "") {
		return nil, nil, fmt.Errorf("%w: missing multisport session identity", ErrReprocessParse)
	}
	if info.ParentFileID == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", ErrNoOriginalFile, childID)
	}
	if s.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available for multisport original")
	}
	rc, err := s.ShadowFS.Get(ctx, userID, info.ParentFileID)
	if err != nil {
		return nil, nil, fmt.Errorf("open multisport original: %w", err)
	}
	defer rc.Close()
	raw, err := s.readBytes(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("read multisport original: %w", err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != info.ParentFileHash {
		return nil, nil, fmt.Errorf("%w: multisport original hash mismatch", ErrReprocessParse)
	}
	legs, err := fitimport.ParseMultiSessionFIT(raw, info.ParentFilename)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: parse multisport original: %w", ErrReprocessParse, err)
	}
	if len(legs) >= 2 {
		for i, leg := range legs {
			if importer.MultisportSessionHash(info.ParentFileHash, i) == info.FileHash {
				info.FileFormat = "fit"
				leg.FileHash = info.FileHash
				return info, leg, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("%w: no matching multisport session", ErrReprocessParse)
}

// ParseFITForReprocess keeps the totals of previously merged activities,
// including legacy same-sport files with several profiles. For a file
// spanning multiple sports, retain the existing single-session fallback.
func ParseFITForReprocess(raw []byte, filename string) (*model.ActivityData, error) {
	if activities, err := fitimport.ParseMultiSessionFITForReprocess(raw, filename); err == nil && len(activities) == 1 {
		return activities[0], nil
	}
	return fitimport.ParseFIT(bytes.NewReader(raw), filename)
}

// ErrOriginalWithoutStreams reports that the stored original of an activity
// is a format without stream points (a sidecar such as a manual entry).
var ErrOriginalWithoutStreams = errors.New("original file carries no stream points")

// ParseOriginalStreams parses a stored original that carries stream points
// (fit, gpx, tcx) as the reprocess does; any other format returns
// ErrOriginalWithoutStreams.
func ParseOriginalStreams(info *database.ReprocessInfo, raw []byte) (*model.ActivityData, error) {
	switch info.FileFormat {
	case "fit":
		return ParseFITForReprocess(raw, info.OriginalFilename)
	case "gpx":
		return gpximport.ParseGPX(bytes.NewReader(raw), info.OriginalFilename)
	case "tcx":
		return tcximport.ParseTCX(bytes.NewReader(raw), info.OriginalFilename)
	}
	return nil, fmt.Errorf("%w (format %q)", ErrOriginalWithoutStreams, info.FileFormat)
}

// ParseRecording verifies the stored content before using it for a replay.
func ParseRecording(info *database.ReprocessInfo, raw []byte) (*model.ActivityData, error) {
	if len(info.FileHash) == sha256.Size*2 && fmt.Sprintf("%x", sha256.Sum256(raw)) != info.FileHash {
		return nil, activityedit.ErrOriginalChanged
	}
	data, err := ParseOriginalStreams(info, raw)
	if err != nil {
		return nil, fmt.Errorf("%w: parse %s: %w", ErrReprocessParse, info.FileFormat, err)
	}
	return data, nil
}

// ReadSplitRecording reads the same file or multisport session that supplied
// the split, including the first part's points outside its visible window.
func (s *RecordingReader) ReadSplitRecording(ctx context.Context, userID string, source *database.RecordingTiming) (*model.ActivityData, error) {
	if source.Identity.ParentFileID != "" && source.Identity.FileID == "" {
		info, leg, err := s.LoadMultisportLeg(ctx, userID, source.SourceID)
		if err != nil {
			return nil, err
		}
		if info.ReprocessOriginal != source.Identity {
			return nil, activityedit.ErrOriginalChanged
		}
		return leg, nil
	}
	info, err := s.DB.GetActivityReprocessInfo(ctx, source.SourceID)
	if err != nil {
		return nil, err
	}
	if info == nil || info.UserID != userID || info.ReprocessOriginal != source.Identity {
		return nil, activityedit.ErrOriginalChanged
	}
	info, raw, err := s.readOriginal(ctx, source.SourceID, info)
	if err != nil {
		return nil, err
	}
	return ParseRecording(info, raw)
}

func (s *RecordingReader) readBytes(r io.Reader) ([]byte, error) {
	if s.MaxBytes <= 0 {
		return io.ReadAll(r)
	}
	data, err := io.ReadAll(io.LimitReader(r, s.MaxBytes+1))
	if int64(len(data)) > s.MaxBytes {
		return nil, fmt.Errorf("recording exceeds %d bytes", s.MaxBytes)
	}
	return data, err
}
