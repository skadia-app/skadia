package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type FusionCasePair struct {
	ActivityIDA    string  `json:"activity_id_a"`
	ActivityIDB    string  `json:"activity_id_b"`
	OverlapPercent float64 `json:"overlap_percent"`
}

type FusionCaseSide struct {
	GroupID    *string            `json:"group_id"`
	Recordings []RecordingPreview `json:"recordings"`
}

type FusionCaseActivity struct {
	ID            string  `json:"id"`
	Title         *string `json:"title"`
	DisplayTitle  string  `json:"display_title"`
	TitleAuto     *string `json:"title_auto,omitempty"`
	TitleIsManual bool    `json:"title_is_manual"`
}

type FusionCaseBlocker struct {
	RecordingID string              `json:"recording_id"`
	Reason      string              `json:"reason"`
	Activity    *FusionCaseActivity `json:"activity"`
}

type FusionCase struct {
	Key           string              `json:"key"`
	Kind          string              `json:"kind"`
	Blocked       bool                `json:"blocked"`
	Blockers      []FusionCaseBlocker `json:"blockers"`
	Pairs         []FusionCasePair    `json:"pairs"`
	PossiblePairs int                 `json:"possible_pairs"`
	Sides         [2]FusionCaseSide   `json:"sides"`
}

type FusionCasePage struct {
	Cases              []FusionCase `json:"cases"`
	Total              int          `json:"total"`
	SportQuestionCount int          `json:"sport_question_count"`
}

// Canonicalize the sides, not the underlying pairs. For a join the single
// recording comes first; otherwise the smaller ID does. A membership in
// another account must not turn a recording into a standalone candidate.
// Discard resolved pairs before looking up activities and their groups.
const fusionCasesSQL = `
	WITH pending AS MATERIALIZED (
		SELECT fc.activity_id_a, fc.activity_id_b, fc.overlap_percent
		FROM fusion_candidates fc
		WHERE fc.user_id = $1::uuid::text AND ` + openFusionPairSQL + `
	), open_pairs AS (
		SELECT fc.activity_id_a, fc.activity_id_b, fc.overlap_percent,
		       GREATEST(a.started_at, b.started_at) AS started_at,
		       ga.id AS group_a, gb.id AS group_b
		FROM pending fc
		JOIN activities a ON a.id = fc.activity_id_a AND a.user_id = $1::uuid
		JOIN activities b ON b.id = fc.activity_id_b AND b.user_id = a.user_id
		LEFT JOIN recording_group_members ma ON ma.activity_id = a.id
		LEFT JOIN recording_group_members mb ON mb.activity_id = b.id
		LEFT JOIN recording_groups ga ON ga.id = ma.group_id AND ga.user_id = a.user_id
		LEFT JOIN recording_groups gb ON gb.id = mb.group_id AND gb.user_id = b.user_id
		WHERE (ma.group_id IS NULL OR ga.id IS NOT NULL)
		  AND (mb.group_id IS NULL OR gb.id IS NOT NULL)
	), sides AS (
		SELECT activity_id_a, activity_id_b, overlap_percent, started_at,
		       CASE WHEN group_a IS NULL AND group_b IS NULL THEN 'pair'
		            WHEN group_a IS NOT NULL AND group_b IS NOT NULL THEN 'merge'
		            ELSE 'join' END AS kind,
		       CASE WHEN group_a IS NULL AND group_b IS NOT NULL THEN activity_id_a
		            WHEN group_b IS NULL AND group_a IS NOT NULL THEN activity_id_b
		            ELSE LEAST(COALESCE(group_a, activity_id_a), COALESCE(group_b, activity_id_b)) END AS first_id,
		       COALESCE(GREATEST(group_a, group_b), GREATEST(activity_id_a, activity_id_b)) AS second_id
		FROM open_pairs
	)
	SELECT kind, first_id, second_id, max(overlap_percent) AS best, max(started_at) AS latest,
	       json_agg(json_build_object('activity_id_a', activity_id_a, 'activity_id_b', activity_id_b,
	                 'overlap_percent', overlap_percent) ORDER BY activity_id_a, activity_id_b) AS pairs
	FROM sides GROUP BY kind, first_id, second_id`

// A join only checks the new recording. A merge checks every member of
// both groups for multisport legs, including those without a comparison.
// Fusion sources already in a group can stay there.
// Keep a blocker even if its target is not visible. A source may supply
// several fields to the same fusion, so list each result only once. Titles
// and links are read for the returned page only.
var fusionCasePageSQL = `
	WITH page AS (
		SELECT cases.*, count(*) OVER () AS total, blocked.ids, blocked.leg_parents
		FROM (` + fusionCasesSQL + `) cases
		CROSS JOIN LATERAL (
			SELECT array_agg(id) AS ids, array_agg(leg_parent) AS leg_parents FROM (
				SELECT a.id, a.parent_id AS leg_parent
				FROM recording_group_members m
				JOIN recording_groups g ON g.id = m.group_id AND g.user_id = $1
				JOIN activities a ON a.id = m.activity_id AND a.user_id = g.user_id
				WHERE kind = 'merge' AND m.group_id IN (first_id, second_id)
				  AND ` + multisportParentIDSQL + ` IS NOT NULL
				UNION ALL
				SELECT a.id, ` + multisportParentIDSQL + `::uuid AS leg_parent
				FROM activities a
				WHERE kind <> 'merge' AND a.user_id = $1
				  AND (a.id = first_id OR (kind = 'pair' AND a.id = second_id))
				  AND ` + ungroupableActivitySQL + `
			) members
		) blocked
		ORDER BY blocked.ids IS NOT NULL, best DESC, latest DESC NULLS LAST, kind, first_id, second_id
		LIMIT $2
	)
	SELECT kind, first_id, second_id, pairs, total, COALESCE(blockers, '[]'::json)
	FROM page CROSS JOIN LATERAL (
		SELECT json_agg(json_build_object(
			'recording_id', blocked.id,
			'reason', CASE WHEN blocked.leg_parent IS NOT NULL THEN 'multisport_leg' ELSE 'fusion_source' END,
			'activity', CASE WHEN target.id IS NOT NULL THEN json_build_object(
				'id', target.id, 'title', target.title, 'display_title', ` + ActivityDisplayTitleSQL("target") + `,
				'title_auto', target.title_auto, 'title_is_manual', target.title_is_manual)
			END
		) ORDER BY blocked.id, target.id) AS blockers
		FROM unnest(ids, leg_parents) AS blocked(id, leg_parent)
		LEFT JOIN LATERAL (
			SELECT DISTINCT f.merged_id FROM activity_fusion_memberships f
			WHERE blocked.leg_parent IS NULL AND f.source_id = blocked.id AND f.user_id = $1
		) fusion ON true
		LEFT JOIN activities target ON target.id = COALESCE(blocked.leg_parent, fusion.merged_id)
			AND target.user_id = $1
	) details
	ORDER BY ids IS NOT NULL, best DESC, latest DESC NULLS LAST, kind, first_id, second_id`

// GetFusionCases batches the two independent counts even when no previews
// are requested. The previews share the same snapshot as the decisions.
func (db *DB) GetFusionCases(ctx context.Context, userID string, limit int) (FusionCasePage, error) {
	page := FusionCasePage{Cases: []FusionCase{}}
	err := withUserTx(ctx, db.Pool, userID, requestReadSnapshot, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(recordingSportsSQL(pendingRecordingSports), userID).Query(page.countSportQuestions)
		var sides [][2]recordingSide
		if limit == 0 {
			batch.Queue(`SELECT count(*) FROM (`+fusionCasesSQL+`) cases`, userID).QueryRow(func(row pgx.Row) error {
				return row.Scan(&page.Total)
			})
		} else {
			batch.Queue(fusionCasePageSQL, userID, limit).Query(func(rows pgx.Rows) error {
				var err error
				sides, err = page.scanCases(rows)
				return err
			})
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil || len(page.Cases) == 0 {
			return err
		}
		return page.loadRecordings(ctx, tx, userID, sides)
	})
	return page, err
}

func (page *FusionCasePage) scanCases(rows pgx.Rows) ([][2]recordingSide, error) {
	var sides [][2]recordingSide
	for rows.Next() {
		var c FusionCase
		var first, second string
		if err := rows.Scan(&c.Kind, &first, &second, &c.Pairs, &page.Total, &c.Blockers); err != nil {
			return nil, fmt.Errorf("scan fusion case: %w", err)
		}
		c.Blocked = len(c.Blockers) > 0
		c.Key = c.Kind + ":" + first + ":" + second
		sides = append(sides, [2]recordingSide{
			{id: first, group: c.Kind == "merge"},
			{id: second, group: c.Kind != "pair"},
		})
		page.Cases = append(page.Cases, c)
	}
	return sides, rows.Err()
}

// Load each recording once even when it occurs in several decisions.
func (page *FusionCasePage) loadRecordings(ctx context.Context, tx pgx.Tx, userID string, sides [][2]recordingSide) error {
	var groups, singles []string
	for _, pair := range sides {
		for _, side := range pair {
			if side.group {
				groups = append(groups, side.id)
			} else {
				singles = append(singles, side.id)
			}
		}
	}
	all, err := recordingPreviews(ctx, tx, userID, groups, singles)
	if err != nil {
		return err
	}
	for i, pair := range sides {
		c := &page.Cases[i]
		for j, side := range pair {
			if side.group {
				c.Sides[j].GroupID = &side.id
			}
			c.Sides[j].Recordings = all[side]
		}
		c.PossiblePairs = len(c.Sides[0].Recordings) * len(c.Sides[1].Recordings)
	}
	return nil
}
