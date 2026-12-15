package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/strava"
)

// errReprocessParse marks the failure to parse the stored original.
var errReprocessParse = errors.New("original file could not be parsed")

var errReprocessPending = errors.New("activity import is still pending")
var errReprocessChanged = errors.New("original changed during recompute")

// errNoOriginalFile reports that an activity has no stored original file.
var errNoOriginalFile = errors.New("no original file stored")

// errMultisportParentOriginal reports that an activity is a multisport
// parent. Its stored original holds every session; re-parsing it as one
// activity would overwrite the parent with whole-file data, so it is only
// reprocessed through its children.
var errMultisportParentOriginal = errors.New("multisport parent original is not re-parsed as one activity")

// recomputeOriginal keeps the identity used to read the file alongside the
// parsed data. Only a manual or CSV original carries a sidecar.
type recomputeOriginal struct {
	info    *database.ReprocessInfo
	data    *model.ActivityData
	sidecar *sidecar.ManualActivityFile
}

func (h *Handler) loadRecomputeOriginal(ctx context.Context, activityID, userID string) (*recomputeOriginal, error) {
	info, raw, err := h.loadOriginalActivityFile(ctx, activityID)
	if errors.Is(err, errNoOriginalFile) {
		info, leg, err := h.loadMultisportLeg(ctx, userID, activityID)
		if err != nil {
			return nil, err
		}
		return &recomputeOriginal{info: info, data: leg}, nil
	}
	if err != nil {
		return nil, err
	}

	original := &recomputeOriginal{info: info}
	switch info.FileFormat {
	case "fit", "gpx", "tcx":
		original.data, err = parseOriginalStreams(info, raw)
		if err != nil {
			return nil, fmt.Errorf("%w: parse %s: %w", errReprocessParse, info.FileFormat, err)
		}
	case "manual", "strava_csv":
		original.sidecar, err = sidecar.ParseManualActivityFile(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: parse %s JSON: %w", errReprocessParse, info.FileFormat, err)
		}
		strava.RecoverSidecarTotalsFromSourceFields(original.sidecar)
		original.data = activityDataFromManualSidecar(original.sidecar)
	default:
		return nil, fmt.Errorf("unknown format %q for activity %s", info.FileFormat, activityID)
	}
	return original, nil
}

// loadOriginalActivityFile returns the reprocess info of an activity and the
// bytes of its original file, read from ShadowFS under the activity owner's
// user ID. errNoOriginalFile is wrapped when the activity has no file_id,
// errMultisportParentOriginal when it is a multisport parent.
func (h *Handler) loadOriginalActivityFile(ctx context.Context, activityID string) (*database.ReprocessInfo, []byte, error) {
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return nil, nil, fmt.Errorf("load reprocess info: %w", err)
	}
	if info != nil && info.ImportPending {
		return nil, nil, errReprocessPending
	}
	if info == nil || info.FileID == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, activityID)
	}
	if info.SportType == "multisport" {
		return nil, nil, fmt.Errorf("%w (activity %s)", errMultisportParentOriginal, activityID)
	}
	if h.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available; cannot reprocess activity %s", activityID)
	}
	rc, err := h.ShadowFS.Get(ctx, info.UserID, info.FileID)
	if err != nil {
		return nil, nil, fmt.Errorf("ShadowFS.Get failed for activity %s (file_id=%s): %w", activityID, info.FileID, err)
	}
	fileBytes, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("read ShadowFS entry %s: %w", info.FileID, err)
	}
	// The stored label can disagree with the stored bytes (older imports
	// relabeled activities without replacing their original). Parse what the
	// file actually is.
	if resolved, corrected := importutil.ResolveStoredFileFormat(info.FileFormat, fileBytes); corrected {
		slog.Warn("reprocess: stored file format label does not match file content",
			"activity_id", activityID, "label", info.FileFormat, "content", resolved)
		info.FileFormat = resolved
	}
	return info, fileBytes, nil
}

// loadMultisportLeg reads the parent original without ever exposing it as
// the child's file. A missing or changed session identity is a hard failure
// before any stored streams, metrics or laps are replaced.
func (h *Handler) loadMultisportLeg(ctx context.Context, userID, childID string) (*database.ReprocessInfo, *model.ActivityData, error) {
	info, err := h.DB.GetActivityReprocessInfo(ctx, childID)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve multisport original: %w", err)
	}
	if info == nil || info.UserID != userID || info.FileID != "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, childID)
	}
	if info.ImportPending {
		return nil, nil, errReprocessPending
	}
	if info.ParentFileID == "" || info.ParentFileHash == "" || info.FileHash == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, childID)
	}
	if h.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available for multisport original")
	}
	rc, err := h.ShadowFS.Get(ctx, userID, info.ParentFileID)
	if err != nil {
		return nil, nil, fmt.Errorf("open multisport original: %w", err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("read multisport original: %w", err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != info.ParentFileHash {
		return nil, nil, fmt.Errorf("%w: multisport original hash mismatch", errReprocessParse)
	}
	legs, err := fitimport.ParseMultiSessionFIT(raw, info.ParentFilename)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: parse multisport original: %w", errReprocessParse, err)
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
	return nil, nil, fmt.Errorf("%w: no matching multisport session", errReprocessParse)
}

// parseFITForReprocess keeps the totals of previously merged activities,
// including legacy same-sport files with several profiles. For a file
// spanning multiple sports, retain the existing single-session fallback.
func parseFITForReprocess(raw []byte, filename string) (*model.ActivityData, error) {
	if activities, err := fitimport.ParseMultiSessionFITForReprocess(raw, filename); err == nil && len(activities) == 1 {
		return activities[0], nil
	}
	return fitimport.ParseFIT(bytes.NewReader(raw), filename)
}
