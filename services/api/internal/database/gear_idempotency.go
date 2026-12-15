package database

import (
	"context"
	"fmt"
)

// IdempotencyResult holds the result of a gear idempotency key touch.
type IdempotencyResult struct {
	ResponseJSON []byte
	StatusCode   int  // HTTP status of the stored response (0 when not yet stored)
	Inserted     bool // true = cache miss; false = replayed
}

// TouchGearIdempotencyKey upserts a key row with an empty placeholder response.
// Returns (result, nil) where result.Inserted=true means cache miss (caller
// must run the mutation and call UpdateGearIdempotencyResponse).
// result.Inserted=false means replay — result.ResponseJSON and result.StatusCode
// hold the stored body and the original HTTP status code.
func (db *DB) TouchGearIdempotencyKey(ctx context.Context, userID, route, key string) (*IdempotencyResult, error) {
	var respJSON []byte
	var statusCode int16
	var inserted bool
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO gear_idempotency_keys (user_id, route, key, response_jsonb, response_status_code)
		VALUES ($1, $2, $3, 'null'::jsonb, 0)
		ON CONFLICT (user_id, route, key) DO UPDATE
			SET key = EXCLUDED.key
		RETURNING response_jsonb, response_status_code, (xmax = 0) AS inserted`,
		userID, route, key,
	).Scan(&respJSON, &statusCode, &inserted)
	if err != nil {
		return nil, fmt.Errorf("touch idempotency key: %w", err)
	}
	return &IdempotencyResult{ResponseJSON: respJSON, StatusCode: int(statusCode), Inserted: inserted}, nil
}

// UpdateGearIdempotencyResponse stores the final response body and HTTP status
// for a key after a mutation. Callers invoke this only when
// TouchGearIdempotencyKey returned Inserted=true.
func (db *DB) UpdateGearIdempotencyResponse(ctx context.Context, userID, route, key string, statusCode int, responseJSON []byte) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE gear_idempotency_keys
		SET response_jsonb       = $4::jsonb,
		    response_status_code = $5
		WHERE user_id = $1 AND route = $2 AND key = $3`,
		userID, route, key, string(responseJSON), int16(statusCode),
	)
	if err != nil {
		return fmt.Errorf("update idempotency response: %w", err)
	}
	return nil
}
