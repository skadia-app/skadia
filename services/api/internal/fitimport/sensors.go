package fitimport

import (
	"fmt"
	"slices"
	"strings"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func ExtractSensors(deviceInfos []*mesgdef.DeviceInfo) []model.SensorRecord {
	// serialKey scopes a serial number by manufacturer family, the same
	// identity rule as model.DeviceManufacturerFamily / idx_devices_serial:
	// sensors of different families may report the same serial number.
	type serialKey struct {
		family int
		serial uint32
	}

	seenBySerial := make(map[serialKey]int) // (family, serial) → index in result
	seenByIndex := make(map[uint8]int)      // deviceIndex → index in result
	var result []model.SensorRecord

	for _, di := range deviceInfos {
		if di.SourceType != typedef.SourceTypeAntplus && di.SourceType != typedef.SourceTypeBluetooth {
			continue
		}

		// Use dynamic field interpretation for device type
		_, dtVal := di.GetDeviceType()
		deviceTypeStr := strings.ToLower(fmt.Sprintf("%v", dtVal))
		if deviceTypeStr == "" || strings.Contains(deviceTypeStr, "(") {
			continue
		}

		sourceType := "antplus"
		if di.SourceType == typedef.SourceTypeBluetooth {
			sourceType = "bluetooth"
		}

		serial := di.SerialNumber
		hasValidSerial := serial != 0 && serial != 0xFFFFFFFF
		// Family of the manufacturer ID as stored (signed 16-bit, see
		// SensorRecord.ManufacturerID), so 65535 maps like the stored -1.
		key := serialKey{family: model.DeviceManufacturerFamily(int(int16(di.Manufacturer))), serial: serial}

		// Try to find existing sensor entry
		existingIdx := -1
		if hasValidSerial {
			if idx, ok := seenBySerial[key]; ok {
				existingIdx = idx
			}
		}
		if existingIdx == -1 {
			if idx, ok := seenByIndex[uint8(di.DeviceIndex)]; ok {
				existingIdx = idx
			}
		}

		// ANT+ device number (uint16z, invalid = 0)
		hasValidAntNum := di.AntDeviceNumber != basetype.Uint16zInvalid
		antNum := int32(di.AntDeviceNumber)

		if existingIdx >= 0 {
			// Merge: add device type to existing entry
			existing := &result[existingIdx]
			if !containsStr(existing.AllDeviceTypes, deviceTypeStr) {
				existing.AllDeviceTypes = append(existing.AllDeviceTypes, deviceTypeStr)
			}
			// Update fields if they were missing
			if hasValidSerial && existing.SerialNumber == nil {
				s := int64(serial)
				existing.SerialNumber = &s
			}
			if hasValidAntNum && existing.AntDeviceNumber == nil {
				existing.AntDeviceNumber = &antNum
			}
			if existing.BatteryStatus == "" && di.BatteryStatus != typedef.BatteryStatusInvalid {
				existing.BatteryStatus = strings.ToLower(di.BatteryStatus.String())
			}
			// RC9: DeviceUpsert.DeviceTypes must reflect merged AllDeviceTypes
			if existing.DeviceUpsert != nil {
				existing.DeviceUpsert.DeviceTypes = existing.AllDeviceTypes
			}
			continue
		}

		// New sensor entry
		rec := model.SensorRecord{
			DeviceIndex:       int16(di.DeviceIndex),
			SourceType:        sourceType,
			AntplusDeviceType: deviceTypeStr,
			AllDeviceTypes:    []string{deviceTypeStr},
			ManufacturerID:    int16(di.Manufacturer),
			SoftwareVersion:   float64(di.SoftwareVersion) / 100.0,
			HardwareVersion:   int16(di.HardwareVersion),
		}

		if hasValidSerial {
			s := int64(serial)
			rec.SerialNumber = &s
		}

		if hasValidAntNum {
			rec.AntDeviceNumber = &antNum
		}

		mfr := di.Manufacturer.String()
		if mfr != "" && !strings.HasPrefix(mfr, "Manufacturer") {
			rec.Manufacturer = mfr
		}

		// Use dynamic field interpretation for product.
		productID := uint16(0)
		prodName, prodVal := di.GetProduct()
		switch prodName {
		case "garmin_product":
			gp := prodVal.(typedef.GarminProduct)
			if gp != typedef.GarminProductInvalid {
				rec.GarminProduct = gp.String()
				rec.GarminProductID = int32(gp)
				productID = uint16(gp)
			}
		case "favero_product":
			productID = uint16(prodVal.(typedef.FaveroProduct))
		case "product":
			productID = prodVal.(uint16)
			if productID == 0xFFFF {
				productID = 0
			}
		}

		if di.ProductName != "" {
			rec.ProductName = di.ProductName
		}

		if di.BatteryStatus != typedef.BatteryStatusInvalid {
			rec.BatteryStatus = strings.ToLower(di.BatteryStatus.String())
		}
		if di.BatteryVoltage != 0xFFFF && di.BatteryVoltage != 0 {
			rec.BatteryVoltage = float64(di.BatteryVoltage) / 256.0
		}

		rec.DeviceUpsert = &model.DeviceUpsert{
			Type:            "sensor",
			Manufacturer:    FormatManufacturer(typedef.Manufacturer(rec.ManufacturerID).String()),
			ManufacturerID:  int(rec.ManufacturerID),
			ProductName:     ResolveProductName(uint16(rec.ManufacturerID), productID, rec.ProductName),
			ProductID:       int(productID),
			SerialNumber:    rec.SerialNumber,
			AntDeviceNumber: rec.AntDeviceNumber,
			DeviceTypes:     rec.AllDeviceTypes,
			SourceType:      rec.SourceType,
		}

		idx := len(result)
		result = append(result, rec)

		if hasValidSerial {
			seenBySerial[key] = idx
		}
		seenByIndex[uint8(di.DeviceIndex)] = idx
	}

	return result
}

func containsStr(slice []string, s string) bool {
	return slices.Contains(slice, s)
}
