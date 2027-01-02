package database

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ImportPage counts the whole source and lists entries other than created
// after a stable, exclusive cursor. Both reflect the same snapshot.
func ImportPage(ctx context.Context, q Querier, userID string, kind ImportKind, source ImportSource, after string, limit int) (map[ImportState]int, int, []ImportStatus, error) {
	rows, err := q.Query(ctx, `WITH states AS (
   SELECT o.external_id, `+importStateSQL+` AS state, COALESCE(o.end_detail,'') AS detail,o.notes, COALESCE(t.id::text, '') AS target, COALESCE(o.similar_id::text, '') AS similar_id
   FROM agent_import_origins o `+importTargetsSQL+`
   WHERE o.user_id=$1 AND o.kind=$2 AND o.source=$3
 )
 SELECT count(*),state,'','',ARRAY[]::text[],'','',count(*) FILTER (WHERE cardinality(notes)>0) FROM states GROUP BY state
 UNION ALL
 (SELECT 0,state,external_id,detail,notes,target,similar_id,0 FROM states
 WHERE state <> 'created' AND external_id > $4 ORDER BY external_id LIMIT $5)
 ORDER BY 3`, userID, kind, source, after, limit)
	if err != nil {
		return nil, 0, nil, err
	}
	counts := map[ImportState]int{}
	entries := []ImportStatus{}
	var n, noted, createdWithNotes int
	var s ImportStatus
	_, err = pgx.ForEachRow(rows, []any{&n, &s.State, &s.ExternalID, &s.Detail, &s.Notes, &s.TargetID, &s.SimilarID, &noted}, func() error {
		if n > 0 {
			counts[s.State] = n
			if s.State == ImportCreated {
				createdWithNotes = noted
			}
		} else {
			entries = append(entries, s)
			s.Notes = nil
		}
		return nil
	})
	return counts, createdWithNotes, entries, err
}
