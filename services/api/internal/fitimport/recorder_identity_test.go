package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestExportedRecorderIdentity(t *testing.T) {
	input := &mesgdef.FileId{Manufacturer: typedef.ManufacturerDevelopment, Product: 65535, SerialNumber: 12345}
	models := []string{"Example Recorder A", "Example Recorder B"}
	for _, name := range models {
		input.ProductName = name
		_, _, d := extractFITSource(input, nil)
		if d == nil || d.SerialNumber != nil || d.ProductName != name {
			t.Fatalf("recorder for %q = %+v", name, d)
		}
	}
	t.Run("stored identity", func(t *testing.T) {
		db := &database.DB{Pool: testdb.Open(t)}
		var uid string
		if err := db.Pool.QueryRow(t.Context(), "INSERT INTO users (username) VALUES ('recorder-' || gen_random_uuid()) RETURNING id").Scan(&uid); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Pool.Exec(t.Context(), "DELETE FROM users WHERE id=$1", uid); err != nil {
				t.Errorf("delete user: %v", err)
			}
		}()
		save := func(name string) string {
			t.Helper()
			input.ProductName = name
			_, _, d := extractFITSource(input, nil)
			d.UserID = uid
			id, err := db.UpsertHWDevice(t.Context(), *d)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		a, b := save(models[0]), save(models[1])
		if a == b || save(models[0]) != a || save(models[1]) != b {
			t.Fatal("exported models must have distinct, stable records")
		}
	})
}

func TestExportedRecorderModelFromCreator(t *testing.T) {
	input := &mesgdef.FileId{Manufacturer: typedef.ManufacturerDevelopment, Product: 65535, SerialNumber: 12345}
	creator := &mesgdef.DeviceInfo{DeviceIndex: typedef.DeviceIndexCreator, ProductName: "Example Recorder A"}
	_, name, d := extractFITSource(input, []*mesgdef.DeviceInfo{creator})
	if d == nil || d.SerialNumber != nil || name != creator.ProductName || d.ProductName != name {
		t.Fatalf("creator model = %q, device = %+v", name, d)
	}
	input.ProductName = "Example B"
	_, _, d = extractFITSource(input, []*mesgdef.DeviceInfo{creator})
	if d == nil || d.ProductName != input.ProductName {
		t.Fatalf("creator overrode an explicit file model: %+v", d)
	}
}

func TestRecorderKeepsStableHardwareSerial(t *testing.T) {
	input := &mesgdef.FileId{Manufacturer: typedef.ManufacturerGarmin, Product: 65535, SerialNumber: 12345}
	for _, name := range []string{"Example Recorder", "Example Recorder Revised"} {
		input.ProductName = name
		_, _, d := extractFITSource(input, nil)
		if d == nil || d.SerialNumber == nil || *d.SerialNumber != int64(input.SerialNumber) {
			t.Fatalf("recorder for %q = %+v", name, d)
		}
	}
}
