package database

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func nullableJSONB(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	return trimmed
}

// CreateSession creates a new chat session for the given user.
func (db *DB) CreateSession(ctx context.Context, userID string) (*model.ChatSession, error) {
	var s model.ChatSession
	err := db.Pool.QueryRow(ctx,
		`INSERT INTO chat_sessions (user_id) VALUES ($1)
		 RETURNING id, user_id, title, created_at, updated_at`,
		userID,
	).Scan(&s.ID, &s.UserID, &s.Title, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("create chat session: %w", err)
	}
	return &s, nil
}

// GetSession returns a chat session by ID, verifying ownership.
func (db *DB) GetSession(ctx context.Context, sessionID, userID string) (*model.ChatSession, error) {
	var s model.ChatSession
	err := db.Pool.QueryRow(ctx,
		`SELECT id, user_id, title, created_at, updated_at
		 FROM chat_sessions WHERE id = $1 AND user_id = $2`,
		sessionID, userID,
	).Scan(&s.ID, &s.UserID, &s.Title, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("get chat session: %w", err)
	}
	return &s, nil
}

// ListSessions returns the 50 most recently updated sessions for a user.
func (db *DB) ListSessions(ctx context.Context, userID string) ([]*model.ChatSession, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, user_id, title, created_at, updated_at
		 FROM chat_sessions WHERE user_id = $1
		 ORDER BY updated_at DESC LIMIT 50`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list chat sessions: %w", err)
	}
	defer rows.Close()

	var sessions []*model.ChatSession
	for rows.Next() {
		var s model.ChatSession
		if err := rows.Scan(&s.ID, &s.UserID, &s.Title, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan chat session: %w", err)
		}
		sessions = append(sessions, &s)
	}
	return sessions, rows.Err()
}

// LockChatSession keeps the session alive until the confirmation transition commits.
func LockChatSession(ctx context.Context, tx pgx.Tx, sessionID, userID string) error {
	var present bool
	return tx.QueryRow(ctx, "SELECT true FROM chat_sessions WHERE id=$1 AND user_id=$2 FOR KEY SHARE", sessionID, userID).Scan(&present)
}

func (db *DB) DeleteSession(ctx context.Context, sessionID, userID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var present bool
		err := tx.QueryRow(ctx, "SELECT true FROM chat_sessions WHERE id=$1 AND user_id=$2 FOR UPDATE", sessionID, userID).Scan(&present)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "DELETE FROM agent_confirmations WHERE session_id=$1 AND user_id=$2", sessionID, userID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM chat_sessions WHERE id=$1 AND user_id=$2", sessionID, userID)
		return err
	})
}

// CreateMessage persists a chat message and returns the stored record.
// It also touches the parent session's updated_at timestamp.
func (db *DB) CreateMessage(ctx context.Context, msg *model.ChatMessage) (*model.ChatMessage, error) {
	var m model.ChatMessage
	err := db.Pool.QueryRow(ctx,
		`INSERT INTO chat_messages (session_id, role, content, tool_calls, sources, metadata, is_error)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 RETURNING id, session_id, role, content, tool_calls, sources, metadata, is_error, created_at`,
		msg.SessionID,
		msg.Role,
		msg.Content,
		nullableJSONB(msg.ToolCalls),
		nullableJSONB(msg.Sources),
		nullableJSONB(msg.Metadata),
		msg.IsError,
	).Scan(&m.ID, &m.SessionID, &m.Role, &m.Content, &m.ToolCalls, &m.Sources, &m.Metadata, &m.IsError, &m.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("create chat message: %w", err)
	}
	// Best-effort touch on parent session
	_, _ = db.Pool.Exec(ctx,
		`UPDATE chat_sessions SET updated_at = updated_at WHERE id = $1`,
		msg.SessionID,
	)
	return &m, nil
}

// GetMessages returns up to limit messages for a session, ordered oldest-first.
func (db *DB) GetMessages(ctx context.Context, sessionID string, limit int) ([]*model.ChatMessage, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, session_id, role, content, tool_calls, sources, metadata, is_error, created_at
		 FROM chat_messages WHERE session_id = $1
		 ORDER BY created_at ASC LIMIT $2`,
		sessionID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("get chat messages: %w", err)
	}
	defer rows.Close()

	var messages []*model.ChatMessage
	for rows.Next() {
		var m model.ChatMessage
		if err := rows.Scan(
			&m.ID, &m.SessionID, &m.Role, &m.Content,
			&m.ToolCalls, &m.Sources, &m.Metadata, &m.IsError, &m.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan chat message: %w", err)
		}
		messages = append(messages, &m)
	}
	return messages, rows.Err()
}

// GetRecentMessages returns the most recent limit messages for a session,
// ordered chronologically (oldest-first within the returned window).
func (db *DB) GetRecentMessages(ctx context.Context, sessionID string, limit int) ([]*model.ChatMessage, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.Pool.Query(ctx,
		`SELECT id, session_id, role, content, tool_calls, sources, metadata, is_error, created_at
		 FROM (
			SELECT id, session_id, role, content, tool_calls, sources, metadata, is_error, created_at
			FROM chat_messages
			WHERE session_id = $1
			ORDER BY created_at DESC, id DESC
			LIMIT $2
		 ) recent
		 ORDER BY created_at ASC, id ASC`,
		sessionID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("get recent chat messages: %w", err)
	}
	defer rows.Close()

	var messages []*model.ChatMessage
	for rows.Next() {
		var m model.ChatMessage
		if err := rows.Scan(
			&m.ID, &m.SessionID, &m.Role, &m.Content,
			&m.ToolCalls, &m.Sources, &m.Metadata, &m.IsError, &m.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan recent chat message: %w", err)
		}
		messages = append(messages, &m)
	}
	return messages, rows.Err()
}

// GetSessionToolCalls returns the stored tool calls of every message of a
// session, one entry per message, without the results of the calls.
func (db *DB) GetSessionToolCalls(ctx context.Context, sessionID string) ([]json.RawMessage, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT CASE WHEN jsonb_typeof(tool_calls) = 'array' THEN (
			SELECT COALESCE(jsonb_agg(CASE WHEN jsonb_typeof(c) = 'object' THEN c - 'result' - 'model_result' ELSE c END), '[]'::jsonb)
			FROM jsonb_array_elements(tool_calls) c
		 ) ELSE tool_calls END
		 FROM chat_messages
		 WHERE session_id = $1 AND tool_calls IS NOT NULL
		 ORDER BY created_at, id`,
		sessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("get tool calls of chat session: %w", err)
	}
	calls, err := pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
	if err != nil {
		return nil, fmt.Errorf("read tool calls of chat session: %w", err)
	}
	return calls, nil
}

// UpdateSessionTitle sets the title of a chat session.
func (db *DB) UpdateSessionTitle(ctx context.Context, sessionID, title string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE chat_sessions SET title = $2 WHERE id = $1`,
		sessionID, title,
	)
	if err != nil {
		return fmt.Errorf("update session title: %w", err)
	}
	return nil
}
