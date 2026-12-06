package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
)

func TestExtractSensorsResolvesNonGarminProductIDs(t *testing.T) {
	sensors := ExtractSensors([]*mesgdef.DeviceInfo{
		{
			DeviceIndex:     1,
			SourceType:      typedef.SourceTypeAntplus,
			DeviceType:      uint8(typedef.AntplusDeviceTypeHeartRate),
			Manufacturer:    typedef.ManufacturerPolarElectro,
			Product:         2,
			AntDeviceNumber: 42,
		},
	})

	if len(sensors) != 1 {
		t.Fatalf("ExtractSensors returned %d sensors, want 1", len(sensors))
	}
	if sensors[0].DeviceUpsert == nil {
		t.Fatal("sensor DeviceUpsert is nil")
	}
	if got := sensors[0].DeviceUpsert.ProductName; got != "Polar H10" {
		t.Fatalf("DeviceUpsert.ProductName = %q, want %q", got, "Polar H10")
	}
	if got := sensors[0].DeviceUpsert.ProductID; got != 2 {
		t.Fatalf("DeviceUpsert.ProductID = %d, want 2", got)
	}
	if got := sensors[0].DeviceUpsert.Type; got != "sensor" {
		t.Fatalf("DeviceUpsert.Type = %q, want sensor", got)
	}
}

func TestExtractSensorsKeepsSameSerialOfDifferentFamiliesApart(t *testing.T) {
	sensors := ExtractSensors([]*mesgdef.DeviceInfo{
		{
			DeviceIndex:  1,
			SourceType:   typedef.SourceTypeAntplus,
			DeviceType:   uint8(typedef.AntplusDeviceTypeHeartRate),
			Manufacturer: typedef.ManufacturerGarmin,
			SerialNumber: 700001,
		},
		{
			DeviceIndex:  2,
			SourceType:   typedef.SourceTypeAntplus,
			DeviceType:   uint8(typedef.AntplusDeviceTypeBikePower),
			Manufacturer: typedef.ManufacturerWahooFitness,
			SerialNumber: 700001,
		},
		// Same physical device as index 1, reported without a valid
		// manufacturer under another device index: same family, merged.
		{
			DeviceIndex:  3,
			SourceType:   typedef.SourceTypeAntplus,
			DeviceType:   uint8(typedef.AntplusDeviceTypeBikeSpeedCadence),
			Manufacturer: typedef.ManufacturerInvalid,
			SerialNumber: 700001,
		},
	})

	if len(sensors) != 2 {
		t.Fatalf("ExtractSensors returned %d sensors, want 2: %+v", len(sensors), sensors)
	}
	if sensors[0].ManufacturerID != int16(typedef.ManufacturerGarmin) || len(sensors[0].AllDeviceTypes) != 2 {
		t.Errorf("family sensor = mfr %d types %v, want garmin with 2 merged types",
			sensors[0].ManufacturerID, sensors[0].AllDeviceTypes)
	}
	if sensors[1].ManufacturerID != int16(typedef.ManufacturerWahooFitness) || len(sensors[1].AllDeviceTypes) != 1 {
		t.Errorf("other sensor = mfr %d types %v, want wahoo with 1 type",
			sensors[1].ManufacturerID, sensors[1].AllDeviceTypes)
	}
}
