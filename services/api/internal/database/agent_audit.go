package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type AgentAuditRow struct {
	ID           int64
	UserID       string
	SessionID    string
	ToolCallID   string
	ToolName     string
	Args         json.RawMessage
	ResultStatus string
	ResultDetail json.RawMessage
	RequestedAt  time.Time
	CompletedAt  *time.Time
}

// CanonicalUUID returns the lower-case hyphenated spelling of a UUID, so that
// every spelling of one ID names the same lock and the same receiver. Other
// text is returned as it is.
func CanonicalUUID(id string) string {
	if v, err := uuid.Parse(id); err == nil {
		return v.String()
	}
	return id
}

const OperationCallPrefix = "operation:"

var operationCall = regexp.MustCompile("^" + OperationCallPrefix + "[0-9a-f]{64}$")

func IsOperationCall(id string) bool { return operationCall.MatchString(id) }

var ErrPurgeInProgress = errors.New("account removal in progress")

// BeginAuditSlot opens an account transaction. Callers that arbitrate a
// claim or a pending decision keep the slot locked until the transaction ends.
func (db *DB) BeginAuditSlot(ctx context.Context, userID, sessionID, toolCallID string, lock bool) (pgx.Tx, error) {
	tx, err := beginUserTx(ctx, db.Pool, userID, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	if lock {
		if IsOperationCall(toolCallID) {
			held, err := TrySharePurgeLockTx(ctx, tx, CanonicalUUID(userID))
			if err != nil || !held {
				_ = tx.Rollback(context.WithoutCancel(ctx))
				if err == nil {
					err = ErrPurgeInProgress
				}
				return nil, err
			}
		}
		key := CanonicalUUID(userID) + ":" + CanonicalUUID(sessionID) + ":" + toolCallID
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", key); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("lock audit slot: %w", err)
		}
	}
	return tx, nil
}

func (db *DB) ClaimAuditSlot(ctx context.Context, tx pgx.Tx, row AgentAuditRow) (bool, *AgentAuditRow, error) {
	if tx == nil {
		return false, nil, fmt.Errorf("ClaimAuditSlot requires tx")
	}
	if len(row.Args) == 0 {
		row.Args = json.RawMessage(`{}`)
	}
	if row.ResultStatus == "" {
		row.ResultStatus = "pending"
	}

	inserted, err := scanAgentAuditRow(tx.QueryRow(ctx, `
		INSERT INTO agent_audit_log (user_id, session_id, tool_call_id, tool_name, args, result_status, result_detail)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7::jsonb)
		ON CONFLICT (user_id, session_id, tool_call_id) DO NOTHING
		RETURNING id, user_id::text, session_id::text, tool_call_id, tool_name, args, result_status,
		          result_detail, requested_at, completed_at
	`, row.UserID, row.SessionID, row.ToolCallID, row.ToolName, row.Args, row.ResultStatus, nullableJSONB(row.ResultDetail)))
	if err == nil {
		return true, inserted, nil
	}
	if err != pgx.ErrNoRows {
		return false, nil, err
	}

	existing, err := db.AuditSlotRow(ctx, tx, row.UserID, row.SessionID, row.ToolCallID)
	if err == nil && existing == nil {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return false, nil, err
	}
	return false, existing, nil
}

// CompleteAudit stores the outcome with the time at which it is saved, not the
// start of the transaction, which can lie before a wait for a lock.
func (db *DB) CompleteAudit(ctx context.Context, tx pgx.Tx, id int64, status string, detail json.RawMessage) error {
	if tx == nil {
		return fmt.Errorf("CompleteAudit requires tx")
	}
	var detailArg any
	if len(detail) > 0 {
		detailArg = detail
	}
	tag, err := tx.Exec(ctx, `
		UPDATE agent_audit_log
		SET result_status = $2,
		    result_detail = $3::jsonb,
		    completed_at = clock_timestamp()
		WHERE id = $1
		  AND user_id = current_setting('app.current_user_id', true)::uuid
		  AND result_status = 'pending'
	`, id, status, detailArg)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// CompletePendingAuditWithSource completes a pending audit row and records
// how its confirmation was given (agent_audit_log.confirmation_source). An
// empty source stores NULL.
func (db *DB) CompletePendingAuditWithSource(ctx context.Context, tx pgx.Tx, id int64, status, source string, detail json.RawMessage) error {
	if tx == nil {
		return fmt.Errorf("CompletePendingAudit requires tx")
	}
	var detailArg any
	if len(detail) > 0 {
		detailArg = detail
	}
	var sourceArg any
	if source != "" {
		sourceArg = source
	}
	tag, err := tx.Exec(ctx, `
		UPDATE agent_audit_log
		SET result_status = $2,
		    result_detail = $3::jsonb,
		    confirmation_source = $4,
		    completed_at = clock_timestamp()
		WHERE id = $1
		  AND result_status = 'pending'
	`, id, status, detailArg, sourceArg)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// AuditSlotRow reads the entry of a call, or nil when the slot is free. With
// the slot locked by BeginAuditSlot the answer holds until tx ends.
func (db *DB) AuditSlotRow(ctx context.Context, tx pgx.Tx, userID, sessionID, toolCallID string) (*AgentAuditRow, error) {
	row, err := scanAgentAuditRow(tx.QueryRow(ctx, `
		SELECT id, user_id::text, session_id::text, tool_call_id, tool_name, args, result_status,
		       result_detail, requested_at, completed_at
		FROM agent_audit_log
		WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3
	`, userID, sessionID, toolCallID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

// FinishedToolCall reads the entry of a call that ended successfully, or nil.
// Account, session and tool have to match as well as the ID.
func FinishedToolCall(ctx context.Context, q Querier, id int64, userID, sessionID, tool string) (*AgentAuditRow, error) {
	row, err := scanAgentAuditRow(q.QueryRow(ctx, `
		SELECT id, user_id::text, session_id::text, tool_call_id, tool_name, args, result_status,
		       result_detail, requested_at, completed_at
		FROM agent_audit_log
		WHERE id = $1 AND user_id = $2 AND session_id = $3 AND tool_name = $4 AND result_status = 'executed'
	`, id, userID, sessionID, tool))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

// Clock reads the current time of the database, also within a transaction
// that waited for a lock.
func Clock(ctx context.Context, q Querier) (time.Time, error) {
	var now time.Time
	err := q.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	return now, err
}

func scanAgentAuditRow(row pgx.Row) (*AgentAuditRow, error) {
	var r AgentAuditRow
	if err := row.Scan(
		&r.ID,
		&r.UserID,
		&r.SessionID,
		&r.ToolCallID,
		&r.ToolName,
		&r.Args,
		&r.ResultStatus,
		&r.ResultDetail,
		&r.RequestedAt,
		&r.CompletedAt,
	); err != nil {
		return nil, err
	}
	return &r, nil
}
