package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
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
	var tag pgconn.CommandTag
	insert := func(part context.Context) error {
		var execErr error
		tag, execErr = q.Exec(part, `
		INSERT INTO notifications (user_id, category, title, body, data)
		SELECT id, $1, $2, $3, $4 FROM users WHERE is_admin AND deleted_at IS NULL`,
			category, title, body, payload)
		return execErr
	}
	if tx, ok := q.(pgx.Tx); ok {
		err = dbaccount.InSystem(ctx, tx, dbaccount.Admin, insert)
	} else {
		err = insert(dbaccount.System(ctx, dbaccount.Admin))
	}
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
	var results []model.Notification
	err := db.withRequestTxOptions(ctx, userID, pgx.TxOptions{AccessMode: pgx.ReadOnly}, "", func(tx pgx.Tx, accountID string) error {
		rows, err := tx.Query(ctx, `
		SELECT id, user_id, category, title, body, COALESCE(data, '{}'::jsonb), read, created_at
		FROM notifications
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2
	`, accountID, limit)
		if err != nil {
			return fmt.Errorf("list notifications: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var n model.Notification
			var data []byte
			if err := rows.Scan(&n.ID, &n.UserID, &n.Category, &n.Title, &n.Body, &data, &n.Read, &n.CreatedAt); err != nil {
				return fmt.Errorf("scan notification: %w", err)
			}
			if len(data) > 0 {
				if err := json.Unmarshal(data, &n.Data); err != nil {
					return fmt.Errorf("unmarshal notification data: %w", err)
				}
			}
			results = append(results, n)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// GetUnreadCount returns the number of unread notifications for a user.
func (db *DB) GetUnreadCount(ctx context.Context, userID string) (int, error) {
	return db.unreadCountOn(ctx, db.Pool, userID)
}

func (db *DB) unreadCountOn(ctx context.Context, on requestConn, userID string) (int, error) {
	var count int
	err := db.withRequestActivityScope(ctx, on, userID, pgx.TxOptions{AccessMode: pgx.ReadOnly}, requestActivityScope{}, func(tx pgx.Tx, accountID string) error {
		return tx.QueryRow(ctx,
			"SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND NOT read",
			accountID,
		).Scan(&count)
	})
	if err != nil {
		return 0, fmt.Errorf("get unread count: %w", err)
	}
	return count, nil
}

// accountCountWorkers bounds the pool usage of a shared stream probe.
// Counts stay account-bound; multiple tabs for an account share one result.
const accountCountWorkers = 4

// unreadCountTimeout bounds the count of the notifications of one account.
const unreadCountTimeout = 2 * time.Second

// AccountCounts are the counters that the job display shows for one account.
// A counter that could not be read is nil.
type AccountCounts struct {
	UnreadNotifications, PendingEnrichments *int
}

// SampleAccountCounts reads the counters of each distinct account in one
// pass, on one connection with the rights of that account. ctx belongs to no
// account. An account of which nothing could be read is missing from the
// result; a failure keeps the counters of the other accounts.
func (db *DB) SampleAccountCounts(ctx context.Context, userIDs []string) (map[string]AccountCounts, error) {
	unique := make(map[string]struct{}, len(userIDs))
	for _, userID := range userIDs {
		unique[userID] = struct{}{}
	}
	jobs := make(chan string, len(unique))
	for userID := range unique {
		jobs <- userID
	}
	close(jobs)
	counts := make(map[string]AccountCounts, len(unique))
	var mu sync.Mutex
	var failures []error
	var workers sync.WaitGroup
	for range min(accountCountWorkers, len(unique)) {
		workers.Go(func() {
			for userID := range jobs {
				if ctx.Err() != nil {
					return
				}
				c, err := db.sampleAccountCounts(ctx, userID)
				mu.Lock()
				if err != nil {
					failures = append(failures, err)
				}
				if c != (AccountCounts{}) {
					counts[userID] = c
				}
				mu.Unlock()
			}
		})
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		failures = append(failures, err)
	}
	return counts, errors.Join(failures...)
}

// sampleAccountCounts reads the counters of one account and isolates its
// panic from the shared watch: worker goroutines are outside the watch's
// recover frame. The pending count has the time of ctx; only the count of the
// notifications has a short limit of its own.
func (db *DB) sampleAccountCounts(ctx context.Context, userID string) (c AccountCounts, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			c, err = AccountCounts{}, fmt.Errorf("account count panicked: %v", recovered)
		}
	}()
	account, err := db.Accounts.WorkAccount(ctx, userID)
	if err != nil {
		return c, err
	}
	conn, err := db.Pool.Acquire(account)
	if err != nil {
		return c, err
	}
	defer conn.Release()
	var pending int
	pendingErr := conn.QueryRow(account, pendingEnrichmentsSQL, userID).Scan(&pending)
	if pendingErr != nil {
		pendingErr = fmt.Errorf("count pending enrichments: %w", pendingErr)
	} else {
		c.PendingEnrichments = &pending
	}
	unreadCtx, cancel := context.WithTimeout(account, unreadCountTimeout)
	defer cancel()
	unread, unreadErr := db.unreadCountOn(unreadCtx, conn, userID)
	if unreadErr == nil {
		c.UnreadNotifications = &unread
	}
	return c, errors.Join(pendingErr, unreadErr)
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
