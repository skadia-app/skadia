package database

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// CreateNotification inserts a new notification for a user.
func (db *DB) CreateNotification(ctx context.Context, userID, category, title, body string) error {
	_, err := db.Pool.Exec(ctx,
		"INSERT INTO notifications (user_id, category, title, body) VALUES ($1, $2, $3, $4)",
		userID, category, title, body,
	)
	if err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	return nil
}

// CreateNotificationWithData inserts a notification with structured UI metadata.
func (db *DB) CreateNotificationWithData(ctx context.Context, userID, category, title, body string, data map[string]any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal notification data: %w", err)
	}
	_, err = db.Pool.Exec(ctx,
		"INSERT INTO notifications (user_id, category, title, body, data) VALUES ($1, $2, $3, $4, $5)",
		userID, category, title, body, payload,
	)
	if err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	return nil
}

func structuredNotificationData(messageKey string, params map[string]any) map[string]any {
	if params == nil {
		params = map[string]any{}
	}
	return map[string]any{
		"key":            messageKey,
		"message_key":    messageKey,
		"params":         params,
		"message_params": params,
	}
}

// CreateNotificationKeyed inserts a notification with a stable frontend message key.
func (db *DB) CreateNotificationKeyed(ctx context.Context, userID, category, title, body, messageKey string, params map[string]any) error {
	return db.CreateNotificationWithData(ctx, userID, category, title, body, structuredNotificationData(messageKey, params))
}

// notificationExecer is what NotifyAdminsKeyed needs of a pool or a
// transaction.
type notificationExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// NotifyAdminsKeyed creates the same keyed notification (CreateNotificationKeyed)
// for every active admin (users.is_admin AND deleted_at IS NULL) in one
// statement and returns how many it created. Unlike the system failure
// notifications it is not deduplicated: each call reports its own event. q
// may be a transaction, so that the notification is stored together with the
// change it reports.
func NotifyAdminsKeyed(ctx context.Context, q notificationExecer, category, title, body, messageKey string, params map[string]any) (int, error) {
	payload, err := json.Marshal(structuredNotificationData(messageKey, params))
	if err != nil {
		return 0, fmt.Errorf("marshal notification data: %w", err)
	}
	tag, err := q.Exec(ctx, `
		INSERT INTO notifications (user_id, category, title, body, data)
		SELECT id, $1, $2, $3, $4 FROM users WHERE is_admin AND deleted_at IS NULL`,
		category, title, body, payload)
	if err != nil {
		return 0, fmt.Errorf("notify admins: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// NotifyUserKeyed creates one keyed notification (CreateNotificationKeyed)
// for userID through q, which may be a transaction, so that the
// notification is stored together with the change it reports.
func NotifyUserKeyed(ctx context.Context, q notificationExecer, userID, category, title, body, messageKey string, params map[string]any) error {
	payload, err := json.Marshal(structuredNotificationData(messageKey, params))
	if err != nil {
		return fmt.Errorf("marshal notification data: %w", err)
	}
	if _, err := q.Exec(ctx,
		"INSERT INTO notifications (user_id, category, title, body, data) VALUES ($1, $2, $3, $4, $5)",
		userID, category, title, body, payload); err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	return nil
}

// ListNotifications returns up to limit recent notifications for a user, newest first.
func (db *DB) ListNotifications(ctx context.Context, userID string, limit int) ([]model.Notification, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT id, user_id, category, title, body, COALESCE(data, '{}'::jsonb), read, created_at
		FROM notifications
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2
	`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()

	var results []model.Notification
	for rows.Next() {
		var n model.Notification
		var data []byte
		if err := rows.Scan(&n.ID, &n.UserID, &n.Category, &n.Title, &n.Body, &data, &n.Read, &n.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan notification: %w", err)
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &n.Data); err != nil {
				return nil, fmt.Errorf("unmarshal notification data: %w", err)
			}
		}
		results = append(results, n)
	}
	return results, rows.Err()
}

// GetUnreadCount returns the number of unread notifications for a user.
func (db *DB) GetUnreadCount(ctx context.Context, userID string) (int, error) {
	counts, err := db.UnreadCounts(ctx, []string{userID})
	return counts[userID], err
}

// UnreadCounts returns GetUnreadCount of several users. Users without unread
// notifications are missing from the result.
func (db *DB) UnreadCounts(ctx context.Context, userIDs []string) (map[string]int, error) {
	counts, err := db.countByUser(ctx,
		"SELECT user_id::text, COUNT(*) FROM notifications WHERE user_id = ANY($1::uuid[]) AND NOT read GROUP BY user_id", userIDs)
	if err != nil {
		return nil, fmt.Errorf("get unread count: %w", err)
	}
	return counts, nil
}

// MarkRead marks a single notification as read, checking ownership.
func (db *DB) MarkRead(ctx context.Context, notifID, userID string) error {
	tag, err := db.Pool.Exec(ctx,
		"UPDATE notifications SET read = true WHERE id = $1 AND user_id = $2",
		notifID, userID,
	)
	if err != nil {
		return fmt.Errorf("mark read: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// MarkAllRead marks all unread notifications as read for a user.
func (db *DB) MarkAllRead(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		"UPDATE notifications SET read = true WHERE user_id = $1 AND NOT read",
		userID,
	)
	if err != nil {
		return fmt.Errorf("mark all read: %w", err)
	}
	return nil
}

// DeleteNotification deletes one notification after checking ownership.
func (db *DB) DeleteNotification(ctx context.Context, notifID, userID string) error {
	tag, err := db.Pool.Exec(ctx,
		"DELETE FROM notifications WHERE id = $1 AND user_id = $2",
		notifID, userID,
	)
	if err != nil {
		return fmt.Errorf("delete notification: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// DeleteAllNotifications deletes all notifications for a user.
func (db *DB) DeleteAllNotifications(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		"DELETE FROM notifications WHERE user_id = $1",
		userID,
	)
	if err != nil {
		return fmt.Errorf("delete all notifications: %w", err)
	}
	return nil
}
