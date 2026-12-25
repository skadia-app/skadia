package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// pushDeviceWrite is the isolation of the calls that write registrations,
// whatever the server's default is: under a stricter level two requests for
// one token would fail instead of following each other.
var pushDeviceWrite = pgx.TxOptions{IsoLevel: pgx.ReadCommitted}

// RegisterDevice registers a push device token for the account. A token the
// account already holds keeps its registration and gets a new device name and
// last use. A token has one registration, which belongs to the account that
// registered it last.
//
// The database function decides this in one statement and takes the account
// from the request binding.
func (db *DB) RegisterDevice(ctx context.Context, userID, token, platform, deviceName string) error {
	if err := db.withRequestTxOptions(ctx, userID, pushDeviceWrite, "", func(tx pgx.Tx, _ string) error {
		_, err := tx.Exec(ctx, `SELECT public.skadia_register_push_device($1, $2, $3)`, token, platform, deviceName)
		return err
	}); err != nil {
		return fmt.Errorf("register device: %w", err)
	}
	return nil
}

// ListDevices returns all device tokens registered by a user.
func (db *DB) ListDevices(ctx context.Context, userID string) ([]model.DeviceToken, error) {
	var results []model.DeviceToken
	if err := db.withRequestTx(ctx, userID, func(tx pgx.Tx, account string) error {
		rows, err := tx.Query(ctx, `
			SELECT id, user_id, token, platform, device_name, created_at, last_used_at
			FROM public.device_tokens
			WHERE user_id = $1
			ORDER BY created_at DESC
		`, account)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d model.DeviceToken
			if err := rows.Scan(
				&d.ID, &d.UserID, &d.Token, &d.Platform, &d.DeviceName,
				&d.CreatedAt, &d.LastUsedAt,
			); err != nil {
				return fmt.Errorf("scan device token: %w", err)
			}
			results = append(results, d)
		}
		return rows.Err()
	}); err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	return results, nil
}

// DeleteDevice removes a device token that belongs to the given user. It
// returns pgx.ErrNoRows when the user has no registration with this ID.
func (db *DB) DeleteDevice(ctx context.Context, deviceID, userID string) error {
	var removed int64
	if err := db.withRequestTxOptions(ctx, userID, pushDeviceWrite, "", func(tx pgx.Tx, account string) error {
		tag, err := tx.Exec(ctx,
			"DELETE FROM public.device_tokens WHERE id = $1 AND user_id = $2",
			deviceID, account,
		)
		removed = tag.RowsAffected()
		return err
	}); err != nil {
		return fmt.Errorf("delete device: %w", err)
	}
	if removed == 0 {
		return pgx.ErrNoRows
	}
	return nil
}
