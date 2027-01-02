package database

// The gateway and account export derive the same state at one database
// instant. Both must filter by o.user_id and project only their own fields.
const AgentOperationStateSQL = ` CASE WHEN a.result_status <> 'pending' THEN a.result_status
      WHEN o.access_id IS NULL THEN 'ended'
      WHEN o.expires_at <= statement_timestamp() THEN 'expired'
      ELSE 'pending' END`

const AgentOperationFromSQL = ` FROM agent_operations o JOIN agent_audit_log a ON a.id=o.audit_id AND a.user_id=o.user_id
`
