package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	// APIIdempotencyStaleTimeout is strictly greater than apiWriteTimeout (10m)
	// so slow legitimate multisport uploads are never reclaimed prematurely.
	APIIdempotencyStaleTimeout = 11 * time.Minute

	// APIIdempotencyTTL is the retention period for completed replay entries.
	APIIdempotencyTTL = 24 * time.Hour

	apiIdempotencyMaxClaimAttempts = 3
)

// APIIdempotencyClaim describes the outcome of attempting to claim an
// idempotency key for (user_id, route, key).
type APIIdempotencyClaim struct {
	Claimed             bool
	ClaimToken          string
	RequestHash         string
	Status              string // "in_progress" | "completed"
	ResponseStatusCode  int
	ResponseContentType string
	ResponseBody        []byte
}

// ClaimAPIIdempotencyKey atomically claims (userID, route, key) for requestHash,
// reclaiming expired or stale (>11m) in_progress rows first. If another request
// already owns a live or completed row, Claimed is false and the existing row
// metadata/response is returned.
func (db *DB) ClaimAPIIdempotencyKey(
	ctx context.Context,
	userID, route, key, requestHash string,
) (*APIIdempotencyClaim, error) {
	for attempt := range apiIdempotencyMaxClaimAttempts {
		claimToken := uuid.NewString()

		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			return nil, fmt.Errorf("idempotency claim begin tx: %w", err)
		}

		// Step 1: Reclaim expired or stale (>11m) in_progress rows.
		if _, err := tx.Exec(ctx, `
			DELETE FROM api_idempotency_keys
			 WHERE user_id = $1 AND route = $2 AND key = $3
			   AND (
			       expires_at < NOW()
			       OR (status = 'in_progress' AND updated_at < NOW() - INTERVAL '11 minutes')
			   )`,
			userID, route, key,
		); err != nil {
			_ = tx.Rollback(ctx)
			return nil, fmt.Errorf("idempotency reclaim stale row: %w", err)
		}

		// Step 2: Attempt atomic claim insert.
		tag, err := tx.Exec(ctx, `
			INSERT INTO api_idempotency_keys (user_id, route, key, claim_token, request_hash, status)
			VALUES ($1, $2, $3, $4, $5, 'in_progress')
			ON CONFLICT (user_id, route, key) DO NOTHING`,
			userID, route, key, claimToken, requestHash,
		)
		if err != nil {
			_ = tx.Rollback(ctx)
			return nil, fmt.Errorf("idempotency insert claim: %w", err)
		}
		if tag.RowsAffected() == 1 {
			if err := tx.Commit(ctx); err != nil {
				return nil, fmt.Errorf("idempotency commit claim: %w", err)
			}
			return &APIIdempotencyClaim{
				Claimed:     true,
				ClaimToken:  claimToken,
				RequestHash: requestHash,
				Status:      "in_progress",
			}, nil
		}

		// Step 3: Conflict — fetch the existing row.
		var (
			existingHash string
			status       string
			statusCode   *int16
			contentType  *string
			body         []byte
		)
		err = tx.QueryRow(ctx, `
			SELECT request_hash, status, response_status_code, response_content_type, response_body
			  FROM api_idempotency_keys
			 WHERE user_id = $1 AND route = $2 AND key = $3`,
			userID, route, key,
		).Scan(&existingHash, &status, &statusCode, &contentType, &body)
		if err != nil {
			_ = tx.Rollback(ctx)
			if errors.Is(err, pgx.ErrNoRows) && attempt+1 < apiIdempotencyMaxClaimAttempts {
				// Concurrent owner released its lock on transient error or GC removed
				// an expired row between Steps 2 and 3 — retry claim.
				continue
			}
			return nil, fmt.Errorf("idempotency fetch existing row: %w", err)
		}

		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("idempotency commit read: %w", err)
		}

		res := &APIIdempotencyClaim{
			Claimed:      false,
			RequestHash:  existingHash,
			Status:       status,
			ResponseBody: body,
		}
		if statusCode != nil {
			res.ResponseStatusCode = int(*statusCode)
		}
		if contentType != nil {
			res.ResponseContentType = *contentType
		}
		return res, nil
	}

	return nil, errors.New("idempotency claim exhausted retries")
}

// CompleteAPIIdempotencyKey transitions a claimed in_progress row to completed,
// fenced by claimToken so a reclaimed lock can never be overwritten (ABA-safe).
func (db *DB) CompleteAPIIdempotencyKey(
	ctx context.Context,
	userID, route, key, claimToken string,
	statusCode int,
	contentType string,
	body []byte,
) (bool, error) {
	if body == nil {
		body = []byte{}
	}
	tag, err := db.Pool.Exec(ctx, `
		UPDATE api_idempotency_keys
		   SET status = 'completed',
		       response_status_code = $5,
		       response_content_type = $6,
		       response_body = $7,
		       updated_at = NOW(),
		       expires_at = NOW() + INTERVAL '24 hours'
		 WHERE user_id = $1
		   AND route = $2
		   AND key = $3
		   AND claim_token = $4
		   AND status = 'in_progress'`,
		userID, route, key, claimToken, int16(statusCode), contentType, body,
	)
	if err != nil {
		return false, fmt.Errorf("idempotency complete: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteAPIIdempotencyKey releases a claimed row fenced by claimToken so a
// stalled handler can never delete a lock reclaimed by a newer request.
func (db *DB) DeleteAPIIdempotencyKey(
	ctx context.Context,
	userID, route, key, claimToken string,
) error {
	if _, err := db.Pool.Exec(ctx, `
		DELETE FROM api_idempotency_keys
		 WHERE user_id = $1
		   AND route = $2
		   AND key = $3
		   AND claim_token = $4
		   AND status = 'in_progress'`,
		userID, route, key, claimToken,
	); err != nil {
		return fmt.Errorf("idempotency delete: %w", err)
	}
	return nil
}

// CleanupExpiredAPIIdempotencyKeys deletes expired rows (used as the Go-side
// hourly fallback when pg_cron is absent).
func (db *DB) CleanupExpiredAPIIdempotencyKeys(ctx context.Context) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM api_idempotency_keys WHERE expires_at < NOW()`)
	if err != nil {
		return 0, fmt.Errorf("cleanup api_idempotency_keys: %w", err)
	}
	return tag.RowsAffected(), nil
}
