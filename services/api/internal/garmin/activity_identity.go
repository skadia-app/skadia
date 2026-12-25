package garmin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

type activityFileRef struct {
	zipPath, fileName string
	entry             int
	crc               uint32
	info              os.FileInfo
	probe             *fitProbe
	approximate       bool
}

// collectActivityFiles lists the activity files of the archives. Archives that
// cannot be read are recorded in result.
func collectActivityFiles(ctx context.Context, src ExportSource, zips []string, result *ImportResult) ([]activityFileRef, error) {
	var files []activityFileRef
	for zipIndex, path := range zips {
		if err := ctx.Err(); err != nil {
			return files, err
		}
		reader, err := OpenExportZIP(src, path)
		if err != nil {
			result.Fail(importutil.FailedFileUnreadable, path, fmt.Sprintf("activity file %d (zip): %s", zipIndex+1, importutil.SafeErrorReason(err)))
			continue
		}
		for i, file := range reader.File {
			if ctx.Err() != nil {
				break
			}
			if probe, ok := reader.activityCandidate(i); ok {
				files = append(files, activityFileRef{zipPath: path, fileName: file.Name, entry: i, crc: file.CRC32, info: reader.info, probe: probe})
			}
		}
		reader.Close()
	}
	return files, ctx.Err()
}

type activityArchiveReader struct {
	source ExportSource
	reader *ExportZIP
	path   string
}

func (r *activityArchiveReader) close() {
	if r.reader != nil {
		r.reader.Close()
		r.reader = nil
	}
}

func (r *activityArchiveReader) read(ref activityFileRef) ([]byte, error) {
	if r.reader == nil || r.path != ref.zipPath {
		r.close()
		var err error
		r.reader, err = OpenExportZIP(r.source, ref.zipPath)
		if err != nil {
			return nil, err
		}
		r.path = ref.zipPath
	}
	if ref.entry >= len(r.reader.File) || r.reader.File[ref.entry].Name != ref.fileName ||
		r.reader.File[ref.entry].CRC32 != ref.crc || !os.SameFile(r.reader.info, ref.info) ||
		r.reader.info.Size() != ref.info.Size() || !r.reader.info.ModTime().Equal(ref.info.ModTime()) {
		return nil, zip.ErrFormat
	}
	return readZipEntry(r.reader.File[ref.entry])
}

// Both identity evidence and import/preview use the same parsed recordings.
// A multisport original remains one file with multiple sessions.
func parseGarminActivityFile(raw []byte, name string, probe *fitProbe) ([]*model.ActivityData, string, error) {
	format := importutil.DetectFormat(raw, name)
	var data *model.ActivityData
	var err error
	switch format {
	case "fit":
		if probe != nil {
			if kind, err := probe.classify(raw); err == nil && kind != fitFileTypeActivity {
				return nil, format, nil
			}
		}
		sessions, err := fitimport.ParseMultiSessionFIT(raw, name)
		return sessions, format, err
	case "gpx":
		data, err = gpximport.ParseGPX(bytes.NewReader(raw), name)
	case "tcx":
		data, err = tcximport.ParseTCX(bytes.NewReader(raw), name)
	default:
		return nil, format, nil
	}
	if err != nil {
		return nil, format, err
	}
	return []*model.ActivityData{data}, format, nil
}

func recordingHash(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

type garminRecordingCandidate struct {
	hash      string
	ambiguous bool
}

func (c *garminRecordingCandidate) observe(hash string) {
	if c.hash == "" {
		c.hash = hash
	} else if c.hash != hash {
		c.ambiguous = true
	}
}

type garminRecordingCandidates struct{ exact, approximate garminRecordingCandidate }

type garminActivityLinks struct {
	summaries  map[int64]int64
	candidates map[int64]garminRecordingCandidates
	claims     map[int64]string // Successful imports only, never date/parse failures.
}

func (l *garminActivityLinks) observe(at time.Time, hash string) bool {
	id := resolveGarminActivityID(l.summaries, at)
	if id == 0 {
		return false
	}
	candidate := l.candidates[id]
	exact := l.summaries[at.Unix()] == id
	if exact {
		candidate.exact.observe(hash)
	} else {
		candidate.approximate.observe(hash)
	}
	l.candidates[id] = candidate
	return !exact
}

func (l *garminActivityLinks) uniqueCandidate(at time.Time, hash string) int64 {
	id := resolveGarminActivityID(l.summaries, at)
	candidates := l.candidates[id]
	chosen := candidates.exact
	if chosen.hash == "" {
		chosen = candidates.approximate
	}
	if id == 0 || chosen.ambiguous || chosen.hash != hash {
		return 0
	}
	return id
}

// A nearby timestamp is a candidate, not proof that an existing Connect ID
// belongs to this file. For held IDs require the original whole-file hash or
// the normal independent single-recording duplicate detector, without the ID.
func (l *garminActivityLinks) resolve(ctx context.Context, params ImportParams, raw []byte, sessions []*model.ActivityData) (int64, error) {
	id := resolveGarminActivityID(l.summaries, sessions[0].StartedAt)
	if id == 0 {
		return 0, nil
	}
	holder, err := params.DB.FindMultisportRecording(ctx, &model.Activity{UserID: params.UserID, GarminActivityID: &id})
	if err != nil {
		return 0, err
	}
	if holder == nil && l.claims[id] != "" {
		holder, err = params.DB.GetActivity(ctx, l.claims[id])
		if err != nil {
			return 0, err
		}
	}
	if holder == nil {
		return l.uniqueCandidate(sessions[0].StartedAt, recordingHash(raw)), nil
	}
	if holder.UserID != params.UserID {
		return 0, nil
	}
	if holder.FileHash != nil && *holder.FileHash == recordingHash(raw) {
		return id, nil
	}
	if len(sessions) != 1 || sessions[0].SportType == "multisport" || holder.SportType == "multisport" {
		return 0, nil
	}
	matches, err := importer.MatchesActivityRecording(ctx, params.DB, params.UserID, holder.ID, raw, sessions[0])
	if err != nil {
		return 0, err
	}
	if matches {
		return id, nil
	}
	return 0, nil
}

func (l *garminActivityLinks) claim(id int64, activityID string) {
	if id != 0 && activityID != "" {
		l.claims[id] = activityID
	}
}

func (l *garminActivityLinks) store(ctx context.Context, params ImportParams) error {
	var errs []error
	for id, activity := range l.claims {
		if _, _, err := params.DB.BackfillRecordingIDs(ctx, activity, &model.Activity{UserID: params.UserID, GarminActivityID: &id}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func findExistingActivityFile(ctx context.Context, db *database.DB, user string, raw []byte, sessions []*model.ActivityData, garminID int64) (string, error) {
	if len(sessions) != 1 || sessions[0].SportType == "multisport" {
		hash := recordingHash(raw)
		holder, err := db.FindMultisportRecording(ctx, &model.Activity{UserID: user, FileHash: &hash})
		if err != nil || holder == nil {
			return "", err
		}
		return holder.ID, nil
	}
	match, err := importer.CheckTier1(ctx, db, user, raw, sessions[0], garminID, 0, 0)
	if err != nil || match == nil {
		return "", err
	}
	return match.ExistingActivityID, nil
}

// CountExistingActivityFiles counts actual files, with the same original-file
// or independent recording proof as import. Summaries alone do not count.
// A bad entry does not erase the proven count from other files. Cancellation
// and database errors remain errors, unlike individual unreadable files.
func CountExistingActivityFiles(ctx context.Context, db *database.DB, user string, src ExportSource) (int, error) {
	zips, err := src.FindFiles("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_*.zip")
	if err != nil {
		return 0, err
	}
	files, err := collectActivityFiles(ctx, src, zips, &ImportResult{})
	if err != nil {
		return 0, err
	}
	reader := activityArchiveReader{source: src}
	defer reader.close()
	// With no observed candidates or claims, resolve can only return an ID
	// proved against an existing holder. Summaries alone never add a count.
	links := garminActivityLinks{summaries: loadActivitySummaryIndex(src, &ImportResult{}).byStartTime}
	count := 0
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		raw, err := reader.read(file)
		if err != nil {
			continue
		}
		sessions, _, err := parseGarminActivityFile(raw, file.fileName, file.probe)
		if err != nil || len(sessions) == 0 {
			continue
		}
		garminID, err := links.resolve(ctx, ImportParams{DB: db, UserID: user}, raw, sessions)
		if err != nil {
			return count, err
		}
		id, err := findExistingActivityFile(ctx, db, user, raw, sessions, garminID)
		if err != nil {
			return count, err
		}
		if id != "" {
			count++
		}
	}
	return count, ctx.Err()
}
