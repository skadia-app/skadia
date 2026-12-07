package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RateLimitResult reports the outcome of a fixed-window per-user rate limit check.
type RateLimitResult struct {
	Allowed   bool
	Limit     int
	Remaining int
	ResetAt   time.Time
}

// AllowAgentRateLimit atomically checks and increments a per-user fixed-window
// counter in agent_rate_limits.
//
// Trade-off: fixed windows truncated via now.UTC().Truncate(window) can allow up
// to 2x burst across a window boundary, while remaining a single-roundtrip atomic
// upsert without lock contention across replicas.
func (db *DB) AllowAgentRateLimit(ctx context.Context, userID, bucketKey string, window time.Duration, limit int) (RateLimitResult, error) {
	return db.AllowAgentRateLimitAt(ctx, userID, bucketKey, window, limit, time.Now())
}

// AllowAgentRateLimitAt is the deterministic-clock variant of AllowAgentRateLimit.
func (db *DB) AllowAgentRateLimitAt(ctx context.Context, userID, bucketKey string, window time.Duration, limit int, now time.Time) (RateLimitResult, error) {
	if db == nil || db.Pool == nil {
		return RateLimitResult{}, fmt.Errorf("database pool is unavailable")
	}
	if window <= 0 {
		return RateLimitResult{}, fmt.Errorf("rate limit window must be positive")
	}
	bucketKey = strings.TrimSpace(bucketKey)
	if bucketKey == "" {
		return RateLimitResult{}, fmt.Errorf("rate limit bucket key is required")
	}
	if _, err := uuid.Parse(userID); err != nil {
		return RateLimitResult{}, fmt.Errorf("invalid user_id: %w", err)
	}

	windowStart := now.UTC().Truncate(window)
	resetAt := windowStart.Add(window)
	if limit <= 0 {
		return RateLimitResult{
			Allowed:   false,
			Limit:     0,
			Remaining: 0,
			ResetAt:   resetAt,
		}, nil
	}

	var count int
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO agent_rate_limits (user_id, bucket_key, window_start, count, expires_at)
		VALUES ($1, $2, $3, 1, $4)
		ON CONFLICT (user_id, bucket_key, window_start)
		DO UPDATE SET count = agent_rate_limits.count + 1
		WHERE agent_rate_limits.count < $5
		RETURNING count
	`, userID, bucketKey, windowStart, resetAt, limit).Scan(&count)
	if errors.Is(err, pgx.ErrNoRows) {
		return RateLimitResult{
			Allowed:   false,
			Limit:     limit,
			Remaining: 0,
			ResetAt:   resetAt,
		}, nil
	}
	if err != nil {
		return RateLimitResult{}, err
	}

	remaining := limit - count
	if remaining < 0 {
		remaining = 0
	}
	return RateLimitResult{
		Allowed:   true,
		Limit:     limit,
		Remaining: remaining,
		ResetAt:   resetAt,
	}, nil
}

// PeekAgentRateLimit reads the current per-user fixed-window counter without
// consuming quota.
func (db *DB) PeekAgentRateLimit(ctx context.Context, userID, bucketKey string, window time.Duration, limit int) (RateLimitResult, error) {
	return db.PeekAgentRateLimitAt(ctx, userID, bucketKey, window, limit, time.Now())
}

// PeekAgentRateLimitAt is the deterministic-clock variant of PeekAgentRateLimit.
func (db *DB) PeekAgentRateLimitAt(ctx context.Context, userID, bucketKey string, window time.Duration, limit int, now time.Time) (RateLimitResult, error) {
	if db == nil || db.Pool == nil {
		return RateLimitResult{}, fmt.Errorf("database pool is unavailable")
	}
	if window <= 0 {
		return RateLimitResult{}, fmt.Errorf("rate limit window must be positive")
	}
	bucketKey = strings.TrimSpace(bucketKey)
	if bucketKey == "" {
		return RateLimitResult{}, fmt.Errorf("rate limit bucket key is required")
	}
	if _, err := uuid.Parse(userID); err != nil {
		return RateLimitResult{}, fmt.Errorf("invalid user_id: %w", err)
	}

	windowStart := now.UTC().Truncate(window)
	resetAt := windowStart.Add(window)
	if limit <= 0 {
		return RateLimitResult{
			Allowed:   false,
			Limit:     0,
			Remaining: 0,
			ResetAt:   resetAt,
		}, nil
	}

	var count int
	err := db.Pool.QueryRow(ctx, `
		SELECT count
		FROM agent_rate_limits
		WHERE user_id = $1 AND bucket_key = $2 AND window_start = $3
	`, userID, bucketKey, windowStart).Scan(&count)
	if errors.Is(err, pgx.ErrNoRows) {
		count = 0
	} else if err != nil {
		return RateLimitResult{}, err
	}

	remaining := limit - count
	if remaining < 0 {
		remaining = 0
	}
	return RateLimitResult{
		Allowed:   remaining > 0,
		Limit:     limit,
		Remaining: remaining,
		ResetAt:   resetAt,
	}, nil
}

// CleanupExpiredAgentRateLimits deletes expired fixed-window rows from agent_rate_limits.
func (db *DB) CleanupExpiredAgentRateLimits(ctx context.Context) error {
	if db == nil || db.Pool == nil {
		return fmt.Errorf("database pool is unavailable")
	}
	_, err := db.Pool.Exec(ctx, `DELETE FROM agent_rate_limits WHERE expires_at < now()`)
	return err
}
