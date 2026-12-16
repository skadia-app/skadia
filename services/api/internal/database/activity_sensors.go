package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// devAppDeviceIndex is a sentinel device index for developer apps,
// placed after all ANT+/BLE sensors (which use 0-254).
const devAppDeviceIndex = 999

func (db *DB) InsertSensors(ctx context.Context, activityID string, sensors []model.SensorRecord) error {
	if len(sensors) == 0 {
		return nil
	}

	batch := &pgx.Batch{}
	for _, s := range sensors {
		batch.Queue(`
			INSERT INTO activity_sensors (
				activity_id, device_index, serial_number, ant_device_number, source_type,
				antplus_device_type, all_device_types,
				manufacturer, manufacturer_id, garmin_product, garmin_product_id,
				product_name, software_version, hardware_version,
				battery_status, battery_voltage
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
			activityID, s.DeviceIndex, s.SerialNumber, s.AntDeviceNumber, s.SourceType,
			nilIfEmpty(s.AntplusDeviceType), s.AllDeviceTypes,
			nilIfEmpty(s.Manufacturer), nilIfZeroI16(s.ManufacturerID),
			nilIfEmpty(s.GarminProduct), nilIfZeroI32(s.GarminProductID),
			nilIfEmpty(s.ProductName), nilIfZeroF64(s.SoftwareVersion),
			nilIfZeroI16(s.HardwareVersion),
			nilIfEmpty(s.BatteryStatus), nilIfZeroF64(s.BatteryVoltage),
		)
	}

	br := db.Pool.SendBatch(ctx, batch)
	defer br.Close()

	for range sensors {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("insert sensor: %w", err)
		}
	}
	return nil
}

func (db *DB) GetSensors(ctx context.Context, activityID string) ([]model.SensorResponse, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT s.id, s.device_index, s.source_type, s.antplus_device_type, s.all_device_types,
			s.manufacturer, s.product_name, s.serial_number, s.ant_device_number,
			s.software_version, s.battery_status, s.device_id,
			COALESCE(d.custom_name, d.product_name) AS device_display_name
		FROM activity_sensors s
		LEFT JOIN devices d ON d.id = s.device_id
		WHERE s.activity_id = $1
		ORDER BY s.device_index`,
		activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("get sensors: %w", err)
	}
	defer rows.Close()

	// Collect raw rows, then dedup by device_id (RC3: legacy activities may have
	// multiple rows for the same physical sensor with different device_types).
	type rawSensor struct {
		resp       model.SensorResponse
		deviceName *string
	}
	var raws []rawSensor

	for rows.Next() {
		var rs rawSensor
		var primaryType, manufacturer, productName, batteryStatus *string
		var allTypes []string
		var swVersion *float64

		if err := rows.Scan(
			&rs.resp.ID, &rs.resp.DeviceIndex, &rs.resp.SourceType, &primaryType, &allTypes,
			&manufacturer, &productName, &rs.resp.SerialNumber, &rs.resp.AntDeviceNumber,
			&swVersion, &batteryStatus, &rs.resp.DeviceID,
			&rs.deviceName,
		); err != nil {
			return nil, fmt.Errorf("scan sensor: %w", err)
		}

		if primaryType != nil {
			rs.resp.PrimaryType = *primaryType
			rs.resp.PrimaryTypeLabel = sensorTypeLabel(rs.resp.PrimaryType)
		}
		if manufacturer != nil {
			rs.resp.Manufacturer = *manufacturer
		}
		// Product name priority: devices table (resolved) > activity_sensors (raw FIT)
		if rs.deviceName != nil && *rs.deviceName != "" {
			rs.resp.ProductName = *rs.deviceName
		} else if productName != nil {
			rs.resp.ProductName = *productName
		}
		if batteryStatus != nil {
			rs.resp.BatteryStatus = *batteryStatus
		}
		rs.resp.AllTypes = allTypes
		if rs.resp.AllTypes == nil {
			rs.resp.AllTypes = []string{}
		}
		if swVersion != nil {
			rs.resp.SoftwareVersion = fmt.Sprintf("%.1f", *swVersion)
		}

		raws = append(raws, rs)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get sensors: %w", err)
	}

	// Dedup: merge rows with same device_id into one response (RC3).
	sensors := make([]model.SensorResponse, 0, len(raws))
	seen := map[string]int{} // device_id → index in sensors
	for _, rs := range raws {
		if rs.resp.DeviceID != nil && *rs.resp.DeviceID != "" {
			if idx, ok := seen[*rs.resp.DeviceID]; ok {
				// Merge: add device types from this row
				for _, dt := range rs.resp.AllTypes {
					if !slices.Contains(sensors[idx].AllTypes, dt) {
						sensors[idx].AllTypes = append(sensors[idx].AllTypes, dt)
					}
				}
				if sensors[idx].SerialNumber == nil && rs.resp.SerialNumber != nil {
					sensors[idx].SerialNumber = rs.resp.SerialNumber
				}
				if sensors[idx].AntDeviceNumber == nil && rs.resp.AntDeviceNumber != nil {
					sensors[idx].AntDeviceNumber = rs.resp.AntDeviceNumber
				}
				if sensors[idx].BatteryStatus == "" && rs.resp.BatteryStatus != "" {
					sensors[idx].BatteryStatus = rs.resp.BatteryStatus
				}
				continue
			}
			seen[*rs.resp.DeviceID] = len(sensors)
		}
		sensors = append(sensors, rs.resp)
	}

	// Append developer apps after physical sensors.
	devApps, err := db.GetDeveloperAppsForActivity(ctx, activityID)
	if err != nil {
		return nil, fmt.Errorf("get developer apps for sensors: %w", err)
	}

	for _, app := range devApps {
		// Skip devices already represented by a sensor or another app.
		if app.DeviceID != nil && *app.DeviceID != "" {
			if _, exists := seen[*app.DeviceID]; exists {
				continue
			}
			seen[*app.DeviceID] = len(sensors)
		}

		resp := model.SensorResponse{
			ID:          app.ID,
			DeviceIndex: devAppDeviceIndex,
			SourceType:  "app",
			DeviceID:    app.DeviceID,
			AllTypes:    []string{},
		}
		if app.AppCategory != nil {
			resp.PrimaryType = *app.AppCategory
			resp.PrimaryTypeLabel = sensorTypeLabel(*app.AppCategory)
			resp.AllTypes = []string{*app.AppCategory}
		}
		if app.AppName != nil {
			resp.ProductName = *app.AppName
		}
		resp.SerialText = app.SerialNumber

		sensors = append(sensors, resp)
	}

	if sensors == nil {
		sensors = []model.SensorResponse{}
	}
	return sensors, nil
}

var sensorLabels = map[string]string{
	"heart_rate":                 "Herzfrequenzsensor",
	"bike_speed":                 "Geschwindigkeitssensor",
	"bike_cadence":               "Trittfrequenzsensor",
	"bike_speed_cadence":         "Geschwindigkeits-/Trittfrequenzsensor",
	"bike_power":                 "Leistungsmesser",
	"stride_speed_distance":      "Laufpod / Running Dynamics",
	"radar":                      "Rückwärtsradar",
	"bike_radar":                 "Rückwärtsradar",
	"shift":                      "Schaltung (Di2 / eTap)",
	"shifting":                   "Schaltung (Di2 / eTap)",
	"environment_sensor_legacy":  "Temperatursensor",
	"env_sensor":                 "Temperatursensor",
	"multi_sport_speed_distance": "Multi-Sport Sensor",
	"muscle_oxygen":              "Muskel-Sauerstoffsensor",
	"lights":                     "Fahrradbeleuchtung",
	"weight_scale":               "Waage",
	"fitness_equipment":          "Fitnessgerät",
	"app_running_power":          "Lauf-Leistungsmesser",
	"app_swim_goggle":            "Schwimmbrille",
	"app_bike_power":             "Rad-Leistungsmesser (App)",
	"app_wearable":               "Wearable-App",
	"app_biometric":              "Biometrie-Sensor",
}

func sensorTypeLabel(deviceType string) string {
	if label, ok := sensorLabels[deviceType]; ok {
		return label
	}
	return deviceType
}

// DeleteSensors removes all sensor records for an activity.
func (db *DB) DeleteSensors(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM activity_sensors WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete sensors: %w", err)
	}
	return nil
}
