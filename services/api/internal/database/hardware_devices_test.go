package database

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

func TestUpsertHWDevice_ExportedRecorderUsesNameIndex(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)
	serial := int64(12345)
	d := model.DeviceUpsert{
		UserID: userID, Type: "recorder", ManufacturerID: 255, ProductID: 65535,
		ProductName: "Example A", SerialNumber: &serial,
	}
	first := upsertHWDeviceForTest(t, db, d)
	d.ProductName = "Example B"
	second := upsertHWDeviceForTest(t, db, d)
	d.SerialNumber = nil
	if first == second || upsertHWDeviceForTest(t, db, d) != second {
		t.Fatal("exported models must match the same name key with or without a serial")
	}
	d.ProductName = "Example A"
	if got := upsertHWDeviceForTest(t, db, d); got != first {
		t.Fatalf("first model = %s, want %s", got, first)
	}
	for _, recorder := range []struct{ manufacturer, product int }{{32, 65535}, {255, 7}} {
		d.ManufacturerID, d.ProductID = recorder.manufacturer, recorder.product
		d.SerialNumber = &serial
		d.ProductName = "Example A"
		id := upsertHWDeviceForTest(t, db, d)
		d.ProductName = "Example Revised"
		if got := upsertHWDeviceForTest(t, db, d); got != id || id == first {
			t.Fatalf("stable serial for %+v: %s, want %s", recorder, got, id)
		}
	}
	d.Type, d.ProductID = "sensor", 65535
	d.SourceType = "bluetooth"
	id := upsertHWDeviceForTest(t, db, d)
	d.ProductName = "Sensor Revised"
	if got := upsertHWDeviceForTest(t, db, d); got != id {
		t.Fatal("sensor identity changed")
	}
}

func TestLinkSensorDevice_SameSerialDifferentFamiliesInOneActivity(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)

	var activityID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'cycling', now())
		RETURNING id`, userID).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	serial := int64(616161)
	seen := time.Date(2024, 7, 1, 8, 0, 0, 0, time.UTC)
	sensors := []model.SensorRecord{
		{DeviceIndex: 1, SerialNumber: &serial, SourceType: "antplus", ManufacturerID: 1, ProductName: "Family Sensor"},
		{DeviceIndex: 2, SerialNumber: &serial, SourceType: "antplus", ManufacturerID: 32, ProductName: "Other Sensor"},
	}
	if _, err := db.ReplaceRecordingRows(ctx, userID, activityID, &model.ActivityData{Sensors: sensors}, &model.ActivityData{}, RecordingRows{Sensors: true}); err != nil {
		t.Fatalf("replace recording rows: %v", err)
	}

	want := map[int16]string{}
	for _, s := range sensors {
		d := model.DeviceUpsert{
			UserID: userID, Type: "sensor", SourceType: "antplus",
			ManufacturerID: int(s.ManufacturerID), ProductName: s.ProductName,
			SerialNumber: s.SerialNumber, SeenAt: seen,
		}
		if err := db.LinkSensorDevice(ctx, activityID, s, d); err != nil {
			t.Fatalf("LinkSensorDevice(mfr=%d): %v", s.ManufacturerID, err)
		}
		want[s.DeviceIndex] = upsertHWDeviceForTest(t, db, d)
	}
	if want[1] == want[2] {
		t.Fatalf("both sensors resolved to device %s", want[1])
	}

	rows, err := db.Pool.Query(ctx,
		`SELECT device_index, device_id::text FROM activity_sensors WHERE activity_id = $1`, activityID)
	if err != nil {
		t.Fatalf("read sensors: %v", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var idx int16
		var deviceID *string
		if err := rows.Scan(&idx, &deviceID); err != nil {
			t.Fatalf("scan: %v", err)
		}
		n++
		if deviceID == nil || *deviceID != want[idx] {
			t.Errorf("sensor %d linked to %v, want %s", idx, deviceID, want[idx])
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if n != 2 {
		t.Fatalf("sensor rows = %d, want 2", n)
	}
}

// TestHWDeviceInsertSerialSQL_ConflictStaysInFamily exercises the ON CONFLICT
// branch directly (UpsertHWDevice normally finds the row in its lookup first;
// the conflict path covers concurrent imports).
func TestHWDeviceInsertSerialSQL_ConflictStaysInFamily(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)

	serial := int64(818181)
	seen := time.Date(2024, 8, 1, 8, 0, 0, 0, time.UTC)
	existing := upsertHWDeviceForTest(t, db, model.DeviceUpsert{
		UserID: userID, Type: "recorder",
		Manufacturer: "Garmin", ManufacturerID: 1,
		ProductName: "Family Recorder", ProductID: 3000,
		SerialNumber: &serial, SeenAt: seen,
	})

	insert := func(mfrID int, name string) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, hwDeviceInsertSerialSQL,
			userID, "recorder", "Some Maker", mfrID, name, 1,
			serial, nil, []string{}, "", seen.Add(time.Hour),
		).Scan(&id); err != nil {
			t.Fatalf("insert mfr=%d: %v", mfrID, err)
		}
		return id
	}

	// Same family, different manufacturer_id: the conflict resolves to the
	// existing row and keeps its manufacturer fields.
	if got := insert(14, "Family Recorder"); got != existing {
		t.Fatalf("same-family conflict returned %s, want existing %s", got, existing)
	}
	var mfrID int
	var mfr string
	if err := db.Pool.QueryRow(ctx,
		`SELECT manufacturer_id, manufacturer FROM devices WHERE id = $1`, existing,
	).Scan(&mfrID, &mfr); err != nil {
		t.Fatalf("read existing: %v", err)
	}
	if mfrID != 1 || mfr != "Garmin" {
		t.Fatalf("existing manufacturer changed to %d/%q", mfrID, mfr)
	}

	// Another family never hits the conflict: it inserts a new row.
	if got := insert(32, "Other Recorder"); got == existing {
		t.Fatalf("other-family insert merged into %s", existing)
	}
}

// A device lists a multisport activity once, whichever of its legs it was part
// of, and counts as many activities as all pages of the list hold.
func TestDeviceActivitiesCountOutings(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	id := seed.Activities
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	device := func(user, kind string) string {
		return upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: user, Type: kind, ProductName: "Device", SourceType: "antplus"})
	}
	recorder, sensor := device(seed.UserID, "recorder"), device(seed.UserID, "sensor")
	otherRecorder, unused := device(seed.OtherID, "recorder"), device(seed.OtherID, "sensor")
	record := func(device string, names ...string) {
		t.Helper()
		for _, name := range names {
			exec(`UPDATE activities SET recording_device_id = $2 WHERE id = $1`, id[name], device)
		}
	}
	wear := func(names ...string) {
		t.Helper()
		for _, name := range names {
			exec(`INSERT INTO activity_sensors (activity_id, device_index, source_type, device_id) VALUES ($1, 1, 'antplus', $2)`, id[name], sensor)
		}
	}
	record(recorder, "ride", "skiing", "triathlon", "triathlon swim", "triathlon change 1", "triathlon bike", "duathlon run 1", "duathlon run 2",
		"partial bike", "source")
	record(otherRecorder, "other ride", "other triathlon run")
	wear("triathlon bike", "triathlon run", "duathlon", "ride")
	exec(`INSERT INTO activity_developer_apps (activity_id, application_id, device_id) VALUES ($1, '\x01', $2), ($3, '\x01', $2)`,
		id["triathlon run"], sensor, id["partial run"])
	// The page of two ends between activities that began at the same time.
	exec(`UPDATE activities SET started_at = (SELECT started_at FROM activities WHERE id = $1) WHERE id = $2`, id["ride"], id["skiing"])

	for _, tt := range []struct {
		name, user, device string
		want               []string
	}{
		{"recorder", seed.UserID, recorder, []string{"source", "partial", "duathlon", "ride", "skiing", "triathlon"}},
		{"sensor", seed.UserID, sensor, []string{"partial", "duathlon", "ride", "triathlon"}},
		{"recorder of the other account", seed.OtherID, otherRecorder, []string{"other ride", "other triathlon"}},
		{"unused", seed.OtherID, unused, nil},
	} {
		for _, limit := range []int{1, 2, 3, 4, 50} {
			var got []string
			for after := ""; ; {
				page, err := db.ListDeviceActivities(ctx, tt.device, limit, after)
				if err != nil {
					t.Fatal(err)
				}
				for _, activity := range page {
					got = append(got, activity.ID)
				}
				if len(page) < limit {
					break
				}
				after = page[len(page)-1].StartedAt.Format(time.RFC3339Nano)
			}
			var want []string
			for _, name := range tt.want {
				want = append(want, id[name])
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s in pages of %d: %v, want %v", tt.name, limit, got, want)
			}
		}
		one, err := db.GetHWDevice(ctx, tt.device)
		if err != nil || one == nil || one.ActivityCount != len(tt.want) {
			t.Errorf("%s: %+v, %v; want %d activities", tt.name, one, err, len(tt.want))
		}
		for _, kind := range []string{"", one.Type} {
			devices, err := db.ListHWDevices(ctx, tt.user, kind)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(devices, func(d model.Device) bool { return d.ID == tt.device })
			if want := map[string]int{"": 2}[kind]; i < 0 || devices[i].ActivityCount != len(tt.want) || len(devices) != max(want, 1) {
				t.Errorf("%s in the list of type %q: %+v; want %d activities", tt.name, kind, devices, len(tt.want))
			}
		}
	}
	page, err := db.ListDeviceActivities(ctx, recorder, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(page, func(a, b DeviceActivitySummary) int { return b.StartedAt.Compare(a.StartedAt) }) {
		t.Errorf("activities are not sorted by their start: %+v", page)
	}
	if last := page[len(page)-1]; last.SportType != "multisport" || last.DistanceM == nil || *last.DistanceM != 52000 {
		t.Errorf("triathlon is listed as %+v, want the whole activity", last)
	}
}

// The cleanup keeps a device that only one kind of reference still uses, with
// the name its owner gave it, and deletes the one without any.
func TestDeleteOrphanDevicesKeepsUsedDevices(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)
	var activityID string
	if err := db.Pool.QueryRow(t.Context(), `
		INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'cycling', now()) RETURNING id`, userID).Scan(&activityID); err != nil {
		t.Fatal(err)
	}
	link := map[string]string{
		"recorder": `UPDATE activities SET recording_device_id = $2 WHERE id = $1`,
		"sensor":   `INSERT INTO activity_sensors (activity_id, device_index, source_type, device_id) VALUES ($1, 1, 'antplus', $2)`,
		"app":      `INSERT INTO activity_developer_apps (activity_id, application_id, app_name, device_id) VALUES ($1, '\x01', 'app', $2)`,
		"unused":   "",
	}
	for name, query := range link {
		kind := "sensor"
		if name == "recorder" {
			kind = name
		}
		id := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: userID, Type: kind, ProductName: name, SourceType: "antplus"})
		if _, err := db.Pool.Exec(t.Context(), `UPDATE devices SET custom_name = 'My ' || product_name WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if query != "" {
			if _, err := db.Pool.Exec(t.Context(), query, activityID, id); err != nil {
				t.Fatal(err)
			}
		}
	}

	if n, err := strictDB(t).DeleteOrphanDevices(t.Context()); err != nil || n < 1 {
		t.Fatalf("DeleteOrphanDevices = %d, %v", n, err)
	}
	devices, err := db.ListHWDevices(t.Context(), userID, "")
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, d := range devices {
		if d.CustomName == nil || *d.CustomName != "My "+*d.ProductName || d.ActivityCount != 1 {
			t.Errorf("device after the cleanup: %+v", d)
		}
		left = append(left, *d.ProductName)
	}
	slices.Sort(left)
	if want := []string{"app", "recorder", "sensor"}; !slices.Equal(left, want) {
		t.Errorf("devices left: %v, want %v", left, want)
	}
}

func TestMergeHWDevicesCoversBothPeriods(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)
	early, late := time.Date(2024, 5, 1, 8, 0, 0, 0, time.UTC), time.Date(2025, 5, 1, 8, 0, 0, 0, time.UTC)
	for _, sourceIsLater := range []bool{true, false} {
		source := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: userID, Type: "sensor", ProductName: "Source", SourceType: "antplus", SeenAt: early})
		target := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: userID, Type: "sensor", ProductName: "Target", SourceType: "antplus", SeenAt: late})
		if sourceIsLater {
			source, target = target, source
		}
		if err := db.MergeHWDevices(t.Context(), userID, source, target); err != nil {
			t.Fatal(err)
		}
		merged, err := db.GetHWDevice(t.Context(), target)
		if err != nil || merged == nil {
			t.Fatalf("merged device: %+v, %v", merged, err)
		}
		if !merged.FirstSeenAt.Equal(early) || !merged.LastSeenAt.Equal(late) {
			t.Errorf("source later %v: seen from %v to %v, want %v to %v", sourceIsLater, merged.FirstSeenAt, merged.LastSeenAt, early, late)
		}
		if _, err := db.DeleteHWDevice(t.Context(), userID, target); err != nil {
			t.Fatal(err)
		}
	}
}

// A device that is deleted after the lookup has found it is created again.
func TestUpsertHWDeviceWhileItIsDeleted(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)
	d := model.DeviceUpsert{UserID: userID, Type: "sensor", ProductName: "Unused", SourceType: "antplus"}
	old := upsertHWDeviceForTest(t, db, d)

	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck // a no-op after the commit
	var pid int
	if err := tx.QueryRow(t.Context(), `DELETE FROM devices WHERE id = $1 RETURNING pg_backend_pid()`, old).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	type result struct {
		id  string
		err error
	}
	done := make(chan result, 1)
	go func() {
		id, err := db.UpsertHWDevice(t.Context(), d)
		done <- result{id, err}
	}()
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
		if err := db.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if device, err := db.GetHWDevice(t.Context(), got.id); err != nil || device == nil || got.id == old {
		t.Fatalf("upsert returned %s (deleted %s): %+v, %v", got.id, old, device, err)
	}
}

// While two devices are merged, an import uses the one that goes away. Neither
// ends the other with a deadlock, and no sensor is left without a device.
func TestLinkSensorsWhileTheirDeviceIsMerged(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	serial := int64(515151)
	sensor := model.SensorRecord{DeviceIndex: 1, SerialNumber: &serial, SourceType: "antplus", ManufacturerID: 1, ProductName: "Source"}
	for _, tt := range []struct {
		name   string
		linked bool // before the merge
		run    func(user, activity string, d model.DeviceUpsert) error
		target bool // the sensor must follow the merge
	}{
		{"link again", true, func(_, activity string, d model.DeviceUpsert) error {
			return db.LinkSensorDevice(t.Context(), activity, sensor, d)
		}, false},
		{"first link", false, func(_, activity string, d model.DeviceUpsert) error {
			return db.LinkSensorDevice(t.Context(), activity, sensor, d)
		}, false},
		{"replace the rows", true, func(user, activity string, _ model.DeviceUpsert) error {
			_, err := db.ReplaceRecordingRows(t.Context(), user, activity, &model.ActivityData{Sensors: []model.SensorRecord{sensor}}, &model.ActivityData{}, RecordingRows{Sensors: true})
			return err
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			userID := hwDeviceTestUser(t, db)
			d := model.DeviceUpsert{UserID: userID, Type: "sensor", SourceType: "antplus", ManufacturerID: 1, ProductName: "Source", SerialNumber: &serial}
			source := upsertHWDeviceForTest(t, db, d)
			target := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: userID, Type: "sensor", SourceType: "antplus", ProductName: "Target"})
			ids := insertRuleInputActivities(t, db.Pool, userID, 2)
			activity, other := ids[0], ids[1]
			var link *string
			if tt.linked {
				link = &source
			}
			if _, err := db.Pool.Exec(t.Context(), `
				INSERT INTO activity_sensors (activity_id, device_index, source_type, serial_number, manufacturer_id, product_name, device_id)
				VALUES ($1, 1, 'antplus', $2, 1, 'Source', $3)`, activity, serial, link); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(t.Context(), `
				INSERT INTO activity_developer_apps (activity_id, application_id, device_id) VALUES ($1, '\x01', $2)`, other, source); err != nil {
				t.Fatal(err)
			}

			// Holding a row the merge has to move stops it in the middle.
			tx, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck // a no-op after the commit
			if _, err := tx.Exec(t.Context(), `SELECT FROM activity_developer_apps WHERE activity_id = $1 FOR UPDATE`, other); err != nil {
				t.Fatal(err)
			}
			merged, imported := make(chan error, 1), make(chan error, 1)
			go func() { merged <- db.mergeHWDevices(t.Context(), userID, source, target) }()
			waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
			go func() { imported <- tt.run(userID, activity, d) }()
			// PostgreSQL looks for a deadlock once, a second after a transaction
			// began to wait. After that, only the merge can find one.
			select {
			case err := <-imported:
				imported <- err
			case <-time.After(1200 * time.Millisecond):
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-merged; err != nil {
				t.Errorf("merge: %v", err)
			}
			if err := <-imported; err != nil {
				t.Errorf("import: %v", err)
			}

			var got string
			if err := db.Pool.QueryRow(t.Context(), `SELECT COALESCE(device_id::text, '') FROM activity_sensors WHERE activity_id = $1`, activity).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == "" || got == source || tt.target && got != target {
				t.Errorf("the sensor is linked to %q; source %s, target %s", got, source, target)
			}
		})
	}
}

// A transaction that has locked an activity can still name the recorder of that
// activity, also while the recorder is being merged or deleted.
func TestDeviceChangesLockActivitiesFirst(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for name, change := range map[string]func(user, device, other string) error{
		"merge": func(user, device, other string) error { return db.mergeHWDevices(t.Context(), user, device, other) },
		"delete": func(user, device, _ string) error {
			_, err := db.deleteHWDevice(t.Context(), user, device)
			return err
		},
	} {
		for _, first := range []string{"activities", "activity_value_decisions"} {
			t.Run(name+" after "+first, func(t *testing.T) {
				userID := hwDeviceTestUser(t, db)
				device := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: userID, Type: "recorder", ProductName: "Used"})
				other := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: userID, Type: "recorder", ProductName: "Other"})
				activity := insertRuleInputActivities(t, db.Pool, userID, 1)[0]
				if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET recording_device_id = $2 WHERE id = $1`, activity, device); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(t.Context(), `
					INSERT INTO activity_value_decisions (activity_id, user_id, metric, rule_device_id) VALUES ($1, $2, 'distance', $3)`, activity, userID, device); err != nil {
					t.Fatal(err)
				}

				tx, err := db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck // a no-op after the commit
				column := map[string]string{"activities": "id", "activity_value_decisions": "activity_id"}[first]
				if _, err := tx.Exec(t.Context(), `SELECT FROM `+first+` WHERE `+column+` = $1 FOR UPDATE`, activity); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- change(userID, device, other) }()
				waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
				for _, query := range []string{
					`SELECT FROM activities WHERE id = $1 FOR UPDATE NOWAIT`,
					`SELECT FROM devices WHERE id = (SELECT recording_device_id FROM activities WHERE id = $1) FOR KEY SHARE NOWAIT`,
				} {
					if _, err := tx.Exec(t.Context(), query, activity); err != nil {
						t.Fatalf("%s: %v", query, err)
					}
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// Deleting an activity locks it before its value decisions, deleting a device
// the other way round. The device goes all the same.
func TestDeleteHWDeviceWhileAnActivityIsDeleted(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := hwDeviceTestUser(t, db)
	device := upsertHWDeviceForTest(t, db, model.DeviceUpsert{UserID: userID, Type: "recorder", ProductName: "Used"})
	activity := insertRuleInputActivities(t, db.Pool, userID, 1)[0]
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET recording_device_id = $2 WHERE id = $1`, activity, device); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, rule_device_id) VALUES ($1, $2, 'distance', $3)`, activity, userID, device); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck // a no-op after the commit
	// The deletion of the activity must not be the side that PostgreSQL ends.
	if _, err := tx.Exec(t.Context(), `SET LOCAL deadlock_timeout = '1min'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SELECT FROM activities WHERE id = $1 FOR UPDATE`, activity); err != nil {
		t.Fatal(err)
	}
	type result struct {
		deleted bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		deleted, err := db.DeleteHWDevice(t.Context(), userID, device)
		done <- result{deleted, err}
	}()
	waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
	if _, err := tx.Exec(t.Context(), `DELETE FROM activities WHERE id = $1`, activity); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || !got.deleted {
		t.Fatalf("delete the device: %v, %v", got.deleted, got.err)
	}
	if left, err := db.GetHWDevice(t.Context(), device); err != nil || left != nil {
		t.Errorf("the device is still there: %+v, %v", left, err)
	}
}

// Every column that names a device either keeps it in the list (deviceUses) or
// is a reason to look at it here again.
func TestEveryDeviceReferenceIsKnown(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	want := []string{
		"activity_value_decisions.rule_device_id", // a past decision, checked again when the device goes
		"device_value_rules.device_id",            // belongs to the device and goes with it
	}
	for _, use := range deviceUses {
		want = append(want, use.table+"."+use.device)
	}
	rows, err := db.Pool.Query(t.Context(), `
		SELECT c.relname::text || '.' || a.attname::text
		  FROM pg_constraint k
		  JOIN pg_class c ON c.oid = k.conrelid
		  JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = ANY (k.conkey)
		 WHERE k.contype = 'f' AND k.confrelid = 'devices'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("columns that reference a device: %v, want %v", got, want)
	}
}
