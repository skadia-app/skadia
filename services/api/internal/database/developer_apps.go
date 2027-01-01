package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// DeveloperAppRow is the DB projection of activity_developer_apps for a single activity.
type DeveloperAppRow struct {
	ID            string
	ApplicationID []byte
	AppName       *string
	AppCategory   *string
	SerialNumber  *string
	DeviceID      *string
}

// InsertDeveloperApps inserts developer app records for an activity.
// If apps is empty, it returns immediately. On conflict, app_name and app_category
// are updated from the registry so that re-imports or registry upgrades propagate
// the latest values. serial_number and device_id are intentionally excluded from
// the update — they come from other sources and must not be overwritten here.
func (db *DB) InsertDeveloperApps(ctx context.Context, activityID string, apps []model.DeveloperAppRecord) error {
	if len(apps) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	queueDeveloperApps(batch, activityID, apps)
	return db.Pool.SendBatch(ctx, batch).Close()
}

func queueDeveloperApps(batch *pgx.Batch, activityID string, apps []model.DeveloperAppRecord) {
	for _, app := range apps {
		batch.Queue(`
			INSERT INTO activity_developer_apps (activity_id, application_id, app_name, app_category, serial_number)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (activity_id, application_id) DO UPDATE
			    SET app_name = EXCLUDED.app_name,
			        app_category = EXCLUDED.app_category`,
			activityID,
			app.ApplicationID,
			nilIfEmpty(app.AppName),
			nilIfEmpty(app.AppCategory),
			nilIfEmpty(app.SerialNumber),
		)
	}
}

// LinkDeveloperAppDevice upserts the device of an app that the user's activity
// used and links the two. The category is its device type, which marks it as an
// app. A sensor of the same name without manufacturer, serial number and ANT
// number shares the device. The ID of an export program gets no device.
func (db *DB) LinkDeveloperAppDevice(ctx context.Context, userID, activityID string, app model.DeveloperAppRecord, seenAt time.Time) error {
	if model.IsExportApp(app.ApplicationID) {
		return nil
	}
	d := model.DeviceUpsert{UserID: userID, Type: "sensor", ProductName: app.AppName, DeviceTypes: []string{app.AppCategory}, SeenAt: seenAt}
	return db.linkHWDevice(ctx, activityID, d, func(q rowQuerier, deviceID string) error {
		link := developerAppDeviceLink(activityID, app.ApplicationID, deviceID)
		if _, err := q.Exec(ctx, link.SQL, link.Arguments...); err != nil {
			return fmt.Errorf("link developer app device: %w", err)
		}
		return nil
	})
}

func developerAppDeviceLink(activityID string, applicationID []byte, deviceID string) pgx.QueuedQuery {
	return pgx.QueuedQuery{
		SQL:       `UPDATE activity_developer_apps SET device_id = $1 WHERE activity_id = $2 AND application_id = $3`,
		Arguments: []any{deviceID, activityID, applicationID},
	}
}

// GetDeveloperAppsForActivity returns all developer app rows for a given activity,
// ordered by app_name.
func (db *DB) GetDeveloperAppsForActivity(ctx context.Context, activityID string) ([]DeveloperAppRow, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, application_id, app_name, app_category, serial_number, device_id
		FROM activity_developer_apps
		WHERE activity_id = $1
		ORDER BY app_name`,
		activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("get developer apps for activity: %w", err)
	}
	defer rows.Close()

	var result []DeveloperAppRow
	for rows.Next() {
		var row DeveloperAppRow
		if err := rows.Scan(&row.ID, &row.ApplicationID, &row.AppName, &row.AppCategory, &row.SerialNumber, &row.DeviceID); err != nil {
			return nil, fmt.Errorf("scan developer app row: %w", err)
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
