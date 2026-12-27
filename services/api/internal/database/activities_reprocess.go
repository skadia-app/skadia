package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ReprocessOriginal identifies the bytes and session resolved before parsing.
// A shared recording keeps its file ID separate from the child's own file ID.
type ReprocessOriginal struct {
	FileID, FileHash                       string
	ParentID, ParentFileID, ParentFileHash string
}

// ReprocessInfo holds the data needed to reprocess an activity from its original file.
type ReprocessInfo struct {
	FileFormat        string
	SportTypeIsManual bool
	OriginalFilename  string
	ReprocessOriginal
	ParentFilename    string
	ImportPending     bool
	TotalsUnavailable bool   `json:"-"`
	GearProcessing    bool   `json:"-"`
	UserID            string // activity owner

	// Stored sport state. A re-parse whose file carries no sport keeps it
	// instead of resetting the activity to the unknown sport.
	SportType       string
	SubType         string
	ParsedSportType string
	ParsedSubType   string
	IsElectric      bool
	IsIndoor        bool
	IsVirtual       bool
	IsCommute       bool
	// PlatformLinked marks activities a connected service knows by ID. Their
	// sport can hold details the file lacks.
	PlatformLinked bool
	model.RecordingKind
}

// GetActivityReprocessInfo loads the fields needed to re-parse an activity from S3 or ShadowFS.
func (db *DB) GetActivityReprocessInfo(ctx context.Context, activityID string) (*ReprocessInfo, error) {
	return getActivityReprocessInfo(ctx, db.Pool, activityID)
}

// LockReprocessInfoTx fixes the owner, original and any recording parent
// until the metrics transaction ends. Re-read the parent link after locking.
// The caller holds the stream lock. Follow the lock order of ApplyActivityTotalsTx.
func LockReprocessInfoTx(ctx context.Context, tx pgx.Tx, userID, id string) (*ReprocessInfo, error) {
	if _, err := loadValueRowsForUpdate(ctx, tx, id); err != nil {
		return nil, err
	}
	return lockOriginalTx(ctx, tx, userID, id)
}

// ErrRecordingParentChanged reports that an activity moved to another parent
// while its original was being locked. A retry reads the new one.
var ErrRecordingParentChanged = errors.New("recording parent changed")

func lockOriginalTx(ctx context.Context, tx pgx.Tx, userID, id string) (*ReprocessInfo, error) {
	parentSQL := `SELECT id::text, COALESCE(parent_id::text, '') FROM activities WHERE id=$1 AND user_id=$2`
	var lockedID, parent string
	if err := tx.QueryRow(ctx, parentSQL, id, userID).Scan(&lockedID, &parent); err != nil {
		return nil, err
	}
	// Deleting a multisport activity locks it and its legs in ID order.
	lockParent := func() error {
		if parent == "" {
			return nil
		}
		var ignored string
		return tx.QueryRow(ctx, parentSQL+` FOR SHARE`, parent, userID).Scan(&lockedID, &ignored)
	}
	parentFirst := parent < lockedID
	if parentFirst {
		if err := lockParent(); err != nil {
			return nil, err
		}
	}
	var current string
	if err := tx.QueryRow(ctx, parentSQL+` FOR UPDATE`, id, userID).Scan(&lockedID, &current); err != nil {
		return nil, err
	}
	if current != parent {
		return nil, ErrRecordingParentChanged
	}
	if !parentFirst {
		if err := lockParent(); err != nil {
			return nil, err
		}
	}
	return getActivityReprocessInfo(ctx, tx, id)
}

const totalsUnavailableSQL = `'totals'=ANY(a.rule_unavailable_sources)`

func getActivityReprocessInfo(ctx context.Context, q Querier, activityID string) (*ReprocessInfo, error) {
	var info ReprocessInfo
	err := q.QueryRow(ctx,
		`SELECT COALESCE(a.original_file_format, ''), COALESCE(a.sport_type_is_manual, false), COALESCE(a.original_filename, ''),
		        COALESCE(a.file_id::text, ''), COALESCE(a.file_hash, ''), a.user_id,
		        COALESCE(p.id::text, ''), COALESCE(p.file_id::text, ''), COALESCE(p.file_hash, ''), COALESCE(p.original_filename, ''),
		        a.import_pending_hash IS NOT NULL OR p.import_pending_hash IS NOT NULL,
		        `+totalsUnavailableSQL+`, 'processing'=ANY(a.rule_unavailable_sources),
		        COALESCE(a.sport_type, ''), COALESCE(a.sub_type, ''),
		        COALESCE(a.parsed_sport_type, ''), COALESCE(a.parsed_sub_type, ''),
		        COALESCE(a.is_electric, false), COALESCE(a.is_indoor, false), COALESCE(a.is_virtual, false),
		        COALESCE(a.is_commute, false),
		        COALESCE(a.garmin_activity_id, a.strava_activity_id, a.komoot_tour_id,
		                 p.garmin_activity_id, p.strava_activity_id, p.komoot_tour_id) IS NOT NULL,
		        `+MergedActivitySQL("a")+`
		 FROM activities a
		 LEFT JOIN activities p ON p.id = a.parent_id AND p.user_id = a.user_id AND p.sport_type = 'multisport'
		     AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = a.id)
		 WHERE a.id = $1`,
		activityID,
	).Scan(&info.FileFormat, &info.SportTypeIsManual, &info.OriginalFilename, &info.FileID, &info.FileHash, &info.UserID,
		&info.ParentID, &info.ParentFileID, &info.ParentFileHash, &info.ParentFilename, &info.ImportPending, &info.TotalsUnavailable, &info.GearProcessing,
		&info.SportType, &info.SubType,
		&info.ParsedSportType, &info.ParsedSubType,
		&info.IsElectric, &info.IsIndoor, &info.IsVirtual, &info.IsCommute,
		&info.PlatformLinked, &info.Merged)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get reprocess info: %w", err)
	}
	info.RecordingKind = model.NewRecordingKind(info.Merged, info.SportType)
	return &info, nil
}

// ListActivityIDsForUser returns all activity IDs belonging to the given user.
func (db *DB) ListActivityIDsForUser(ctx context.Context, userID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id FROM activities WHERE user_id = $1 ORDER BY started_at DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list activity ids: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activity ids: %w", err)
	}
	return ids, nil
}

// ReprocessFilter defines optional filters for batch reprocessing.
type ReprocessFilter struct {
	SportTypes []string   `json:"sport_types,omitempty"`
	Format     string     `json:"format,omitempty"`
	Before     *time.Time `json:"before,omitempty"`
	After      *time.Time `json:"after,omitempty"`
	IDs        []string   `json:"ids,omitempty"`
	Scope      []string   `json:"scope,omitempty"` // streams, sensors, metrics, sport_type
	// BBox restricts the match to activities whose track (or start point when
	// the activity has no track geometry) overlaps any [minLon, minLat,
	// maxLon, maxLat] box. It also applies together with IDs.
	BBox [][4]float64 `json:"bbox,omitempty"`
}

// bboxActivityClause returns a WHERE fragment matching activities that overlap
// any of the boxes, with placeholders numbered from argIdx (four per box), and
// the matching arguments. The bounding-box test `&&` uses the GiST index on
// track_full; activities without track geometry fall back to start_location.
// More than maxBBoxFilterBoxes boxes are first merged into that many
// (boundBBoxes): the clause then matches a superset, never fewer activities.
func bboxActivityClause(boxes [][4]float64, argIdx int) (string, []any) {
	boxes = boundBBoxes(boxes, maxBBoxFilterBoxes)
	parts := make([]string, 0, len(boxes))
	args := make([]any, 0, len(boxes)*4)
	for _, b := range boxes {
		env := fmt.Sprintf("ST_MakeEnvelope($%d, $%d, $%d, $%d, 4326)", argIdx, argIdx+1, argIdx+2, argIdx+3)
		argIdx += 4
		args = append(args, b[0], b[1], b[2], b[3])
		parts = append(parts, fmt.Sprintf(
			`(EXISTS (SELECT 1 FROM activity_tracks t WHERE t.activity_id = activities.id AND t.track_full IS NOT NULL AND t.track_full && %[1]s)
			  OR (NOT EXISTS (SELECT 1 FROM activity_tracks t WHERE t.activity_id = activities.id AND t.track_full IS NOT NULL)
			      AND activities.start_location && %[1]s))`, env))
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// ListActivityIDsFiltered returns activity IDs matching the given filter criteria.
func (db *DB) ListActivityIDsFiltered(ctx context.Context, userID string, filter *ReprocessFilter) ([]string, error) {
	if filter == nil {
		return db.ListActivityIDsForUser(ctx, userID)
	}

	where := []string{"user_id = $1"}
	args := []any{userID}
	// Explicit IDs replace the ordinary filters. Ownership and the bounding
	// boxes still apply to both forms of selection.
	if len(filter.IDs) > 0 {
		where = append(where, "id = ANY($2)")
		args = append(args, filter.IDs)
	} else {
		if len(filter.SportTypes) > 0 {
			where = append(where, fmt.Sprintf("sport_type = ANY($%d)", len(args)+1))
			args = append(args, filter.SportTypes)
		}
		if filter.Format != "" {
			where = append(where, fmt.Sprintf("original_file_format = $%d", len(args)+1))
			args = append(args, filter.Format)
		}
		if filter.Before != nil {
			where = append(where, fmt.Sprintf("started_at < $%d", len(args)+1))
			args = append(args, *filter.Before)
		}
		if filter.After != nil {
			where = append(where, fmt.Sprintf("started_at >= $%d", len(args)+1))
			args = append(args, *filter.After)
		}
	}
	if len(filter.BBox) > 0 {
		clause, bboxArgs := bboxActivityClause(filter.BBox, len(args)+1)
		where = append(where, clause)
		args = append(args, bboxArgs...)
	}

	query := fmt.Sprintf(
		`SELECT id FROM activities WHERE %s ORDER BY started_at DESC`,
		strings.Join(where, " AND "),
	)

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list filtered ids: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list filtered ids: %w", err)
	}
	return ids, nil
}
