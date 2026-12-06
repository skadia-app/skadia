package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func hwDeviceTestUser(t *testing.T, db *DB) string {
	t.Helper()
	ctx := context.Background()
	var userID string
	username := "hw-device-" + uuid.NewString()
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func upsertHWDeviceForTest(t *testing.T, db *DB, d model.DeviceUpsert) string {
	t.Helper()
	id, err := db.UpsertHWDevice(context.Background(), d)
	if err != nil {
		t.Fatalf("UpsertHWDevice(%s mfr=%d): %v", d.ProductName, d.ManufacturerID, err)
	}
	if id == "" {
		t.Fatalf("UpsertHWDevice(%s mfr=%d) returned empty id", d.ProductName, d.ManufacturerID)
	}
	return id
}

func TestUpsertHWDevice_SameSerialOtherManufacturerGetsOwnDevice(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)

	serial := int64(424242)
	seen := time.Date(2024, 5, 1, 8, 0, 0, 0, time.UTC)

	first := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "recorder",
		Manufacturer: "Garmin", ManufacturerID: 1,
		ProductName: "Test Recorder A", ProductID: 1001,
		SerialNumber: &serial, SeenAt: seen,
	})
	second := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "recorder",
		Manufacturer: "Wahoo Fitness", ManufacturerID: 32,
		ProductName: "Test Recorder B", ProductID: 31,
		SerialNumber: &serial, SeenAt: seen.Add(24 * time.Hour),
	})
	if second == first {
		t.Fatalf("second manufacturer reused device %s, want its own device", first)
	}

	// The first device is untouched by the second import.
	var name, mfr string
	var mfrID, productID int
	var lastSeen time.Time
	if err := db.Pool.QueryRow(ctx, `
		SELECT product_name, manufacturer, manufacturer_id, product_id, last_seen_at
		FROM devices WHERE id = $1`, first).Scan(&name, &mfr, &mfrID, &productID, &lastSeen); err != nil {
		t.Fatalf("read first device: %v", err)
	}
	if name != "Test Recorder A" || mfr != "Garmin" || mfrID != 1 || productID != 1001 {
		t.Fatalf("first device changed: name=%q mfr=%q mfr_id=%d product_id=%d", name, mfr, mfrID, productID)
	}
	if !lastSeen.Equal(seen) {
		t.Fatalf("first device last_seen_at = %v, want %v", lastSeen, seen)
	}

	// Re-importing either recorder keeps resolving to its own device.
	if again := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "recorder",
		Manufacturer: "Wahoo Fitness", ManufacturerID: 32,
		ProductName: "Test Recorder B", ProductID: 31,
		SerialNumber: &serial, SeenAt: seen,
	}); again != second {
		t.Fatalf("re-import of second recorder = %s, want %s", again, second)
	}
	if again := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "recorder",
		Manufacturer: "Garmin", ManufacturerID: 1,
		ProductName: "Test Recorder A", ProductID: 1001,
		SerialNumber: &serial, SeenAt: seen,
	}); again != first {
		t.Fatalf("re-import of first recorder = %s, want %s", again, first)
	}

	var count int
	if err := db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM devices WHERE user_id = $1 AND serial_number = $2`, userID, serial,
	).Scan(&count); err != nil {
		t.Fatalf("count devices: %v", err)
	}
	if count != 2 {
		t.Fatalf("devices with serial = %d, want 2", count)
	}
}

func TestUpsertHWDevice_ManufacturerFamilySharesDevice(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)

	serial := int64(515151)
	seen := time.Date(2024, 6, 1, 8, 0, 0, 0, time.UTC)

	base := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "sensor", SourceType: "antplus",
		Manufacturer: "Garmin", ManufacturerID: 1,
		ProductName: "Test Sensor", ProductID: 2000,
		SerialNumber: &serial, SeenAt: seen,
	})
	// IDs the same physical device reports across files: dynastream_oem,
	// dynastream, tacx, invalid (uint16 and signed 16-bit) and unknown.
	for _, mfrID := range []int{13, 14, 89, 65535, -1, 0} {
		got := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
			UserID: userID, Type: "sensor", SourceType: "antplus",
			ManufacturerID: mfrID,
			SerialNumber:   &serial, SeenAt: seen,
		})
		if got != base {
			t.Errorf("manufacturer_id %d resolved to %s, want family device %s", mfrID, got, base)
		}
	}

	// Another manufacturer outside the family with the same serial, and a
	// third one, each get their own device.
	other := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "sensor", SourceType: "antplus",
		Manufacturer: "Other A", ManufacturerID: 7,
		ProductName: "Other Sensor A", SerialNumber: &serial, SeenAt: seen,
	})
	third := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "sensor", SourceType: "antplus",
		Manufacturer: "Other B", ManufacturerID: 263,
		ProductName: "Other Sensor B", SerialNumber: &serial, SeenAt: seen,
	})
	if other == base || third == base || other == third {
		t.Fatalf("devices not separated: family=%s other=%s third=%s", base, other, third)
	}

	// Same serial for another user stays isolated.
	otherUser := hwDeviceTestUser(t, db)
	if got := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: otherUser, Type: "sensor", SourceType: "antplus",
		Manufacturer: "Garmin", ManufacturerID: 1,
		ProductName: "Test Sensor", SerialNumber: &serial, SeenAt: seen,
	}); got == base {
		t.Fatalf("other user reused device %s", base)
	}
}
