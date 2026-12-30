package database

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

type RecordingGroupOverlap struct {
	MinPercent    *float64 `json:"min_percent"`
	MaxPercent    *float64 `json:"max_percent"`
	ComparedPairs int      `json:"compared_pairs"`
	PossiblePairs int      `json:"possible_pairs"`
}

type RecordingGroupOverview struct {
	RecordingGroup
	SportQuestion *RecordingSportQuestion `json:"sport_question"`
	Recordings    []RecordingPreview      `json:"recordings"`
	Overlap       RecordingGroupOverlap   `json:"overlap"`
}

type RecordingGroupPage struct {
	Groups []RecordingGroupOverview `json:"groups"`
	Total  int                      `json:"total"`
}

// Page by trip date before collecting comparisons or drawing tracks. A
// missing primary falls back to the latest member for ordering only.
const recordingGroupOverviewSQL = `
	WITH members AS (` + ownedRecordingMembersSQL + `), page AS (
		SELECT group_id, bool_or(is_primary) AS has_primary,
		       COALESCE(max(started_at) FILTER (WHERE is_primary), max(started_at)) AS started_at,
		       count(*) OVER () AS total
		FROM members
		WHERE $4::uuid[] IS NULL OR group_id = ANY($4)
		GROUP BY group_id
		ORDER BY started_at DESC NULLS LAST, group_id
		LIMIT $2 OFFSET $3
	), visible AS MATERIALIZED (
		SELECT m.group_id, m.activity_id
		FROM members m JOIN page p ON p.group_id = m.group_id
	), comparisons AS (
		SELECT a.group_id, min(fc.overlap_percent) AS low, max(fc.overlap_percent) AS high,
		       count(fc.overlap_percent) AS compared
		FROM fusion_candidates fc
		JOIN visible a ON a.activity_id = fc.activity_id_a
		JOIN visible b ON b.activity_id = fc.activity_id_b AND b.group_id = a.group_id
		WHERE fc.user_id = $1::uuid::text AND fc.dismissed_at IS NULL
		GROUP BY a.group_id
	)
	SELECT g.id, g.user_id, CASE WHEN p.has_primary THEN g.primary_activity_id END,
	       g.sport_type, g.sub_type, g.is_electric, g.is_indoor, g.is_virtual,
	       g.created_at, g.confirmed, g.primary_choice,
	       c.low, c.high, COALESCE(c.compared, 0), p.total
	FROM page p
	JOIN recording_groups g ON g.id = p.group_id AND g.user_id = $1
	LEFT JOIN comparisons c ON c.group_id = p.group_id
	ORDER BY p.started_at DESC NULLS LAST, p.group_id`

func (db *DB) GetRecordingGroupOverview(ctx context.Context, userID string, limit, offset int) (RecordingGroupPage, error) {
	return db.recordingGroupOverview(ctx, userID, limit, offset, false)
}

func (db *DB) GetRecordingGroupsWithSportQuestions(ctx context.Context, userID string, limit, offset int) (RecordingGroupPage, error) {
	return db.recordingGroupOverview(ctx, userID, limit, offset, true)
}

func (db *DB) recordingGroupOverview(ctx context.Context, userID string, limit, offset int, questionsOnly bool) (RecordingGroupPage, error) {
	page := RecordingGroupPage{Groups: []RecordingGroupOverview{}}
	err := withUserTx(ctx, db.Pool, userID, requestReadSnapshot, func(tx pgx.Tx) error {
		var filter []string
		var questions map[string]*RecordingSportQuestion
		if questionsOnly {
			rows, err := tx.Query(ctx, recordingSportsSQL(pendingRecordingSports), userID)
			if err != nil {
				return err
			}
			questions, err = openRecordingQuestions(rows)
			if err != nil || len(questions) == 0 {
				return err
			}
			filter = slices.Collect(maps.Keys(questions))
		}
		ids, err := page.readGroups(ctx, tx, userID, limit, offset, filter)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			if questionsOnly || offset == 0 {
				page.Total = len(questions)
				return nil
			}
			// A page beyond the end has no row carrying the window count.
			return tx.QueryRow(ctx, `SELECT count(DISTINCT group_id) FROM (`+ownedRecordingMembersSQL+`) members`, userID).Scan(&page.Total)
		}
		return page.populateGroups(ctx, tx, userID, ids, questions)
	})
	return page, err
}

// A filtered page already has the questions used to select its groups.
func (page *RecordingGroupPage) populateGroups(ctx context.Context, tx pgx.Tx, userID string, ids []string, questions map[string]*RecordingSportQuestion) error {
	previews, err := recordingPreviews(ctx, tx, userID, ids, nil)
	if err != nil {
		return err
	}
	if questions == nil {
		sports, err := loadRecordingSports(ctx, tx, userID, ids)
		if err != nil {
			return err
		}
		questions = recordingQuestions(sports)
	}
	members := make(map[string][]string)
	for side, recordings := range previews {
		for _, r := range recordings {
			members[side.id] = append(members[side.id], r.ID)
		}
	}
	separations, err := recordingSeparations(ctx, tx, userID, members)
	if err != nil {
		return err
	}
	for i := range page.Groups {
		g := &page.Groups[i]
		g.Separation = separations[g.ID]
		g.SportQuestion = questions[g.ID]
		g.Recordings = previews[recordingSide{id: g.ID, group: true}]
		n := len(g.Recordings)
		g.Overlap.PossiblePairs = n * (n - 1) / 2
	}
	return nil
}

func (page *RecordingGroupPage) readGroups(ctx context.Context, tx pgx.Tx, userID string, limit, offset int, filter []string) ([]string, error) {
	rows, err := tx.Query(ctx, recordingGroupOverviewSQL, userID, limit, offset, filter)
	if err != nil {
		return nil, fmt.Errorf("query recording group overview: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var g RecordingGroupOverview
		dest := append(recordingGroupDest(&g.RecordingGroup), &g.Overlap.MinPercent,
			&g.Overlap.MaxPercent, &g.Overlap.ComparedPairs, &page.Total)
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan recording group overview: %w", err)
		}
		page.Groups = append(page.Groups, g)
		ids = append(ids, g.ID)
	}
	return ids, rows.Err()
}
