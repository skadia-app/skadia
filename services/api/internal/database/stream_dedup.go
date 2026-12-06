package database

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// StreamDedupCandidate holds the minimal activity metadata needed for
// chunk-pruned duplicate detection and targeted post-dedup derived recompute.
type StreamDedupCandidate struct {
	ActivityID string
	UserID     string
	SportType  string
	HasGPS     bool
	HasEdits   bool
	StartedAt  *time.Time
	EndedAt    *time.Time
}

// ListStreamDedupCandidatesBatch returns the next keyset page of activities
// ordered by id ASC after afterActivityID (empty starts from the beginning).
// Multisport parent activities (which carry no streams) and soft-deleted users
// are excluded. Predicates are constructed dynamically so PostgreSQL always
// uses clean index scans and never evaluates an empty-string uuid cast under
// generic query plans.
func (db *DB) ListStreamDedupCandidatesBatch(
	ctx context.Context,
	userID *string,
	afterActivityID string,
	batchSize int,
) ([]StreamDedupCandidate, error) {
	if batchSize <= 0 {
		batchSize = 200
	}

	var sb strings.Builder
	sb.WriteString(`
		SELECT a.id::text, a.user_id::text, a.sport_type, a.has_gps, a.has_edits, a.started_at, a.ended_at
		FROM activities a
		JOIN users u ON u.id = a.user_id
		WHERE u.deleted_at IS NULL
		  AND a.sport_type <> 'multisport'`)

	args := make([]any, 0, 3)
	if userID != nil {
		args = append(args, *userID)
		fmt.Fprintf(&sb, " AND a.user_id = $%d::uuid", len(args))
	}
	if afterActivityID != "" {
		args = append(args, afterActivityID)
		fmt.Fprintf(&sb, " AND a.id > $%d::uuid", len(args))
	}
	args = append(args, batchSize)
	fmt.Fprintf(&sb, " ORDER BY a.id ASC LIMIT $%d", len(args))

	rows, err := db.Pool.Query(ctx, sb.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list stream dedup candidates batch: %w", err)
	}
	defer rows.Close()

	out := make([]StreamDedupCandidate, 0, batchSize)
	for rows.Next() {
		var c StreamDedupCandidate
		if err := rows.Scan(&c.ActivityID, &c.UserID, &c.SportType, &c.HasGPS, &c.HasEdits, &c.StartedAt, &c.EndedAt); err != nil {
			return nil, fmt.Errorf("scan stream dedup candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetStreamDedupCandidatesByIDs fetches explicit activity candidates ordered
// by id ASC, optionally scoped to userID, applying the same active-user and
// non-multisport predicates as ListStreamDedupCandidatesBatch.
func (db *DB) GetStreamDedupCandidatesByIDs(
	ctx context.Context,
	userID *string,
	activityIDs []string,
) ([]StreamDedupCandidate, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}

	var sb strings.Builder
	sb.WriteString(`
		SELECT a.id::text, a.user_id::text, a.sport_type, a.has_gps, a.has_edits, a.started_at, a.ended_at
		FROM activities a
		JOIN users u ON u.id = a.user_id
		WHERE a.id = ANY($1::uuid[])
		  AND u.deleted_at IS NULL
		  AND a.sport_type <> 'multisport'`)
	args := []any{activityIDs}
	if userID != nil {
		args = append(args, *userID)
		fmt.Fprintf(&sb, " AND a.user_id = $%d::uuid", len(args))
	}
	sb.WriteString(" ORDER BY a.id ASC")

	rows, err := db.Pool.Query(ctx, sb.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("get stream dedup candidates by ids: %w", err)
	}
	defer rows.Close()

	out := make([]StreamDedupCandidate, 0, len(activityIDs))
	for rows.Next() {
		var c StreamDedupCandidate
		if err := rows.Scan(&c.ActivityID, &c.UserID, &c.SportType, &c.HasGPS, &c.HasEdits, &c.StartedAt, &c.EndedAt); err != nil {
			return nil, fmt.Errorf("scan stream dedup candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountActivityStreamDuplicates counts total rows and extra duplicate-timestamp
// rows for one activity. When unbounded is false, c.HasEdits is false, and
// started_at/ended_at form a valid interval, the query bounds time to
// [started_at - 1h, ended_at + 1h] so TimescaleDB prunes compressed chunks via
// chunk exclusion and segmentby pushdown. Logically trimmed/split activities
// (has_edits = true) and explicit activity_ids targets use the unbounded query
// so stream rows outside the narrowed activity window are not missed.
func (db *DB) CountActivityStreamDuplicates(ctx context.Context, c StreamDedupCandidate, unbounded bool) (totalRows int64, extraRows int64, err error) {
	if !unbounded && !c.HasEdits && c.StartedAt != nil && c.EndedAt != nil && !c.EndedAt.Before(*c.StartedAt) {
		minTime := c.StartedAt.Add(-time.Hour)
		maxTime := c.EndedAt.Add(time.Hour)
		err = db.Pool.QueryRow(ctx, `
			SELECT count(*) AS total_rows,
			       count(*) - count(DISTINCT time) AS extra_rows
			FROM activity_streams
			WHERE activity_id = $1
			  AND time >= $2
			  AND time <= $3
		`, c.ActivityID, minTime, maxTime).Scan(&totalRows, &extraRows)
	} else {
		err = db.Pool.QueryRow(ctx, `
			SELECT count(*) AS total_rows,
			       count(*) - count(DISTINCT time) AS extra_rows
			FROM activity_streams
			WHERE activity_id = $1
		`, c.ActivityID).Scan(&totalRows, &extraRows)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("count stream duplicates for activity %s: %w", c.ActivityID, err)
	}
	return totalRows, extraRows, nil
}
