package database

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// activityPartsSQL lists the direct parts of the activity whole, for the account
// in $1: the legs of a multisport activity and the sources of a merged one.
// Sources of older merges are linked like legs, others only by membership, with
// one entry per field, so a part can be listed more than once.
func activityPartsSQL(whole string) string {
	return `LATERAL (
				SELECT leg.id FROM activities leg WHERE leg.user_id = $1 AND leg.parent_id = ` + whole + `
				UNION ALL
				SELECT source.id FROM activity_fusion_memberships m JOIN activities source ON source.id = m.source_id
				WHERE m.user_id = $1 AND source.user_id = $1 AND m.merged_id = ` + whole + `)`
}

// ActivityPartIDs returns the direct parts of an activity, each once.
func ActivityPartIDs(ctx context.Context, q Querier, userID, id string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT part.id::text FROM `+activityPartsSQL("$2::uuid")+` part`, userID, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
