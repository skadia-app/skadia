package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// hwDeviceSelectCols are the columns returned by hardware device queries (without activity_count).
const hwDeviceSelectCols = `d.id, d.user_id, d.type, d.manufacturer, d.manufacturer_id,
	d.product_name, d.product_id, d.serial_number, d.ant_device_number,
	d.custom_name, d.device_types, d.source_type,
	d.first_seen_at, d.last_seen_at, d.created_at`

// DeviceActivitySummary is a compact activity summary returned by ListDeviceActivities.
type DeviceActivitySummary struct {
	ID        string    `json:"id"`
	StartedAt time.Time `json:"started_at"`
	Title     *string   `json:"title,omitempty"`
	SportType string    `json:"sport_type"`
	DistanceM *float64  `json:"distance_m,omitempty"`
	Timezone  *string   `json:"timezone,omitempty"`
}

// hwDeviceInsertSerialSQL inserts a hardware device that has a serial number.
// The ON CONFLICT target must match idx_devices_serial exactly, i.e.
// (user_id, type, skadia_device_manufacturer_family(manufacturer_id), serial_number)
// WHERE serial_number IS NOT NULL; otherwise PostgreSQL cannot infer the
// index. A conflict therefore only merges rows within one manufacturer
// family, and the stored manufacturer fields of the existing row are kept.
// Parameters: $1 user_id, $2 type, $3 manufacturer, $4 manufacturer_id,
// $5 product_name, $6 product_id, $7 serial_number, $8 ant_device_number,
// $9 device_types, $10 source_type, $11 seen_at.
const hwDeviceInsertSerialSQL = `INSERT INTO devices (
		user_id, type, manufacturer, manufacturer_id, product_name, product_id,
		serial_number, ant_device_number, device_types, source_type,
		first_seen_at, last_seen_at
	 ) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)
	 ON CONFLICT (user_id, type, skadia_device_manufacturer_family(manufacturer_id), serial_number)
		WHERE serial_number IS NOT NULL
	 DO UPDATE SET
		last_seen_at  = GREATEST(devices.last_seen_at, EXCLUDED.last_seen_at),
		first_seen_at = LEAST(devices.first_seen_at, EXCLUDED.first_seen_at),
		product_name  = CASE
			WHEN NULLIF(EXCLUDED.product_name, '') IS NULL THEN devices.product_name
			WHEN EXCLUDED.product_name NOT LIKE 'GarminProduct%' THEN EXCLUDED.product_name
			WHEN devices.product_name IS NULL OR devices.product_name LIKE 'GarminProduct%' THEN EXCLUDED.product_name
			ELSE devices.product_name
			END,
		device_types  = CASE WHEN array_length(EXCLUDED.device_types, 1) > 0 THEN EXCLUDED.device_types ELSE devices.device_types END,
		source_type   = COALESCE(EXCLUDED.source_type, devices.source_type)
	 RETURNING id`

// scanHWDevice scans a hardware device row (activity_count is expected as the last column).
func scanHWDevice(row pgx.Row) (*model.Device, error) {
	var d model.Device
	err := row.Scan(
		&d.ID, &d.UserID, &d.Type, &d.Manufacturer, &d.ManufacturerID,
		&d.ProductName, &d.ProductID, &d.SerialNumber, &d.AntDeviceNumber,
		&d.CustomName, &d.DeviceTypes, &d.SourceType,
		&d.FirstSeenAt, &d.LastSeenAt, &d.CreatedAt,
		&d.ActivityCount,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if d.DeviceTypes == nil {
		d.DeviceTypes = []string{}
	}
	return &d, nil
}

// UpsertHWDevice performs a SELECT-first upsert of a hardware device record.
// Lookup priority: serial_number → ant_device_number → product_name fallback.
// Returns the device ID.
func (db *DB) UpsertHWDevice(ctx context.Context, d model.DeviceUpsert) (string, error) {
	return upsertHWDevice(ctx, db.Pool, d)
}

func upsertHWDevice(ctx context.Context, q rowQuerier, d model.DeviceUpsert) (string, error) {
	// Use idx_devices_name for installation serials. Normalize before
	// selecting an index so lookup and ON CONFLICT always use the same key.
	if model.IsExportedRecorder(d.Type, d.ManufacturerID, d.ProductID) {
		d.SerialNumber = nil
	}
	// An app has no connection type; the column takes NULL for that, not ''.
	sourceType := nilIfEmpty(d.SourceType)
	var existingID string

	seenAt := d.SeenAt
	if seenAt.IsZero() {
		seenAt = time.Now()
	}

	// 1. Try to find existing device.
	if d.SerialNumber != nil {
		// Serial numbers are unique per manufacturer family, not globally:
		// two manufacturers may report the same serial for different devices,
		// while one physical device can report several IDs of its family.
		// skadia_device_manufacturer_family is the single definition of that
		// grouping; idx_devices_serial uses the same expression.
		err := q.QueryRow(ctx,
			`SELECT id FROM devices
			 WHERE user_id = $1 AND type = $2 AND serial_number = $3
			   AND skadia_device_manufacturer_family(manufacturer_id) = skadia_device_manufacturer_family($4)`,
			d.UserID, d.Type, *d.SerialNumber, d.ManufacturerID,
		).Scan(&existingID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("upsert hw device (serial lookup): %w", err)
		}
	} else if d.AntDeviceNumber != nil {
		err := q.QueryRow(ctx,
			`SELECT id FROM devices
			 WHERE user_id = $1 AND type = $2 AND manufacturer_id = $3
			   AND ant_device_number = $4 AND serial_number IS NULL`,
			d.UserID, d.Type, d.ManufacturerID, *d.AntDeviceNumber,
		).Scan(&existingID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("upsert hw device (ant lookup): %w", err)
		}
	} else {
		err := q.QueryRow(ctx,
			`SELECT id FROM devices
			 WHERE user_id = $1 AND type = $2
			   AND COALESCE(manufacturer_id, 0) = COALESCE($3, 0)
			   AND product_name = $4
			   AND serial_number IS NULL AND ant_device_number IS NULL`,
			d.UserID, d.Type, d.ManufacturerID, d.ProductName,
		).Scan(&existingID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("upsert hw device (name lookup): %w", err)
		}
	}

	if existingID != "" {
		// 2. Update last_seen_at and optionally product_name/device_types/source_type.
		tag, err := q.Exec(ctx,
			`UPDATE devices SET
				last_seen_at  = GREATEST(last_seen_at, $2),
				first_seen_at = LEAST(first_seen_at, $2),
				product_name  = CASE
				WHEN NULLIF($3, '') IS NULL THEN product_name
				WHEN $3 NOT LIKE 'GarminProduct%' THEN $3
				WHEN product_name IS NULL OR product_name LIKE 'GarminProduct%' THEN $3
				ELSE product_name
				END,
				device_types  = CASE WHEN array_length($4::text[], 1) > 0 THEN $4 ELSE device_types END,
				source_type   = COALESCE($5, source_type)
			 WHERE id = $1`,
			existingID, seenAt, d.ProductName, d.DeviceTypes, sourceType,
		)
		if err != nil {
			return "", fmt.Errorf("upsert hw device (update): %w", err)
		}
		if tag.RowsAffected() > 0 {
			return existingID, nil
		}
		// Deleted since the lookup: insert it again.
	}

	// 3. INSERT — partial index ON CONFLICT guards against race conditions.
	// PostgreSQL partial unique indexes require ON CONFLICT (cols) WHERE predicate form.
	var newID string
	if d.SerialNumber != nil {
		err := q.QueryRow(ctx,
			hwDeviceInsertSerialSQL,
			d.UserID, d.Type, d.Manufacturer, d.ManufacturerID, d.ProductName, d.ProductID,
			*d.SerialNumber, d.AntDeviceNumber, d.DeviceTypes, sourceType, seenAt,
		).Scan(&newID)
		if err != nil {
			return "", fmt.Errorf("upsert hw device (insert serial): %w", err)
		}
	} else if d.AntDeviceNumber != nil {
		// idx_devices_ant: (user_id, type, manufacturer_id, ant_device_number) WHERE ant_device_number IS NOT NULL AND serial_number IS NULL
		err := q.QueryRow(ctx,
			`INSERT INTO devices (
				user_id, type, manufacturer, manufacturer_id, product_name, product_id,
				serial_number, ant_device_number, device_types, source_type,
				first_seen_at, last_seen_at
			 ) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)
			 ON CONFLICT (user_id, type, manufacturer_id, ant_device_number) WHERE ant_device_number IS NOT NULL AND serial_number IS NULL
			 DO UPDATE SET
				last_seen_at  = GREATEST(devices.last_seen_at, EXCLUDED.last_seen_at),
				first_seen_at = LEAST(devices.first_seen_at, EXCLUDED.first_seen_at),
				product_name  = CASE
					WHEN NULLIF(EXCLUDED.product_name, '') IS NULL THEN devices.product_name
					WHEN EXCLUDED.product_name NOT LIKE 'GarminProduct%' THEN EXCLUDED.product_name
					WHEN devices.product_name IS NULL OR devices.product_name LIKE 'GarminProduct%' THEN EXCLUDED.product_name
					ELSE devices.product_name
					END,
				device_types  = CASE WHEN array_length(EXCLUDED.device_types, 1) > 0 THEN EXCLUDED.device_types ELSE devices.device_types END,
				source_type   = COALESCE(EXCLUDED.source_type, devices.source_type)
			 RETURNING id`,
			d.UserID, d.Type, d.Manufacturer, d.ManufacturerID, d.ProductName, d.ProductID,
			nil, *d.AntDeviceNumber, d.DeviceTypes, sourceType, seenAt,
		).Scan(&newID)
		if err != nil {
			return "", fmt.Errorf("upsert hw device (insert ant): %w", err)
		}
	} else {
		// idx_devices_name: (user_id, type, COALESCE(manufacturer_id,0), product_name) WHERE serial_number IS NULL AND ant_device_number IS NULL
		// Note: COALESCE in index requires passing the expression — use DO NOTHING to avoid re-insert races.
		// For the DO UPDATE case we handle duplicates as DO NOTHING + re-read by product_name.
		// Simpler: plain INSERT, ignore duplicate, re-read on conflict.
		insertErr := q.QueryRow(ctx,
			`INSERT INTO devices (
				user_id, type, manufacturer, manufacturer_id, product_name, product_id,
				serial_number, ant_device_number, device_types, source_type,
				first_seen_at, last_seen_at
			 ) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)
			 ON CONFLICT (user_id, type, COALESCE(manufacturer_id, 0), product_name) WHERE serial_number IS NULL AND ant_device_number IS NULL
			 DO UPDATE SET
				last_seen_at  = GREATEST(devices.last_seen_at, EXCLUDED.last_seen_at),
				first_seen_at = LEAST(devices.first_seen_at, EXCLUDED.first_seen_at),
				device_types  = CASE WHEN array_length(EXCLUDED.device_types, 1) > 0 THEN EXCLUDED.device_types ELSE devices.device_types END,
				source_type   = COALESCE(EXCLUDED.source_type, devices.source_type)
			 RETURNING id`,
			d.UserID, d.Type, d.Manufacturer, d.ManufacturerID, d.ProductName, d.ProductID,
			nil, nil, d.DeviceTypes, sourceType, seenAt,
		).Scan(&newID)
		if insertErr != nil {
			return "", fmt.Errorf("upsert hw device (insert name): %w", insertErr)
		}
	}
	return newID, nil
}

// deviceUses are the columns through which an activity uses a device, with the
// type of the devices they hold. A device named by none of them is unused.
var deviceUses = []struct{ deviceType, table, activity, device string }{
	{"recorder", "activities", "id", "recording_device_id"},
	{"sensor", "activity_sensors", "activity_id", "device_id"},
	{"sensor", "activity_developer_apps", "activity_id", "device_id"},
}

// sensorUsesSQL lists the activities (activity_id) with the devices (device_id)
// they use as a sensor or app.
func sensorUsesSQL() string {
	var uses []string
	for _, use := range deviceUses {
		if use.deviceType == "sensor" {
			uses = append(uses, `SELECT `+use.activity+` AS activity_id, `+use.device+` AS device_id
			FROM `+use.table+` WHERE `+use.device+` IS NOT NULL`)
		}
	}
	return strings.Join(uses, `
			UNION ALL `)
}

// usesDeviceSQL says whether an activity, aliased as a, uses one of the devices
// in the array devices.
func usesDeviceSQL(devices string) string {
	uses := make([]string, len(deviceUses))
	for i, use := range deviceUses {
		if use.table == "activities" {
			uses[i] = `COALESCE(a.` + use.device + ` = ANY(` + devices + `), FALSE)`
			continue
		}
		uses[i] = `a.id IN (SELECT u.` + use.activity + ` FROM ` + use.table + ` u WHERE u.` + use.device + ` = ANY(` + devices + `))`
	}
	return `(` + strings.Join(uses, ` OR `) + `)`
}

// deviceOutingsSQL lists the activities (outing_id) each device (device_id)
// recorded or was worn in, once per device. The legs of a multisport activity
// stand for the whole. Every recording counts, also one left out of the
// statistics or merged into another, which no longer names its recorder.
// condition selects the devices, aliased as d.
func deviceOutingsSQL(condition string) string {
	uses := make([]string, len(deviceUses))
	for i, use := range deviceUses {
		uses[i] = `
			SELECT d.id AS device_id, d.user_id, u.` + use.activity + ` AS activity_id
			FROM devices d JOIN ` + use.table + ` u ON u.` + use.device + ` = d.id
			WHERE d.type = '` + use.deviceType + `' AND ` + condition
	}
	return `SELECT DISTINCT used.device_id, COALESCE(whole.id, a.id) AS outing_id
		FROM (` + strings.Join(uses, `
			UNION ALL`) + `
		) used
		JOIN activities a ON a.id = used.activity_id AND a.user_id IS NOT DISTINCT FROM used.user_id
		LEFT JOIN activities whole ON whole.id = ` + multisportParentIDSQL + `::uuid AND whole.user_id IS NOT DISTINCT FROM a.user_id`
}

// hwDevicesSQL selects the devices, aliased as d, that condition describes, with
// their activity_count.
func hwDevicesSQL(condition string) string {
	return `SELECT ` + hwDeviceSelectCols + `, COALESCE(counts.activities, 0) AS activity_count
		FROM devices d
		LEFT JOIN (
			SELECT device_id, COUNT(*) AS activities FROM (` + deviceOutingsSQL(condition) + `) outings GROUP BY device_id
		) counts ON counts.device_id = d.id
		WHERE ` + condition
}

// GetHWDevice returns a single hardware device by ID, including activity_count.
// Returns nil, nil if not found.
func (db *DB) GetHWDevice(ctx context.Context, id string) (*model.Device, error) {
	d, err := scanHWDevice(db.Pool.QueryRow(ctx, hwDevicesSQL("d.id = $1"), id))
	if err != nil {
		return nil, fmt.Errorf("get hw device: %w", err)
	}
	return d, nil
}

// ListHWDevices returns all hardware devices for a user, optionally filtered by type.
// Results are ordered by last_seen_at DESC.
func (db *DB) ListHWDevices(ctx context.Context, userID, deviceType string) ([]model.Device, error) {
	condition, args := "d.user_id = $1", []any{userID}
	if deviceType != "" {
		condition += " AND d.type = $2"
		args = append(args, deviceType)
	}
	query := hwDevicesSQL(condition) + ` ORDER BY d.last_seen_at DESC`

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list hw devices: %w", err)
	}
	defer rows.Close()

	var items []model.Device
	for rows.Next() {
		var d model.Device
		if err := rows.Scan(
			&d.ID, &d.UserID, &d.Type, &d.Manufacturer, &d.ManufacturerID,
			&d.ProductName, &d.ProductID, &d.SerialNumber, &d.AntDeviceNumber,
			&d.CustomName, &d.DeviceTypes, &d.SourceType,
			&d.FirstSeenAt, &d.LastSeenAt, &d.CreatedAt,
			&d.ActivityCount,
		); err != nil {
			return nil, fmt.Errorf("scan hw device: %w", err)
		}
		if d.DeviceTypes == nil {
			d.DeviceTypes = []string{}
		}
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list hw devices: %w", err)
	}
	if items == nil {
		items = []model.Device{}
	}
	return items, nil
}

// UpdateHWDeviceCustomName sets a custom display name for a hardware device.
// Passing an empty string clears the custom name.
// Returns the updated device (with activity_count), or nil if not found.
func (db *DB) UpdateHWDeviceCustomName(ctx context.Context, id, customName string) (*model.Device, error) {
	var customNameArg *string
	if customName != "" {
		customNameArg = &customName
	}
	tag, err := db.Pool.Exec(ctx,
		`UPDATE devices SET custom_name = $1 WHERE id = $2`,
		customNameArg, id,
	)
	if err != nil {
		return nil, fmt.Errorf("update hw device custom name: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	return db.GetHWDevice(ctx, id)
}

// MergeHWDevices merges sourceID into targetID within a transaction.
// Both devices must belong to userID. All activity and sensor references are
// redirected to the target, which then covers the time both were seen, and the
// source device is deleted.
func (db *DB) MergeHWDevices(ctx context.Context, userID, sourceID, targetID string) error {
	for attempt := 0; ; attempt++ {
		err := db.mergeHWDevices(ctx, userID, sourceID, targetID)
		if err == nil {
			db.StartQueuedRecompute(ctx, userID)
			return nil
		}
		if !RetryDeadlock(ctx, err, attempt) {
			return err
		}
	}
}

func (db *DB) mergeHWDevices(ctx context.Context, userID, sourceID, targetID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// 1. Ownership check — both devices must belong to the user. Until the
	// commit no import can link the source, which would lose that link.
	count, err := lockHWDevicesTx(ctx, tx, userID, sourceID, targetID)
	if err != nil {
		return fmt.Errorf("merge hw devices: %w", err)
	}
	if count != 2 {
		return fmt.Errorf("merge hw devices: one or both devices not found or not owned by user")
	}

	// 2. Reassign sensor records.
	if _, err = tx.Exec(ctx,
		`UPDATE activity_sensors SET device_id = $1 WHERE device_id = $2`,
		targetID, sourceID,
	); err != nil {
		return fmt.Errorf("merge hw devices (reassign sensors): %w", err)
	}

	// 2b. Reassign developer app records.
	if _, err = tx.Exec(ctx,
		`UPDATE activity_developer_apps SET device_id = $1 WHERE device_id = $2`,
		targetID, sourceID,
	); err != nil {
		return fmt.Errorf("merge hw devices (reassign developer apps): %w", err)
	}

	// 2c. Move the source's value rules to the target; where both have a rule
	// for a metric the target's wins. Decisions that cite the source as rule
	// device follow to the target. The affected activities are queued for a
	// re-check below, because their effective rule may have changed.
	if _, err = tx.Exec(ctx,
		`INSERT INTO device_value_rules (user_id, device_id, metric, policy, firmware)
		 SELECT user_id, $1, metric, policy, firmware
		   FROM device_value_rules WHERE device_id = $2
		 ON CONFLICT (device_id, metric) DO NOTHING`,
		targetID, sourceID,
	); err != nil {
		return fmt.Errorf("merge hw devices (move value rules): %w", err)
	}
	if _, err = tx.Exec(ctx,
		`UPDATE activity_value_decisions SET rule_device_id = $1 WHERE rule_device_id = $2`,
		targetID, sourceID,
	); err != nil {
		return fmt.Errorf("merge hw devices (repoint value decisions): %w", err)
	}

	// Activities of either device whose effective rule may change: the ones
	// with a stored decision and, when the target has rules, all of them.
	// They are queued for a re-check in this transaction (bulk: a merge can
	// touch many activities), before step 3 moves them to the target.
	if _, err = enqueueValueRecheckTx(ctx, tx, true, `
		SELECT a.id
		  FROM activities a
		 WHERE a.user_id = $3
		   AND a.recording_device_id IN ($1, $2)
		   AND (EXISTS (SELECT 1 FROM activity_value_decisions d
		                 WHERE d.activity_id = a.id AND d.source IS NOT NULL)
		        OR EXISTS (SELECT 1 FROM device_value_rules r WHERE r.device_id = $1))`,
		targetID, sourceID, userID); err != nil {
		return fmt.Errorf("merge hw devices (queue re-check): %w", err)
	}

	// 3. Reassign recording device references.
	if _, err = tx.Exec(ctx,
		`UPDATE activities SET recording_device_id = $1 WHERE recording_device_id = $2`,
		targetID, sourceID,
	); err != nil {
		return fmt.Errorf("merge hw devices (reassign activities): %w", err)
	}

	// 4. The target was seen from the earlier to the later time of the two.
	if _, err = tx.Exec(ctx,
		`UPDATE devices d
		    SET first_seen_at = LEAST(d.first_seen_at, source.first_seen_at),
		        last_seen_at  = GREATEST(d.last_seen_at, source.last_seen_at)
		   FROM devices source
		  WHERE d.id = $1 AND source.id = $2`,
		targetID, sourceID,
	); err != nil {
		return fmt.Errorf("merge hw devices (update seen times): %w", err)
	}

	// 5. Delete source device.
	if _, err = tx.Exec(ctx,
		`DELETE FROM devices WHERE id = $1`,
		sourceID,
	); err != nil {
		return fmt.Errorf("merge hw devices (delete source): %w", err)
	}

	return tx.Commit(ctx)
}

// lockHWDevicesTx locks the user's devices for a change that also moves or
// clears the references to them, and returns how many exist.
//
// Writers that name, move or delete devices lock in this order:
//  1. activity_value_decisions
//  2. activities
//  3. devices, by ID
//  4. activity_sensors, activity_developer_apps, device_value_rules and the
//     queue of re-checks
//
// Writing a reference to a device locks that device too (FOR KEY SHARE, by the
// foreign key). So a transaction that changes an activity and then names a
// device keeps the order; one that is about a device must lock the rows of 1
// and 2 first, as this function does.
//
// Two writers lock in another order:
//   - Deleting activities, also with their account, locks the activities and
//     then the value decisions, which go with them.
//   - DeleteOrphanDevices locks the devices first, because it has to find out
//     which ones are unused. It then locks the activities whose value decisions
//     still name them as rule device, and these decisions.
//
// They can therefore cause a deadlock, and so can a row that names the device
// only after this function has run. PostgreSQL then rolls one side back
// completely. MergeHWDevices, DeleteHWDevice, DeleteActivities and the links of
// an import repeat themselves. Reverting a fusion, which deletes its result,
// reports the error and can be repeated by the user. The purge of an account and
// the cleanup of its devices fail until their next scheduled run.
func lockHWDevicesTx(ctx context.Context, tx pgx.Tx, userID string, ids ...string) (int, error) {
	if _, err := tx.Exec(ctx, `
		SELECT FROM activity_value_decisions
		WHERE user_id = $2 AND rule_device_id = ANY($1::uuid[])
		ORDER BY activity_id, metric FOR NO KEY UPDATE`, ids, userID); err != nil {
		return 0, fmt.Errorf("lock value decisions: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		SELECT FROM activities
		WHERE user_id = $2 AND recording_device_id = ANY($1::uuid[])
		ORDER BY id FOR NO KEY UPDATE`, ids, userID); err != nil {
		return 0, fmt.Errorf("lock activities: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		SELECT FROM devices
		WHERE user_id = $2 AND id = ANY($1::uuid[])
		ORDER BY id FOR UPDATE`, ids, userID)
	if err != nil {
		return 0, fmt.Errorf("lock devices: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// DeleteHWDevice deletes the user's device; false when the user has no such
// device. The foreign keys of activities, sensors and value decisions are
// ON DELETE SET NULL, and the device's value rules go with it. The
// activities whose totals may change are queued for a re-check in the same
// transaction: those recorded with the device when it has rules (their
// policy falls back to none) and those with a decision citing it as rule
// device.
func (db *DB) DeleteHWDevice(ctx context.Context, userID, id string) (bool, error) {
	for attempt := 0; ; attempt++ {
		deleted, err := db.deleteHWDevice(ctx, userID, id)
		if err == nil || !RetryDeadlock(ctx, err, attempt) {
			return deleted, err
		}
	}
}

func (db *DB) deleteHWDevice(ctx context.Context, userID, id string) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("delete hw device: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	count, err := lockHWDevicesTx(ctx, tx, userID, id)
	if err != nil {
		return false, fmt.Errorf("delete hw device: %w", err)
	}
	if count == 0 {
		return false, nil
	}
	recheckUsers, err := enqueueValueRecheckTx(ctx, tx, true, `
		SELECT a.id
		  FROM activities a
		 WHERE a.user_id = $2
		   AND ((a.recording_device_id = $1
		         AND EXISTS (SELECT 1 FROM device_value_rules r WHERE r.device_id = $1))
		        OR EXISTS (SELECT 1 FROM activity_value_decisions d
		                    WHERE d.activity_id = a.id AND d.rule_device_id = $1))`,
		id, userID)
	if err != nil {
		return false, fmt.Errorf("delete hw device (queue re-check): %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM devices WHERE id = $1 AND user_id = $2`, id, userID); err != nil {
		return false, fmt.Errorf("delete hw device: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("delete hw device: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return true, nil
}

// DeleteOrphanDevices deletes the devices of every user that no activity uses
// (deviceUses), and returns how many it deleted. A value decision can still
// name such a device as its rule device (the activity's recording device
// changed since); the foreign key clears that reference, so those activities
// are queued for a re-check in the same transaction, as DeleteHWDevice does.
func (db *DB) DeleteOrphanDevices(ctx context.Context) (int64, error) {
	var deleted int64
	err := db.forSelectedUsers(ctx, dbaccount.Upkeep, "SELECT d.user_id"+orphanDevices, func(account context.Context, owner string) error {
		n, err := db.deleteUserOrphans(account, owner)
		deleted += n
		return err
	})
	return deleted, err
}

// orphanDevices selects the devices, aliased as d, that no activity uses.
var orphanDevices = func() string {
	unused := make([]string, len(deviceUses))
	for i, use := range deviceUses {
		unused[i] = `NOT EXISTS (SELECT 1 FROM ` + use.table + ` u WHERE u.` + use.device + ` = d.id)`
	}
	return ` FROM devices d
		WHERE ` + strings.Join(unused, `
		  AND `)
}()

func (db *DB) deleteUserOrphans(ctx context.Context, owner string) (int64, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete orphan devices: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Lock in device order, then check all references in a fresh snapshot:
	// a writer may have committed while the lock was waiting.
	rows, err := tx.Query(ctx, "SELECT d.id"+orphanDevices+" AND d.user_id=$1 ORDER BY d.id FOR UPDATE OF d", owner)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	err = dbaccount.InSystem(ctx, tx, dbaccount.Upkeep, func(ctx context.Context) error {
		rows, err := tx.Query(ctx, "SELECT d.id"+orphanDevices+" AND d.id=ANY($1::uuid[]) AND d.user_id=$2", ids, owner)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("delete orphan devices: recheck: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	recheckUsers, err := enqueueValueRecheckTx(ctx, tx, true, `
		SELECT d.activity_id FROM activity_value_decisions d
		 WHERE d.rule_device_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return 0, fmt.Errorf("delete orphan devices (queue re-check): %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM devices WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return 0, fmt.Errorf("delete orphan devices: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("delete orphan devices: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return tag.RowsAffected(), nil
}

// ListDeviceActivities returns the activities activity_count of a hardware
// device counts, newest first and in pages. afterCursor is an ISO-8601 / RFC3339
// timestamp for keyset pagination (started_at <). A page holds more than limit
// activities if the last ones began at the same time, because the next page
// starts before that time.
func (db *DB) ListDeviceActivities(ctx context.Context, deviceID string, limit int, afterCursor string) ([]DeviceActivitySummary, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT page.* FROM (
			SELECT a.id::text, a.started_at,
			       `+ActivityDisplayTitleSQL("a")+` AS title,
			       a.sport_type, a.distance_m, a.timezone
			FROM (`+deviceOutingsSQL("d.id = $1")+`) outings
			JOIN activities a ON a.id = outings.outing_id
			WHERE $2 = '' OR a.started_at < NULLIF($2, '')::timestamptz
			ORDER BY a.started_at DESC
			FETCH FIRST ($3::bigint) ROWS WITH TIES
		) page
		ORDER BY page.started_at DESC, page.id`,
		deviceID, afterCursor, limit)
	if err != nil {
		return nil, fmt.Errorf("list device activities: %w", err)
	}
	defer rows.Close()

	var items []DeviceActivitySummary
	for rows.Next() {
		var s DeviceActivitySummary
		if err := rows.Scan(&s.ID, &s.StartedAt, &s.Title, &s.SportType, &s.DistanceM, &s.Timezone); err != nil {
			return nil, fmt.Errorf("scan device activity: %w", err)
		}
		items = append(items, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list device activities: %w", err)
	}
	if items == nil {
		items = []DeviceActivitySummary{}
	}
	return items, nil
}

// RecorderActivityIDs replaces multisport parents with their individual legs.
// Selecting from the owned activities once also deduplicates legs that were
// selected alongside their parent.
func (db *DB) RecorderActivityIDs(ctx context.Context, userID string, selected []string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND a.sport_type IS DISTINCT FROM 'multisport'
		  AND (a.id = ANY($2::uuid[]) OR a.parent_id IN (
		    SELECT p.id FROM activities p WHERE p.user_id = $1
		      AND p.id = ANY($2::uuid[]) AND p.sport_type = 'multisport'
		  ))
		ORDER BY a.started_at DESC, a.id`, userID, selected)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ErrRecorderConfigured requires the owner to resolve which model their
// existing settings belong to before splitting a merged recorder.
var ErrRecorderConfigured = errors.New("review the recording device's custom name and rules before reassigning it")

// ReprocessRecordingDevice resolves a recorder from its original file under
// the caller's activity postprocess lock. Reassignment must leave personal
// names, value rules and gear automations on their original device. Gear
// assignments themselves belong to the activity and stay in place.
func (db *DB) ReprocessRecordingDevice(ctx context.Context, activityID string, d model.DeviceUpsert, bulk bool) error {
	if d.Type != "recorder" {
		return errors.New("expected a recording device")
	}
	var users []string
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var oldID string
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(recording_device_id::text, '') FROM activities
			WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, activityID, d.UserID).Scan(&oldID); err != nil {
			return fmt.Errorf("read current recorder: %w", err)
		}
		id, err := upsertHWDevice(ctx, tx, d)
		if err != nil || id == oldID {
			return err
		}
		if oldID != "" {
			// Lock before checking references so concurrent name edits and
			// rule inserts using the device foreign key are serialized.
			var named, referenced bool
			if err := tx.QueryRow(ctx, `
				SELECT COALESCE(custom_name, '') <> '' FROM devices
				WHERE id = $1 AND user_id = $2 FOR UPDATE`, oldID, d.UserID).Scan(&named); err != nil {
				return fmt.Errorf("read recorder name: %w", err)
			}
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (SELECT 1 FROM device_value_rules WHERE user_id = $1 AND device_id = $2)
				    OR EXISTS (SELECT 1 FROM automation_rules
				               WHERE user_id = $1
				                 AND strpos(lower(concat_ws(' ', conditions, condition_groups, branches)), $2::uuid::text) > 0)`,
				d.UserID, oldID).Scan(&referenced); err != nil {
				return fmt.Errorf("read recorder rules: %w", err)
			}
			if named || referenced {
				return ErrRecorderConfigured
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE activities SET recording_device_id = $1 WHERE id = $2 AND user_id = $3`,
			id, activityID, d.UserID); err != nil {
			return fmt.Errorf("reassign recording device: %w", err)
		}
		// The recorder also participates in the evidence used by siblings.
		users, err = enqueueValueRecheckTx(ctx, tx, bulk, `
			SELECT $1::uuid
			UNION
			SELECT a.id FROM recording_group_members m
			JOIN recording_group_members peer ON peer.group_id = m.group_id
			JOIN activities a ON a.id = peer.activity_id
			WHERE m.activity_id = $1 AND a.user_id = $2`, activityID, d.UserID)
		return err
	})
	if err != nil {
		return err
	}
	db.StartQueuedRecompute(ctx, users...)
	return nil
}

// linkHWDevice upserts the device and passes its ID to link in one transaction.
// The device row stays locked until the commit: DeleteOrphanDevices then finds
// the device in use, not an unused one whose link is about to be written.
func (db *DB) linkHWDevice(ctx context.Context, activityID string, d model.DeviceUpsert, link func(q rowQuerier, deviceID string) error) error {
	for attempt := 0; ; attempt++ {
		err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			// The activity names its recorder itself (lock order: lockHWDevicesTx).
			if d.Type == "recorder" {
				if _, err := tx.Exec(ctx, `SELECT FROM activities WHERE id = $1 FOR NO KEY UPDATE`, activityID); err != nil {
					return fmt.Errorf("lock activity: %w", err)
				}
			}
			deviceID, err := upsertHWDevice(ctx, tx, d)
			if err != nil {
				return err
			}
			return link(tx, deviceID)
		})
		if err == nil || !RetryDeadlock(ctx, err, attempt) {
			return err
		}
	}
}

// LinkRecordingDevice upserts the device and assigns it to an activity as the
// one that recorded it.
func (db *DB) LinkRecordingDevice(ctx context.Context, activityID string, d model.DeviceUpsert) error {
	return db.linkHWDevice(ctx, activityID, d, func(q rowQuerier, deviceID string) error {
		if _, err := q.Exec(ctx,
			`UPDATE activities SET recording_device_id = $1 WHERE id = $2`,
			deviceID, activityID,
		); err != nil {
			return fmt.Errorf("link recording device: %w", err)
		}
		return nil
	})
}

// LinkSensorDevice upserts the device and links the activity_sensors row of sr
// to it. Matching priority: serial_number (within the manufacturer family) →
// ant_device_number → manufacturer_id+product_name.
// This intentionally uses field-based matching, NOT array index / device_index.
func (db *DB) LinkSensorDevice(ctx context.Context, activityID string, sr model.SensorRecord, d model.DeviceUpsert) error {
	return db.linkHWDevice(ctx, activityID, d, func(q rowQuerier, deviceID string) error {
		link := sensorDeviceLink(activityID, sr, deviceID)
		if _, err := q.Exec(ctx, link.SQL, link.Arguments...); err != nil {
			return fmt.Errorf("link sensor device: %w", err)
		}
		return nil
	})
}

func sensorDeviceLink(activityID string, sr model.SensorRecord, deviceID string) pgx.QueuedQuery {
	if sr.SerialNumber != nil {
		// Same identity rule as UpsertHWDevice / idx_devices_serial: one
		// activity may carry sensors of different manufacturer families that
		// report the same serial number.
		return pgx.QueuedQuery{
			SQL: `UPDATE activity_sensors SET device_id = $1
			 WHERE activity_id = $2 AND serial_number = $3
			   AND skadia_device_manufacturer_family(manufacturer_id) = skadia_device_manufacturer_family($4)`,
			Arguments: []any{deviceID, activityID, *sr.SerialNumber, int(sr.ManufacturerID)},
		}
	}
	if sr.AntDeviceNumber != nil {
		return pgx.QueuedQuery{
			SQL: `UPDATE activity_sensors SET device_id = $1
			 WHERE activity_id = $2 AND ant_device_number = $3 AND serial_number IS NULL`,
			Arguments: []any{deviceID, activityID, *sr.AntDeviceNumber},
		}
	}
	return pgx.QueuedQuery{
		SQL: `UPDATE activity_sensors SET device_id = $1
			 WHERE activity_id = $2
			   AND manufacturer_id = $3
			   AND product_name = $4
			   AND serial_number IS NULL AND ant_device_number IS NULL`,
		Arguments: []any{deviceID, activityID, sr.ManufacturerID, sr.ProductName},
	}
}

// deviceLinks restore the devices of replaced sensor and app rows.
type deviceLinks struct{ sensors, apps []pgx.QueuedQuery }

// deviceLinksTx reads the devices of an activity's sensors and apps before their
// rows are replaced. Without them the new rows would name no device until they
// are linked again, and DeleteOrphanDevices could take the device away. The
// devices stay locked, so that none is merged or deleted before the commit.
func deviceLinksTx(ctx context.Context, tx pgx.Tx, activityID string) (deviceLinks, error) {
	var links deviceLinks
	// A merge that ended while the lock was waiting has moved the rows to
	// another device: look again until all of them are locked.
	locked := []string{}
	for {
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT used.device_id::text FROM (`+sensorUsesSQL()+`) used
			WHERE used.activity_id = $1 AND used.device_id <> ALL($2::uuid[])`, activityID, locked)
		if err != nil {
			return links, fmt.Errorf("read devices: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return links, fmt.Errorf("read devices: %w", err)
		}
		if len(ids) == 0 {
			if len(locked) == 0 {
				return links, nil
			}
			break
		}
		if _, err := tx.Exec(ctx, `SELECT FROM devices WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, ids); err != nil {
			return links, fmt.Errorf("lock devices: %w", err)
		}
		locked = append(locked, ids...)
	}

	var deviceID string
	var sr model.SensorRecord
	rows, err := tx.Query(ctx, `
		SELECT device_id::text, serial_number, ant_device_number, COALESCE(manufacturer_id, 0), COALESCE(product_name, '')
		FROM activity_sensors WHERE activity_id = $1 AND device_id IS NOT NULL ORDER BY id`, activityID)
	if err != nil {
		return links, fmt.Errorf("read sensor devices: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&deviceID, &sr.SerialNumber, &sr.AntDeviceNumber, &sr.ManufacturerID, &sr.ProductName}, func() error {
		links.sensors = append(links.sensors, sensorDeviceLink(activityID, sr, deviceID))
		return nil
	}); err != nil {
		return links, fmt.Errorf("read sensor devices: %w", err)
	}
	var applicationID []byte
	rows, err = tx.Query(ctx, `
		SELECT device_id::text, application_id
		FROM activity_developer_apps WHERE activity_id = $1 AND device_id IS NOT NULL`, activityID)
	if err != nil {
		return links, fmt.Errorf("read app devices: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&deviceID, &applicationID}, func() error {
		links.apps = append(links.apps, developerAppDeviceLink(activityID, applicationID, deviceID))
		return nil
	}); err != nil {
		return links, fmt.Errorf("read app devices: %w", err)
	}
	return links, nil
}
