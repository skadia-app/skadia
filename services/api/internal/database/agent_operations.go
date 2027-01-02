package database

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// AgentOperation is the account's record. Only the tool gateway may return
// parts of it to the originating program.
type AgentOperation struct {
	ID                                               int64
	AccessID, AccessName, RequestID, ToolName, State string
	RequestedAt, ExpiresAt                           time.Time
	CompletedAt                                      *time.Time
	AccessEnded, NeedsApproval                       bool
	Summary                                          string
	Params, Preview                                  json.RawMessage
	PreviewHash                                      string
	Fingerprint                                      string
	Scopes                                           []string
	Request, Result                                  json.RawMessage
}

type OperationFilter struct {
	AccessID, CallID string
	ID, Before       int64
	Pending          bool
	Limit            int
}

// Use one database instant for the whole page, including its pending filter.
// The original access is the audit session, even after the access ends.
const operationRows = `
 SELECT a.id, a.session_id::text, o.access_name, o.request_id, a.tool_name,
 ` + AgentOperationStateSQL + ` AS state,
 a.requested_at, o.expires_at, o.needs_approval, o.summary, o.summary_params,
 o.preview, COALESCE(o.preview_hash,''), o.fingerprint, o.read_scopes,
 o.request, a.result_detail, a.completed_at, o.access_id IS NULL AS access_ended` + AgentOperationFromSQL + `
 WHERE o.user_id=$1 AND ($2::uuid IS NULL OR a.session_id=$2)
 AND ($3::text='' OR a.tool_call_id=$3) AND ($4::bigint=0 OR a.id=$4)
 AND ($5::bigint=0 OR a.id<$5)`

const pendingOperationRows = operationRows + ` AND o.has_request`

func AgentOperationsTx(ctx context.Context, tx pgx.Tx, user string, f OperationFilter) ([]AgentOperation, error) {
	var access any
	if f.AccessID != "" {
		access = f.AccessID
	}
	query := operationRows
	if f.Pending {
		query = `SELECT * FROM (` + pendingOperationRows + `) operations WHERE state='pending'`
	}
	rows, err := tx.Query(ctx, query+` ORDER BY id DESC LIMIT $6`, user, access, f.CallID, f.ID, f.Before, f.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AgentOperation, error) {
		var o AgentOperation
		var request []byte
		err := row.Scan(&o.ID, &o.AccessID, &o.AccessName, &o.RequestID, &o.ToolName, &o.State, &o.RequestedAt, &o.ExpiresAt, &o.NeedsApproval, &o.Summary, &o.Params, &o.Preview, &o.PreviewHash, &o.Fingerprint, &o.Scopes, &request, &o.Result, &o.CompletedAt, &o.AccessEnded)
		if o.State == "pending" {
			o.Request = request
		} else {
			o.Preview = nil
			o.PreviewHash = ""
		}
		return o, err
	})
}

var ErrPendingOperationLimit = errors.New("too many pending changes")

// SaveAgentOperationTx takes the reference to the access after tool execution.
// Its foreign key serializes publication with ending the access.
func SaveAgentOperationTx(ctx context.Context, tx pgx.Tx, user string, o AgentOperation) error {
	if o.NeedsApproval {
		var full bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM (`+pendingOperationRows+`) operations WHERE state='pending' OFFSET 49)`, user, o.AccessID, "", 0, 0).Scan(&full); err != nil {
			return err
		}
		if full {
			return ErrPendingOperationLimit
		}
	}
	tag, err := tx.Exec(ctx, `INSERT INTO agent_operations
 (audit_id,user_id,access_id,access_name,request_id,fingerprint,read_scopes,needs_approval,summary,summary_params,expires_at,request,preview,preview_hash)
 SELECT $1,user_id,id,name,$4,$5,$6,$7,$8,$9,statement_timestamp()+interval '720 hours',$10,$11,NULLIF($12,'')
 FROM agent_accesses WHERE user_id=$2 AND id=$3 AND kind='external' FOR KEY SHARE`, o.ID, user, o.AccessID, o.RequestID, o.Fingerprint, o.Scopes, o.NeedsApproval, o.Summary, o.Params, []byte(o.Request), o.Preview, o.PreviewHash)
	return checkOperationSaved(tag.RowsAffected(), err)
}

// Updating the owned row at the end lets revocation win during execution.
// A missing access rolls back the entire change.
func UpdateAgentOperationTx(ctx context.Context, tx pgx.Tx, user string, o AgentOperation) error {
	tag, err := tx.Exec(ctx, `UPDATE agent_operations SET summary=$4,summary_params=$5,
 read_scopes=$6,preview=$7,preview_hash=NULLIF($8,'')
 WHERE user_id=$1 AND audit_id=$2 AND access_id=$3`, user, o.ID, o.AccessID, o.Summary, o.Params, o.Scopes, o.Preview, o.PreviewHash)
	return checkOperationSaved(tag.RowsAffected(), err)
}

func checkOperationSaved(n int64, err error) error {
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrAccessNotFound
	}
	return nil
}

// NotifyOperationWaitingTx tells the user that an access waits for a decision.
// An unread notice of the access says so already. Concurrent calls wait here
// for each other, so it comes last in a transaction.
func NotifyOperationWaitingTx(ctx context.Context, tx pgx.Tx, user string, o AgentOperation) error {
	payload, err := json.Marshal(structuredNotificationData("notifications.agent.changeWaiting",
		map[string]any{"access": o.AccessName, "access_id": o.AccessID}))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO notifications (user_id, category, title, body, data)
 VALUES ($1, 'agent', $2, '', $3)
 ON CONFLICT (user_id, (data #>> '{params,access_id}')) WHERE category = 'agent' AND NOT read DO NOTHING`,
		user, o.AccessName+": change awaits your approval", payload)
	return err
}
