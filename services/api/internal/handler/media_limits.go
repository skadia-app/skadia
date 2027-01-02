package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

const (
	codeActivityPhotoLimitReached = "activity_photo_limit_reached"
	codeRoutePhotoLimitReached    = "route_photo_limit_reached"
	codeStorageQuotaExceeded      = "storage_quota_exceeded"
	codePhotoQuestionClosed       = "photo_question_closed"
)

type routePhotoLimitError struct {
	RouteID string
	Limit   int
	Current int
}

func (e *routePhotoLimitError) Error() string {
	return fmt.Sprintf("route photo limit exceeded for route %s: %d/%d", e.RouteID, e.Current, e.Limit)
}

func mediaLimitValue(store *settings.SettingsStore, key string) int {
	def := 0
	if kd, ok := settings.KeysByKey[key]; ok {
		if parsed, err := strconv.Atoi(kd.Default); err == nil && parsed >= 0 {
			def = parsed
		}
	}
	if store == nil {
		return def
	}
	got, err := store.GetInt(key)
	if err != nil || got < 0 {
		return def
	}
	return got
}

func (h *Handler) effectiveMaxUploadBytes(fallback int64) int64 {
	if h == nil || h.Settings == nil {
		return fallback
	}
	got, err := h.Settings.GetInt("limits.max_upload_bytes")
	if err != nil || got <= 0 {
		return fallback
	}
	return int64(got)
}

func NewActivityPhotoCreateGuard(db *database.DB, store *settings.SettingsStore) importer.ActivityPhotoCreateGuard {
	return func(ctx context.Context, userID, activityID string) (func(), error) {
		limit := mediaLimitValue(store, "limits.max_activity_photos_per_activity")
		if limit == 0 {
			return nil, nil
		}
		release, err := acquireMediaParentLock(ctx, db.Pool, "activity_photo_limit:"+userID+":"+activityID)
		if err != nil {
			return nil, err
		}
		releaseOnError := true
		defer func() {
			if releaseOnError {
				release()
			}
		}()

		current, err := countActivityMediaRows(ctx, db.Pool, userID, activityID)
		if err != nil {
			return nil, err
		}
		if current >= limit {
			return nil, &importer.ActivityPhotoLimitError{
				ActivityID: activityID,
				Limit:      limit,
				Current:    current,
			}
		}
		releaseOnError = false
		return release, nil
	}
}

func (h *Handler) enforceRoutePhotoLimit(ctx context.Context, userID, routeID string) (func(), error) {
	limit := mediaLimitValue(h.Settings, "limits.max_route_photos_per_route")
	if limit == 0 {
		return nil, nil
	}
	release, err := acquireMediaParentLock(ctx, h.DB.Pool, "route_photo_limit:"+userID+":"+routeID)
	if err != nil {
		return nil, err
	}
	releaseOnError := true
	defer func() {
		if releaseOnError {
			release()
		}
	}()

	current, err := countRoutePhotoRows(ctx, h.DB.Pool, userID, routeID)
	if err != nil {
		return nil, err
	}
	if current >= limit {
		return nil, &routePhotoLimitError{RouteID: routeID, Limit: limit, Current: current}
	}
	releaseOnError = false
	return release, nil
}

func acquireMediaParentLock(ctx context.Context, pool *pgxpool.Pool, key string) (func(), error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("media parent lock acquire: %w", err)
	}
	return lockMediaParentSession(ctx, pooledMediaParentSession{conn}, key)
}

type mediaParentSession interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Release()
	discard(context.Context) error
}

type pooledMediaParentSession struct{ *pgxpool.Conn }

func (s pooledMediaParentSession) discard(ctx context.Context) error { return s.Hijack().Close(ctx) }

func lockMediaParentSession(ctx context.Context, conn mediaParentSession, key string) (func(), error) {
	// The lock may have been granted before a response was lost. Never
	// return such a session to the pool, including when acquisition fails.
	discard := func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := conn.discard(closeCtx); err != nil {
			slog.Warn("media parent session close failed", "reason", importdiag.LogReason(err))
		}
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		discard()
		return nil, fmt.Errorf("media parent advisory lock: %w", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
				slog.Warn("media parent advisory unlock failed", "reason", importdiag.LogReason(err))
				discard()
				return
			}
			conn.Release()
		})
	}, nil
}

func countActivityMediaRows(ctx context.Context, pool *pgxpool.Pool, userID, activityID string) (int, error) {
	var current int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_photos WHERE user_id = $1 AND activity_id = $2`,
		userID, activityID,
	).Scan(&current); err != nil {
		return 0, fmt.Errorf("count activity media rows: %w", err)
	}
	return current, nil
}

func countRoutePhotoRows(ctx context.Context, pool *pgxpool.Pool, userID, routeID string) (int, error) {
	var current int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM route_photos WHERE user_id = $1 AND route_id = $2`,
		userID, routeID,
	).Scan(&current); err != nil {
		return 0, fmt.Errorf("count route photo rows: %w", err)
	}
	return current, nil
}

func writeMediaUploadProblem(w http.ResponseWriter, _ *http.Request, err error) bool {
	if errors.Is(err, importer.ErrActivityPhotoLimitExceeded) {
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", "activity photo limit reached", codeActivityPhotoLimitReached, "")
		return true
	}
	if _, ok := errors.AsType[*routePhotoLimitError](err); ok {
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", "route photo limit reached", codeRoutePhotoLimitReached, "")
		return true
	}
	if errors.Is(err, shadowfs.ErrQuotaExceeded) {
		httputil.WriteProblem(w, http.StatusInsufficientStorage, "Insufficient Storage", "storage quota exceeded", codeStorageQuotaExceeded, "")
		return true
	}
	return false
}
