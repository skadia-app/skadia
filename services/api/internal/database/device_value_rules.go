package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// DeviceValueRule is a user's policy for one metric of one recording
// device (device_value_rules). A rule is an input of the value plan: it
// takes effect on the device's activities when they are re-checked (the
// value_check job or the next write), not when it is stored.
type DeviceValueRule struct {
	Metric valuecheck.Metric `json:"metric"`
	Policy string            `json:"policy"`
	// Firmware is informational; nothing stores the recorder's firmware
	// yet, so it stays null.
	Firmware  *string   `json:"firmware"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const deviceValueRuleCols = `metric, policy, firmware, created_at, updated_at`

func scanDeviceValueRule(row pgx.Row) (DeviceValueRule, error) {
	var r DeviceValueRule
	var metric string
	err := row.Scan(&metric, &r.Policy, &r.Firmware, &r.CreatedAt, &r.UpdatedAt)
	r.Metric = valuecheck.Metric(metric)
	return r, err
}

// ListDeviceValueRules returns the user's rules of the device, ordered by
// metric (empty when there are none).
func (db *DB) ListDeviceValueRules(ctx context.Context, userID, deviceID string) ([]DeviceValueRule, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+deviceValueRuleCols+`
		FROM device_value_rules
		WHERE user_id = $1 AND device_id = $2
		ORDER BY metric`, userID, deviceID)
	if err != nil {
		return nil, fmt.Errorf("list device value rules: %w", err)
	}
	defer rows.Close()
	out := []DeviceValueRule{}
	for rows.Next() {
		r, err := scanDeviceValueRule(rows)
		if err != nil {
			return nil, fmt.Errorf("scan device value rule: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list device value rules: %w", err)
	}
	return out, nil
}

// PutDeviceValueRule creates or replaces the rule for (device, metric) and
// returns it. The device must belong to the user (the table's trigger
// refuses another owner); firmware is not written.
func (db *DB) PutDeviceValueRule(ctx context.Context, userID, deviceID string, metric valuecheck.Metric, policy valuecheck.DevicePolicy) (DeviceValueRule, error) {
	r, err := scanDeviceValueRule(db.Pool.QueryRow(ctx, `
		INSERT INTO device_value_rules (user_id, device_id, metric, policy)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (device_id, metric) DO UPDATE
			SET policy = EXCLUDED.policy
			WHERE device_value_rules.user_id = EXCLUDED.user_id
		RETURNING `+deviceValueRuleCols,
		userID, deviceID, string(metric), string(policy)))
	if errors.Is(err, pgx.ErrNoRows) {
		// The conflicting row belongs to another user.
		return DeviceValueRule{}, fmt.Errorf("put device value rule: %w", ErrNotFound)
	}
	if err != nil {
		return DeviceValueRule{}, fmt.Errorf("put device value rule: %w", err)
	}
	return r, nil
}

// DeleteDeviceValueRule removes the rule for (device, metric); false when
// the user has no such rule. The activities with a device_rule decision of
// the rule (rule_device_id = device, metric) are queued for a re-check in
// the same transaction: without the rule the decision counts as
// auto, so it stays or goes with the user's switch and the verdict.
func (db *DB) DeleteDeviceValueRule(ctx context.Context, userID, deviceID string, metric valuecheck.Metric) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("delete device value rule: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tag, err := tx.Exec(ctx, `
		DELETE FROM device_value_rules
		WHERE user_id = $1 AND device_id = $2 AND metric = $3`,
		userID, deviceID, string(metric))
	if err != nil {
		return false, fmt.Errorf("delete device value rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	recheckUsers, err := enqueueValueRecheckTx(ctx, tx, true, `
		SELECT d.activity_id
		  FROM activity_value_decisions d
		 WHERE d.user_id = $1 AND d.rule_device_id = $2 AND d.metric = $3`,
		userID, deviceID, string(metric))
	if err != nil {
		return false, fmt.Errorf("delete device value rule (queue re-check): %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("delete device value rule: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return true, nil
}

// ListDeviceActivityIDs returns the ids of the user's activities recorded
// with the device, ordered by id.
func (db *DB) ListDeviceActivityIDs(ctx context.Context, userID, deviceID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id::text FROM activities
		WHERE user_id = $1 AND recording_device_id = $2
		ORDER BY id`, userID, deviceID)
	if err != nil {
		return nil, fmt.Errorf("list device activities: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list device activities: %w", err)
	}
	return ids, nil
}
