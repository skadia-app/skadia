package importutil

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

const (
	// formatProbeBytes is how much of a stored original is read to recognise
	// a track file. Track detection inspects at most the first 1024 bytes.
	formatProbeBytes = 1024
	// sidecarProbeLimit caps how much of a JSON-looking original is read to
	// recognise a sidecar, which needs the complete document.
	sidecarProbeLimit = 4 << 20
	// formatRepairProgressEvery is the progress log interval in activities.
	formatRepairProgressEvery = 100
)

// OriginalFileReader opens a stored original file of a user.
// *shadowfs.UnifiedShadowFS satisfies it.
type OriginalFileReader interface {
	Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error)
}

// ActivityFormatRepairStats summarises one RepairActivityFileFormats run.
type ActivityFormatRepairStats struct {
	Checked  int // activities whose stored original was read
	Repaired int // activities relabeled (or that would be, in dry-run)
	Errors   int // stored originals that could not be read
	// Relabels counts repaired activities per "old->new" label.
	Relabels map[string]int
}

type formatRepairCandidate struct {
	activityID string
	userID     string
	fileID     string
	label      string
}

const formatRepairCandidatesSQL = `
	SELECT a.id::text, a.user_id::text, a.file_id::text, a.original_file_format
	FROM activities a
	JOIN user_files ON user_files.id = a.file_id AND user_files.user_id = a.user_id
	WHERE a.original_file_format IS NOT NULL
	  AND ` + shadowfs.AvailableFileSQL

// RepairActivityFileFormats sets original_file_format of activities with a
// stored original to the format DetectContentFormat recognises in that file,
// wherever the two differ. Activities without a label, with unrecognised
// content, or with a matching label are left unchanged; only
// original_file_format is written. Relabeled activities need a full
// reprocess afterwards to re-parse their data from the stored file.
//
// The run is idempotent: each update is guarded on the inspected file_id and
// label, so a concurrent change is never overwritten and a rerun finds
// nothing to do. With dryRun no row is written. Unreadable files are counted
// in Errors and left unchanged. userID, when non-empty, must be a UUID and
// limits the run to that user's activities.
func RepairActivityFileFormats(ctx context.Context, pool *pgxpool.Pool, files OriginalFileReader, userID string, dryRun bool) (ActivityFormatRepairStats, error) {
	stats := ActivityFormatRepairStats{Relabels: map[string]int{}}

	var rows pgx.Rows
	var err error
	if userID == "" {
		rows, err = pool.Query(ctx, formatRepairCandidatesSQL+` ORDER BY a.id`)
	} else {
		rows, err = pool.Query(ctx, formatRepairCandidatesSQL+` AND a.user_id = $1::uuid ORDER BY a.id`, userID)
	}
	if err != nil {
		return stats, fmt.Errorf("repair activity formats: query: %w", err)
	}
	var candidates []formatRepairCandidate
	for rows.Next() {
		var c formatRepairCandidate
		if err := rows.Scan(&c.activityID, &c.userID, &c.fileID, &c.label); err != nil {
			rows.Close()
			return stats, fmt.Errorf("repair activity formats: scan: %w", err)
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return stats, fmt.Errorf("repair activity formats: rows: %w", err)
	}
	slog.Info("repair activity formats: start", "candidates", len(candidates), "dry_run", dryRun)

	for i, c := range candidates {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		if i > 0 && i%formatRepairProgressEvery == 0 {
			slog.Info("repair activity formats: progress",
				"done", i, "total", len(candidates),
				"relabeled", stats.Repaired, "unreadable", stats.Errors)
		}

		probe, err := readFormatProbe(ctx, files, c.userID, c.fileID)
		if err != nil {
			slog.Warn("repair activity formats: read stored original failed",
				"activity_id", c.activityID, "file_id", c.fileID, "error", err)
			stats.Errors++
			continue
		}
		stats.Checked++
		detected := DetectContentFormat(probe)
		if detected == "" || detected == c.label {
			continue
		}
		transition := c.label + "->" + detected
		if dryRun {
			slog.Info("repair activity formats: would relabel",
				"activity_id", c.activityID, "from", c.label, "to", detected)
			stats.Repaired++
			stats.Relabels[transition]++
			continue
		}
		tag, err := pool.Exec(ctx, `
			UPDATE activities SET original_file_format = $4
			WHERE id = $1 AND file_id = $2 AND original_file_format = $3`,
			c.activityID, c.fileID, c.label, detected)
		if err != nil {
			return stats, fmt.Errorf("repair activity formats: update %s: %w", c.activityID, err)
		}
		if tag.RowsAffected() == 1 {
			slog.Info("repair activity formats: relabeled",
				"activity_id", c.activityID, "from", c.label, "to", detected)
			stats.Repaired++
			stats.Relabels[transition]++
		} else {
			slog.Info("repair activity formats: activity changed since it was read, skipped",
				"activity_id", c.activityID)
		}
	}
	slog.Info("repair activity formats: done",
		"total", len(candidates), "checked", stats.Checked,
		"relabeled", stats.Repaired, "unreadable", stats.Errors, "dry_run", dryRun)
	return stats, nil
}

// readFormatProbe reads enough of a stored original to recognise its format:
// the first formatProbeBytes, or the complete file (up to sidecarProbeLimit)
// when it starts like a JSON object.
func readFormatProbe(ctx context.Context, files OriginalFileReader, userID, fileID string) ([]byte, error) {
	rc, err := files.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	head, err := io.ReadAll(io.LimitReader(rc, formatProbeBytes))
	if err != nil {
		return nil, err
	}
	if len(head) < formatProbeBytes || !startsLikeJSON(head) {
		return head, nil
	}
	rest, err := io.ReadAll(io.LimitReader(rc, sidecarProbeLimit-formatProbeBytes))
	if err != nil {
		return nil, err
	}
	return append(head, rest...), nil
}

func startsLikeJSON(data []byte) bool {
	data = trimJSONPrefix(data)
	return len(data) > 0 && data[0] == '{'
}
