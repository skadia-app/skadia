package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ActivityHRVExtended holds the curated HRV metrics and optional full JSON
// payload stored in user_daily_features for one owned activity.
type ActivityHRVExtended struct {
	Features map[string]any
	FullBlob json.RawMessage
}

// GetOwnedActivityHRVExtended verifies activity ownership and reads curated HRV
// features from user_daily_features in one REPEATABLE READ / READ ONLY request
// transaction.
func (db *DB) GetOwnedActivityHRVExtended(ctx context.Context, userID, activityID string) (*ActivityHRVExtended, error) {
	result := &ActivityHRVExtended{
		Features: map[string]any{},
	}
	err := db.withStoredAnalyticsReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		return readOwnedActivity(ctx, activityID, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx,
				`SELECT feature_key, value_num, value_json
				 FROM public.user_daily_features
				 WHERE user_id = $1 AND activity_id = $2
				   AND feature_key LIKE 'hrv.%'
				 ORDER BY feature_key`,
				accountID, activityID,
			)
			if err != nil {
				return fmt.Errorf("query hrv extended features: %w", err)
			}
			defer rows.Close()

			for rows.Next() {
				var key string
				var numVal *float64
				var jsonVal []byte
				if err := rows.Scan(&key, &numVal, &jsonVal); err != nil {
					return fmt.Errorf("scan hrv extended feature: %w", err)
				}
				if key == "hrv.full_blob" {
					result.FullBlob = json.RawMessage(jsonVal)
				} else if numVal != nil {
					result.Features[strings.TrimPrefix(key, "hrv.")] = *numVal
				}
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate hrv extended features: %w", err)
			}
			return nil
		})(tx, accountID)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// GetOwnedActivityFeatures verifies activity ownership and reads the TSFEL full
// blob from user_daily_features in one REPEATABLE READ / READ ONLY request
// transaction. Returns (nil, false, nil) when the activity exists but no TSFEL
// row is stored yet.
func (db *DB) GetOwnedActivityFeatures(ctx context.Context, userID, activityID string) (json.RawMessage, bool, error) {
	var (
		blob  json.RawMessage
		found bool
	)
	err := db.withStoredAnalyticsReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		return readOwnedActivity(ctx, activityID, func(tx pgx.Tx) error {
			var raw []byte
			err := tx.QueryRow(ctx,
				`SELECT value_json
				 FROM public.user_daily_features
				 WHERE user_id = $1 AND activity_id = $2
				   AND feature_key = 'tsfel.full_blob'`,
				accountID, activityID,
			).Scan(&raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("query activity features: %w", err)
			}
			blob = json.RawMessage(raw)
			found = true
			return nil
		})(tx, accountID)
	})
	if err != nil {
		return nil, false, err
	}
	return blob, found, nil
}
