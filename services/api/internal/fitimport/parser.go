package fitimport

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/importmetrics"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// buildSessionFIT builds a minimal proto.FIT containing only the messages for a single session.
func buildSessionFIT(original *proto.FIT, sessionMsg proto.Message, records []proto.Message) *proto.FIT {
	result := &proto.FIT{
		FileHeader: original.FileHeader,
	}

	result.Messages = collectSessionFITMessages(original.Messages, sessionMsg, records)

	return result
}

// ParseFIT decodes a FIT file and returns the parsed activity data.
func ParseFIT(r io.Reader, filename string) (*model.ActivityData, error) {
	// Read all bytes so we can retry with patched data if needed.
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read FIT: %w", err)
	}

	fit, err := decodeFIT(raw)
	if err != nil && strings.Contains(err.Error(), "invalid basetype") {
		// Old FIT files (protocol v1.0) use deprecated base types without
		// the endian-ability bit: 0x0B (uint16z) and 0x0C (uint32z).
		// Patch them in-memory to the modern equivalents 0x8B / 0x8C.
		patched := patchDeprecatedBaseTypes(raw)
		fit, err = decodeFIT(patched)
	}
	if err != nil {
		return nil, fmt.Errorf("decode FIT: %w", err)
	}

	return buildActivityData(fit, filename)
}

// decodeFIT decodes the first FIT sequence from raw bytes.
func decodeFIT(raw []byte) (*proto.FIT, error) {
	dec := decoder.New(bytes.NewReader(raw), decoder.WithIgnoreChecksum())
	if !dec.Next() {
		return nil, fmt.Errorf("no FIT data found")
	}
	return dec.Decode()
}

// patchDeprecatedBaseTypes fixes old FIT files that use base type numbers
// without the endian-ability bit set. It scans definition messages and
// replaces 0x0B → 0x8B (uint16z) and 0x0C → 0x8C (uint32z).
// Operates on a copy — the original slice is not modified.
func patchDeprecatedBaseTypes(raw []byte) []byte {
	data := make([]byte, len(raw))
	copy(data, raw)

	// Skip file header (first byte = header size)
	if len(data) < 14 {
		return data
	}
	headerSize := int(data[0])
	if headerSize < 12 || headerSize > len(data) {
		return data
	}
	// Data size is at bytes 4-7 (little-endian)
	dataSize := int(data[4]) | int(data[5])<<8 | int(data[6])<<16 | int(data[7])<<24
	pos := headerSize
	end := min(headerSize+dataSize, len(data))

	// Local message definitions track field count + sizes for data messages
	type localDef struct {
		fieldSizes []byte
		devFields  int
	}
	locals := make(map[byte]localDef)

	for pos < end {
		header := data[pos]

		if header&0x40 != 0 {
			// Definition message
			localNum := header & 0x0F
			hasDev := header&0x20 != 0
			pos++ // header

			if pos+5 > end {
				break
			}
			// reserved, architecture, global mesg num (2), num fields
			numFields := int(data[pos+4])
			pos += 5

			var sizes []byte
			for range numFields {
				if pos+3 > end {
					return data
				}
				// field: [num, size, baseType]
				bt := data[pos+2]
				// Patch deprecated base types
				switch bt {
				case 0x0B:
					data[pos+2] = 0x8B // uint16z
				case 0x0C:
					data[pos+2] = 0x8C // uint32z
				}
				sizes = append(sizes, data[pos+1])
				pos += 3
			}

			devCount := 0
			if hasDev {
				if pos >= end {
					break
				}
				devCount = int(data[pos])
				pos++
				pos += devCount * 3 // each dev field def = 3 bytes
			}
			locals[localNum] = localDef{fieldSizes: sizes, devFields: devCount}
		} else {
			// Data message (normal or compressed timestamp)
			var localNum byte
			if header&0x80 != 0 {
				// Compressed timestamp
				localNum = (header >> 5) & 0x03
			} else {
				localNum = header & 0x0F
			}
			pos++ // header

			def, ok := locals[localNum]
			if !ok {
				break // can't continue without definition
			}
			for _, sz := range def.fieldSizes {
				pos += int(sz)
			}
			// skip dev fields (we don't track their sizes individually,
			// but dev field data follows - for simplicity, we tracked count only)
			// Dev fields in data messages have sizes defined by field_description messages,
			// but for the patching purpose we only care about definition messages.
			// The localDef already accounts for layout.
		}
	}

	return data
}

func buildActivityData(fit *proto.FIT, filename string) (*model.ActivityData, error) {
	messages := collectFITActivityMessages(fit.Messages)
	if len(messages.sessions) == 0 {
		return nil, fmt.Errorf("no session message found in FIT file")
	}

	session := messages.sessions[0]
	sportType, subType, fitSportID, fitSubSportID := ParseSportFromSession(session)

	// E-Bike normalization: map e_biking sport and e_bike_* sub-sports to
	// their non-electric counterparts and set IsElectric flag instead.
	isElectric := false
	if sportType == "e_biking" {
		sportType = "cycling"
		isElectric = true
	}
	switch subType {
	case "e_bike_fitness":
		subType = "generic"
		isElectric = true
	case "e_bike_mountain":
		subType = "mountain"
		isElectric = true
	case "e_bike_enduro":
		subType = "mountain"
		isElectric = true
	}

	// Virtual activity detection
	isVirtual := false

	// Path 1: SubSport 58 (VirtualActivity)
	if fitSubSportID == int16(typedef.SubSportVirtualActivity) {
		isVirtual = true
		if subType == "virtual_activity" {
			subType = "generic"
		}
	}

	// Path 2: Known virtual platform manufacturers and products
	if messages.fileId != nil {
		switch messages.fileId.Manufacturer {
		case typedef.ManufacturerZwift, typedef.ManufacturerZwiftByte,
			typedef.ManufacturerBkool, typedef.ManufacturerMywhoosh,
			typedef.ManufacturerVirtualtraining, typedef.ManufacturerIctrainer,
			typedef.ManufacturerVirtugo,
			typedef.ManufacturerRgtCycling:
			isVirtual = true
		case typedef.ManufacturerGarmin:
			if isVirtualGarminProduct(messages.fileId) {
				isVirtual = true
			}
		}
	}

	data := &model.ActivityData{
		FileFormat:    "fit",
		OriginalName:  filename,
		SportType:     sportType,
		SubType:       subType,
		FitSportID:    fitSportID,
		FitSubSportID: fitSubSportID,
		IsElectric:    isElectric,
		IsVirtual:     isVirtual,
		StartedAt:     session.StartTime,
		EndedAt:       session.Timestamp,
	}

	// Apply Activity message fallbacks.
	if messages.activityNumSessions > 0 {
		data.NumSessions = messages.activityNumSessions
	}
	data.LocalTimestamp, data.LocalTimestampUTC = messages.activityLocalTimestamp, messages.activityTimestamp

	// Apply Sport message fallback for files where session has no sport (Polar, WHOOP)
	if (data.SportType == "unknown" || data.SportType == "") && messages.sportFallbackSport != typedef.SportInvalid {
		mapped := SportToString(messages.sportFallbackSport)
		if mapped != "" && mapped != "unknown" {
			data.SportType = mapped
			data.SubType = SubSportToString(messages.sportFallbackSubSport)
			data.FitSportID = int16(messages.sportFallbackSport)
			data.FitSubSportID = int16(messages.sportFallbackSubSport)
		}
	}
	if data.SportName == "" && messages.sportFallbackName != "" {
		data.SportName = messages.sportFallbackName
	}

	// Source / Device from FileId and DeviceInfo[0]
	data.Source, data.SourceDevice, data.RecordingDevice = extractFITSource(messages.fileId, messages.deviceInfos)

	applySessionTotals(data, session)

	applySessionSummary(data, session)

	applySessionWork(data, session)

	applySessionSwimming(data, session)

	applySessionGait(data, session)

	applySessionTerrain(data, session)

	applySessionPedalAnalytics(data, session)

	applySessionBikeDynamics(data, session)

	applySessionBallSports(data, session)

	applySessionHemoglobin(data, session)

	applySessionDiveSummary(data, session, messages.diveSummary)

	applySessionExtendedVitals(data, session)

	applySessionLapAndProfileSummary(data, session)

	applySessionBounds(data, session)

	applyUserProfileAndZones(data, messages.userProfile, messages.zonesTarget)

	applyActivityStreams(data, messages, fit.Messages)

	applySuuntoSessionMetrics(data, session, messages.fieldDescs)

	applyActivityCollections(data, messages)

	applyTimeInZones(data, session, messages.timeInZones)

	if messages.workout != nil {
		data.Workout = ExtractWorkout(messages.workout)
		data.WorkoutSteps = ExtractWorkoutSteps(messages.workoutSteps)
	}
	data.DeveloperFieldDefs = ExtractDeveloperFieldDefs(messages.devDataIds, messages.fieldDescs)
	data.DeveloperApps = ExtractDeveloperApps(messages.devDataIds)

	resolveActivityWindow(data, session, len(messages.sessions) == 1, timerStoppedAt(data.Events))

	refineElapsedTimeFromStreams(data)

	if err := normalizeParsedActivitySport(data); err != nil {
		return nil, err
	}

	applyStreamMovingTime(data)

	applyActivityPosition(data, session)

	// Indoor detection: taxonomy + subtype + FIT SubSport override
	data.IsIndoor = sport.IsIndoor(data.SportType, data.SubType)
	if !data.IsIndoor {
		data.IsIndoor = isIndoorFITSubSport(data.FitSubSportID)
	}

	applyFITVO2Max(data, messages.maxMetData)

	applyDiveEquipment(data, messages.diveSettingsMsg, messages.diveGasMsgs)

	if err := applyDiveGasDerivedSport(data); err != nil {
		return nil, err
	}

	// === FIT SDK — GPS Metadata: assign headings to stream points ===
	if len(messages.gpsHeadings) > 0 && len(data.Streams) > 0 {
		assignHeadingToStreams(data.Streams, messages.gpsHeadings)
	}

	// === FIT SDK — FileCreator software version (transient, debug only) ===
	if messages.fileCreatorSWVersion > 0 {
		data.FileCreatorSWVersion = messages.fileCreatorSWVersion
	}

	// === FIT SDK — DeviceSettings timezone offset (transient, indoor TZ fallback) ===
	if messages.deviceSettingsMsg != nil {
		if messages.deviceSettingsMsg.UtcOffset != basetype.Uint32Invalid {
			data.DeviceUtcOffset = int32(messages.deviceSettingsMsg.UtcOffset)
		}
		if len(messages.deviceSettingsMsg.TimeZoneOffset) > 0 {
			atz := messages.deviceSettingsMsg.ActiveTimeZone
			if atz != basetype.Uint8Invalid && int(atz) < len(messages.deviceSettingsMsg.TimeZoneOffset) {
				tzOff := messages.deviceSettingsMsg.TimeZoneOffset[atz]
				if tzOff != basetype.Sint8Invalid {
					data.DeviceTzOffsetQuarters = int8(tzOff)
				}
			}
		}
	}

	applySessionPositionFallback(data, session)

	return data, nil
}

func normalizeParsedActivitySport(data *model.ActivityData) error {
	return normalizeParsedActivitySportWithRecorder(data, importmetrics.RecordUnmappedSport)
}

func normalizeParsedActivitySportWithRecorder(data *model.ActivityData, recordUnmappedSport func(importmetrics.Source)) error {
	if data == nil {
		return fmt.Errorf("activity data is nil")
	}
	if strings.TrimSpace(data.SportType) == "" {
		return fmt.Errorf("sport_type is required")
	}
	resolved, err := sport.ResolveSport(sport.ResolveInput{
		Source:   sport.SourceFITFile,
		RawSport: data.SportType,
		RawSub:   data.SubType,
	})
	if err != nil {
		return err
	}
	tuple := resolved.Tuple
	patch := resolved.Patch
	loggedUnmapped := false
	if !resolved.Resolved {
		slog.Warn("fit import: unmapped sport type", "source", "fit", "raw_sport", strings.TrimSpace(data.SportType), "raw_sub_type", strings.TrimSpace(data.SubType))
		recordUnmappedSport(importmetrics.SourceFIT)
		loggedUnmapped = true
		var fallbackErr error
		tuple, patch, fallbackErr = sport.NormalizeSportTupleForImport(data.SportType, data.SubType)
		if fallbackErr != nil {
			return fallbackErr
		}
	}
	if tuple.SportType == sport.UnknownSportType && !loggedUnmapped {
		slog.Warn("fit import: unmapped sport type", "source", "fit", "raw_sport", strings.TrimSpace(data.SportType), "raw_sub_type", strings.TrimSpace(data.SubType))
		recordUnmappedSport(importmetrics.SourceFIT)
	}
	data.SportType = tuple.SportType
	data.SubType = tuple.SubType
	modifiers := sport.ApplyModifierPatch(sport.ModifierValues{
		IsElectric: data.IsElectric,
		IsIndoor:   data.IsIndoor,
		IsVirtual:  data.IsVirtual,
	}, patch)
	data.IsElectric = modifiers.IsElectric
	data.IsIndoor = modifiers.IsIndoor
	data.IsVirtual = modifiers.IsVirtual
	return nil
}

// isVirtualGarminProduct reports whether a Garmin FileId identifies a virtual
// platform client (e.g. TrainingPeaks Virtual) rather than physical hardware.
func isVirtualGarminProduct(fileId *mesgdef.FileId) bool {
	if fileId == nil || fileId.Manufacturer != typedef.ManufacturerGarmin {
		return false
	}
	prodName, prodVal := fileId.GetProduct()
	if prodName != "garmin_product" {
		return false
	}
	gp, ok := prodVal.(typedef.GarminProduct)
	if !ok {
		return false
	}
	switch gp {
	case typedef.GarminProductTrainingPeaksVirtualIos,
		typedef.GarminProductTrainingPeaksVirtualAndroid,
		typedef.GarminProductTrainingPeaksVirtualWindows,
		typedef.GarminProductTrainingPeaksVirtualMacOs,
		typedef.GarminProductTrainingPeaksVirtualAppleTv:
		return true
	default:
		return false
	}
}

// extractFITSource determines source app and recording device from FIT metadata.
// It also builds a DeviceUpsert for the recording device (from FileId fields).
func extractFITSource(fileId *mesgdef.FileId, deviceInfos []*mesgdef.DeviceInfo) (source, device string, du *model.DeviceUpsert) {
	var mfrID uint16
	var prodID uint16

	// Try FileId first (always present)
	if fileId != nil {
		mfr := fileId.Manufacturer
		mfrStr := mfr.String()
		mfrID = uint16(mfr)

		// Determine source brand
		switch mfr {
		case typedef.ManufacturerGarmin, typedef.ManufacturerDynastream, typedef.ManufacturerDynastreamOem:
			source = "Garmin"
		case typedef.ManufacturerTacx:
			source = "Tacx"
		case typedef.ManufacturerWahooFitness:
			source = "Wahoo"
		case typedef.ManufacturerHammerhead:
			source = "Hammerhead"
		case typedef.ManufacturerSuunto:
			source = "Suunto"
		case typedef.ManufacturerPolarElectro:
			source = "Polar"
		case typedef.ManufacturerBryton:
			source = "Bryton"
		case typedef.ManufacturerSigmasport:
			source = "Sigma Sport"
		case typedef.ManufacturerCoros:
			source = "Coros"
		case typedef.ManufacturerSrm:
			source = "SRM"
		case typedef.ManufacturerStrava:
			source = "Strava"
		case typedef.ManufacturerPeaksware:
			source = "TrainingPeaks"
		case typedef.ManufacturerTimex:
			source = "Timex"
		case typedef.ManufacturerTomtom:
			source = "TomTom"
		case typedef.ManufacturerXplova:
			source = "Xplova"
		case typedef.ManufacturerConcept2:
			source = "Concept2"
		case typedef.ManufacturerForm:
			source = "FORM"
		case typedef.ManufacturerMagene:
			source = "Magene"
		case typedef.ManufacturerWattbike:
			source = "Wattbike"
		case typedef.ManufacturerIgpsport:
			source = "iGPSport"
		case typedef.ManufacturerCycplus:
			source = "Cycplus"
		case typedef.ManufacturerHuawei:
			source = "Huawei"
		case typedef.ManufacturerZepp:
			source = "Zepp"
		case typedef.ManufacturerRunna:
			source = "Runna"
		case typedef.ManufacturerGotoes:
			source = "GOTOES"
		case typedef.ManufacturerUnaWatch:
			source = "UNA Watch"
		case typedef.ManufacturerTymewear:
			source = "Tymewear"
		case typedef.ManufacturerDevelopment:
			// manufacturer_id=255: Apple Watch, Amazfit, Huawei etc.
			// Resolve from ProductName pattern (Watch7,12 → Apple Watch Ultra 3).
			// For Huawei devices, ProductName is empty but Descriptor holds the model.
			modelName := fileId.ProductName
			var descriptor string
			for _, di := range deviceInfos {
				if di.DeviceIndex != typedef.DeviceIndexCreator {
					continue
				}
				if modelName == "" && model.IsExportedRecorder("recorder", int(mfrID), int(fileId.Product)) {
					modelName = di.ProductName
				}
				if descriptor == "" {
					descriptor = di.Descriptor
				}
				if modelName != "" && descriptor != "" {
					break
				}
			}
			devSource, devName := ResolveDevelopmentManufacturer(modelName, descriptor)
			if devSource != "" {
				source = devSource
			}
			if devName != "" {
				device = devName
			}
		default:
			if mapped := MapVirtualPlatform(mfrStr); mapped != "" {
				source = mapped
			} else if !strings.HasPrefix(mfrStr, "Manufacturer") && mfrStr != "" {
				source = mfrStr
			}
		}

		// Try ProductName from FileId.
		// Skip for Development manufacturer: ResolveDevelopmentManufacturer already resolved
		// the raw model string (e.g. "Watch5,10") into a human-readable name.
		if fileId.ProductName != "" && mfr != typedef.ManufacturerDevelopment {
			device = fileId.ProductName
		}

		// Try product via dynamic field; also extract prodID for DeviceUpsert
		prodName, prodVal := fileId.GetProduct()
		if prodName == "garmin_product" {
			if gp, ok := prodVal.(typedef.GarminProduct); ok {
				prodID = uint16(gp)
				if device == "" && gp != typedef.GarminProductInvalid {
					gpStr := gp.String()
					if !strings.HasPrefix(gpStr, "GarminProduct") {
						device = formatDeviceNameFromEnum(source, gpStr)
					}
				}
			}
		} else if prodName == "favero_product" {
			if fp, ok := prodVal.(typedef.FaveroProduct); ok {
				prodID = uint16(fp)
			}
		} else if prodVal != nil {
			if raw, ok := prodVal.(uint16); ok {
				prodID = raw
			}
		}
	}

	// Enrich device name from DeviceInfo with DeviceIndex=0 (the recording device).
	// Skip for Development manufacturer (255): ResolveDevelopmentManufacturer already
	// resolved raw machine identifiers (e.g. "Watch8,1", "iPhone18,1") into display names.
	for _, di := range deviceInfos {
		if di.DeviceIndex != typedef.DeviceIndexCreator {
			continue
		}
		if di.ProductName != "" && mfrID != uint16(typedef.ManufacturerDevelopment) && (device == "" || len(di.ProductName) > len(device)) {
			device = di.ProductName
		}
		if source == "" {
			mfrStr := di.Manufacturer.String()
			if !strings.HasPrefix(mfrStr, "Manufacturer") && mfrStr != "" {
				source = mfrStr
			}
		}
		break
	}

	// Build DeviceUpsert for the recording device
	if mfrID != 0 && mfrID != uint16(typedef.ManufacturerInvalid) {
		var serialNumber *int64
		// Development manufacturer (255) exports often emit constant/synthetic serial numbers
		// shared across different physical models from the same exporter app; omit serialNumber
		// so device deduplication keys on the resolved product name instead.
		if fileId != nil && mfrID != uint16(typedef.ManufacturerDevelopment) && fileId.SerialNumber != 0 && fileId.SerialNumber != 0xFFFFFFFF {
			sn := int64(fileId.SerialNumber)
			serialNumber = &sn
		}
		// Pass explicit product name string as hint; skip Development devices (Apple Watch
		// product strings are generic and would override the better model-resolved name).
		productHint := ""
		if mfrID != uint16(typedef.ManufacturerDevelopment) {
			productHint = device
		}
		productName := ResolveProductName(mfrID, prodID, productHint)
		mfrStr := typedef.Manufacturer(mfrID).String()
		mfrDisplay := FormatManufacturer(mfrStr)

		// A model can be known even when its brand cannot be resolved.
		// Keep it as the identity key for exports without a hardware serial.
		if mfrID == uint16(typedef.ManufacturerDevelopment) {
			if source != "" && source != "development" {
				mfrDisplay = source
			}
			if device != "" && (productName == "" || productName == "Development") {
				productName = device
			}
		}
		// Override for virtual platforms
		if mapped := MapVirtualPlatform(mfrStr); mapped != "" {
			mfrDisplay = mapped
		}

		du = &model.DeviceUpsert{
			Type:           "recorder",
			Manufacturer:   mfrDisplay,
			ManufacturerID: int(mfrID),
			ProductName:    productName,
			ProductID:      int(prodID),
			SerialNumber:   serialNumber,
		}
	}

	return source, device, du
}

// isIndoorFITSubSport returns true for FIT SubSport IDs that explicitly
// indicate an indoor activity. Safety net for cases where SubType mapping
// didn't produce an indoor_ prefix.
func isIndoorFITSubSport(id int16) bool {
	switch typedef.SubSport(id) {
	case typedef.SubSportTreadmill,
		typedef.SubSportIndoorCycling,
		typedef.SubSportIndoorRowing,
		typedef.SubSportIndoorSkiing,
		typedef.SubSportIndoorWalking,
		typedef.SubSportIndoorRunning,
		typedef.SubSportIndoorClimbing,
		typedef.SubSportIndoorWheelchairWalk,
		typedef.SubSportIndoorWheelchairRun,
		typedef.SubSportIndoorHandCycling:
		return true
	}
	return false
}
