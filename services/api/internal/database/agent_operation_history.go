package database

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The gateway and account export derive the same state at one database
// instant. Both must filter by o.user_id and project only their own fields.
const AgentOperationStateSQL = ` CASE WHEN a.result_status <> 'pending' THEN a.result_status
      WHEN o.access_id IS NULL THEN 'ended'
      WHEN o.expires_at <= statement_timestamp() THEN 'expired'
      ELSE 'pending' END`

const AgentOperationFromSQL = ` FROM agent_operations o JOIN agent_audit_log a ON a.id=o.audit_id AND a.user_id=o.user_id
`

// AgentOperationAccess is an access with changes in the history. Name is the
// present one. Of an access that has ended, it is the one it had when it last
// sent a change.
type AgentOperationAccess struct {
	ID, Name string
	Ended    bool
}

// AgentOperationAccesses returns every access that ever sent a change, those
// that still exist first.
func (db *DB) AgentOperationAccesses(ctx context.Context, userID string) ([]AgentOperationAccess, error) {
	var accesses []AgentOperationAccess
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
 SELECT id, name, ended FROM (
  SELECT DISTINCT ON (a.session_id) a.session_id::text AS id, COALESCE(n.name, o.access_name) AS name, n.id IS NULL AS ended`+AgentOperationFromSQL+`
  LEFT JOIN agent_accesses n ON n.id=a.session_id AND n.user_id=o.user_id AND n.kind='external'
  WHERE o.user_id=$1
  ORDER BY a.session_id, a.id DESC) sent
 ORDER BY ended, lower(name), id`, userID)
		if err != nil {
			return err
		}
		accesses, err = pgx.CollectRows(rows, pgx.RowToStructByPos[AgentOperationAccess])
		return err
	})
	return accesses, err
}
