package fitimport

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/kit/semicircles"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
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

// gpsHeadingPoint holds a GPS heading extracted from a gps_metadata FIT message.
type gpsHeadingPoint struct {
	Time    time.Time
	Heading float64 // degrees (0–360)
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

	// Bounding box (semicircles → degrees)
	if session.NecLat != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.NecLat)
		data.NecLat = &v
	}
	if session.NecLong != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.NecLong)
		data.NecLng = &v
	}
	if session.SwcLat != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.SwcLat)
		data.SwcLat = &v
	}
	if session.SwcLong != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.SwcLong)
		data.SwcLng = &v
	}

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

	// For merged files (multi-source GPX exports and FIT-stitching tools) the session's TotalElapsedTime can be
	// the span from first to last timestamp (e.g. 17h) rather than actual recording
	// time (e.g. 1h28). Cap ElapsedTimeS to the recording time if significantly lower.
	// The device timer bounds the cap from below: timer time <= elapsed time, and
	// record gaps while the timer runs (sensor dropout) are part of the activity.
	// A stitched file's timer excludes the stitched gap, so the cap still applies there.
	if len(data.Streams) >= 2 {
		recordingTime := activityutil.CalcRecordingTime(data.Streams)
		if capped := max(recordingTime, data.MovingTimeS); recordingTime > 0 && capped < data.ElapsedTimeS {
			data.ElapsedTimeS = capped
		}
	}

	if err := normalizeParsedActivitySport(data); err != nil {
		return nil, err
	}

	// Refine MovingTimeS using stream data when speed or GPS information is
	// available. The device's TotalTimerTime (already set above) is a valid
	// upper bound because the device itself excluded manual/auto-pause periods.
	// Our stream-based calculation may produce a lower value when the device
	// did not pause but the athlete was actually stopped (e.g. red lights,
	// waiting at a summit). We take the minimum of both to stay conservative.
	// Moving time cannot exceed elapsed time; the timer raise and the bounded
	// recording-time cap above already ensure it, the helper guards it.
	// Importers and the reprocess that replace the parsed sport recompute
	// this with the final tuple (activityutil.RecomputeMovingTimeForSport).
	data.MovingTimeS = activityutil.DeviceBoundedMovingTime(data.Streams, data.SportType, data.SubType, data.DeviceMovingTimeS, data.ElapsedTimeS)
	activityutil.SetDeviceMovingTimeOrigin(data)

	// Start position from Session (fallback if no trackpoints)
	if session.StartPositionLat != basetype.Sint32Invalid &&
		session.StartPositionLong != basetype.Sint32Invalid {
		data.StartLat = semicircles.ToDegrees(session.StartPositionLat)
		data.StartLng = semicircles.ToDegrees(session.StartPositionLong)
	}

	// GPS info
	data.HasGPS = len(data.TrackPoints) >= 2
	if data.HasGPS {
		data.StartLat = data.TrackPoints[0].Lat
		data.StartLng = data.TrackPoints[0].Lng
		last := data.TrackPoints[len(data.TrackPoints)-1]
		data.EndLat = last.Lat
		data.EndLng = last.Lng
	}

	// Fallback: compute max/min elevation from stream data when session summary
	// doesn't provide them (common with some Garmin firmware versions).
	if data.MaxElevationM == 0 || data.MinElevationM == 0 {
		var maxAlt, minAlt float64
		minAlt = math.MaxFloat64
		maxAlt = -math.MaxFloat64
		altCount := 0
		for _, sp := range data.Streams {
			if sp.AltitudeM != nil {
				alt := *sp.AltitudeM
				if alt > maxAlt {
					maxAlt = alt
				}
				if alt < minAlt {
					minAlt = alt
				}
				altCount++
			}
		}
		if altCount > 0 {
			if data.MaxElevationM == 0 {
				data.MaxElevationM = maxAlt
			}
			if data.MinElevationM == 0 {
				data.MinElevationM = minAlt
			}
		}
	}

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

	// === FIT SDK — Session GPS accuracy and end position fallback ===
	if session.GpsAccuracy != basetype.Uint8Invalid {
		data.GpsAccuracyM = int(session.GpsAccuracy)
	}
	// End position fallback from session (used when no trackpoints available)
	if session.EndPositionLat != basetype.Sint32Invalid &&
		session.EndPositionLong != basetype.Sint32Invalid {
		if data.EndLat == 0 && data.EndLng == 0 {
			data.EndLat = semicircles.ToDegrees(session.EndPositionLat)
			data.EndLng = semicircles.ToDegrees(session.EndPositionLong)
		}
	}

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

// assignHeadingToStreams assigns GPS heading values from gps_metadata messages to
// stream points by nearest timestamp. A heading is only assigned when the closest
// gps_metadata point is within 2 seconds of the stream point's timestamp.
func assignHeadingToStreams(streams []model.StreamPoint, headings []gpsHeadingPoint) {
	// headings is assumed to be in chronological order (same as messages in FIT file)
	hi := 0
	for i := range streams {
		// Advance heading index to the closest point in time
		for hi < len(headings)-1 && headings[hi+1].Time.Before(streams[i].Time) {
			hi++
		}
		if hi < len(headings) {
			diff := streams[i].Time.Sub(headings[hi].Time)
			if diff < 0 {
				diff = -diff
			}
			if diff <= 2*time.Second {
				h := float32(headings[hi].Heading)
				streams[i].Heading = &h
			}
		}
	}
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

// sessionEndTime returns the end of a FIT session: the later of its timestamp
// and start + total_elapsed_time. Summary-first files write the session before
// the records with timestamp == start_time, so the timestamp alone is not the
// end. start is passed separately so callers can supply a fallback start for
// sessions without start_time. Returns the zero time when neither is usable.
func sessionEndTime(s *mesgdef.Session, start time.Time) time.Time {
	end := s.Timestamp
	if !start.IsZero() && s.TotalElapsedTime != basetype.Uint32Invalid {
		if byElapsed := start.Add(time.Duration(s.TotalElapsedTime) * time.Millisecond); byElapsed.After(end) {
			end = byElapsed
		}
	}
	return end
}

// streamTimeBounds returns the earliest and latest stream timestamps, ignoring
// points without a timestamp.
func streamTimeBounds(streams []model.StreamPoint) (first, last time.Time) {
	for i := range streams {
		ts := streams[i].Time
		if ts.IsZero() {
			continue
		}
		if first.IsZero() || ts.Before(first) {
			first = ts
		}
		if ts.After(last) {
			last = ts
		}
	}
	return first, last
}

// latestTimeAtOrBefore returns the latest stream timestamp not after limit.
func latestTimeAtOrBefore(streams []model.StreamPoint, limit time.Time) time.Time {
	var latest time.Time
	for i := range streams {
		if ts := streams[i].Time; !ts.After(limit) && ts.After(latest) {
			latest = ts
		}
	}
	return latest
}

// timerStoppedAt returns the time of the last timer stop_all event when the
// timer was not started again afterwards, and the zero time otherwise. Records
// after it were written while the timer was stopped (e.g. recovery heart rate
// before the activity is saved).
func timerStoppedAt(events []model.EventRecord) time.Time {
	var stop, start time.Time
	for _, e := range events {
		if e.Event != int16(typedef.EventTimer) {
			continue
		}
		switch e.EventType {
		case int16(typedef.EventTypeStopAll):
			if e.Timestamp.After(stop) {
				stop = e.Timestamp
			}
		case int16(typedef.EventTypeStart):
			if e.Timestamp.After(start) {
				start = e.Timestamp
			}
		}
	}
	if stop.IsZero() || start.After(stop) {
		return time.Time{}
	}
	return stop
}

// extendWindowEnd returns the window end for an activity starting at
// data.StartedAt: at least end and start + elapsed time, extended over the
// records contiguous with it (record gaps up to the recording-gap threshold,
// or longer pauses after which the cumulative distance continues below
// data.DistanceM, the summed session distance), but not past stopAt when the
// timer was stopped. Isolated far-future records and clock jumps beyond the
// pause bound do not move the end (see activityutil.ContiguousRecordingEnd).
func extendWindowEnd(data *model.ActivityData, end, stopAt time.Time) time.Time {
	start := data.StartedAt
	if !start.IsZero() {
		if byElapsed := start.Add(time.Duration(data.ElapsedTimeS) * time.Second); byElapsed.After(end) {
			end = byElapsed
		}
	}
	if end.IsZero() {
		end = start
	}
	return activityutil.ContiguousRecordingEnd(data.Streams, end, stopAt, data.DistanceM)
}

// resolveActivityWindow derives StartedAt, EndedAt and ElapsedTimeS from the
// session summary and the records, since the summary alone is not reliable:
//   - summary-first files store session.timestamp == start_time;
//   - some files have no session timestamp at all;
//   - some exporters close the session seconds after the start while the
//     timer and the records run on for the whole recording.
//
// Elapsed time keeps the session value unless the session is evidently short
// or lacks it: it is raised to the timer time (FIT defines timer time <=
// elapsed time) and, for single-session files, to the span of the records up
// to the session end or contiguous with it. All records are stored as the
// activity's streams, so records written right after the session end are part
// of the recording, including records after a longer pause when the
// cumulative distance continues and the session total distance
// (data.DistanceM) is not yet reached (see
// activityutil.ContiguousRecordingEnd for the guards). Records separated from
// it by more than the recording-gap threshold otherwise (a single far-future
// timestamp, a clock jump beyond the pause bound) and records after the timer
// was stopped (stopAt) are not. With several sessions (same-sport
// files merged into one activity) the records belong to all sessions and
// mergeSessionTotals sums the per-session totals and extends the window, so
// the records must not be applied to the first session here.
//
// The window is start .. max(session timestamp, start + elapsed time,
// contiguous records). It never ends earlier than the session timestamp, so
// regular files keep their end time. Elapsed time is not stretched to the
// session timestamp: a file saved some time after the timer stopped carries a
// later timestamp than start + total_elapsed_time without a longer recording.
func resolveActivityWindow(data *model.ActivityData, session *mesgdef.Session, singleSession bool, stopAt time.Time) {
	first, _ := streamTimeBounds(data.Streams)

	start := session.StartTime
	if start.IsZero() {
		start = first
	}
	data.StartedAt = start

	if data.MovingTimeS > data.ElapsedTimeS {
		data.ElapsedTimeS = data.MovingTimeS
	}

	end := sessionEndTime(session, start)
	if singleSession {
		anchor := end
		if anchor.IsZero() {
			anchor = start
		}
		if byElapsed := start.Add(time.Duration(data.ElapsedTimeS) * time.Second); !start.IsZero() && byElapsed.After(anchor) {
			anchor = byElapsed
		}
		lastRecord := latestTimeAtOrBefore(data.Streams, anchor)
		if recordEnd := activityutil.ContiguousRecordingEnd(data.Streams, anchor, stopAt, data.DistanceM); recordEnd.After(anchor) {
			end = recordEnd
			lastRecord = recordEnd
		}
		if span := int(lastRecord.Sub(start).Seconds()); !start.IsZero() && lastRecord.After(start) && span > data.ElapsedTimeS {
			data.ElapsedTimeS = span
		}
	}
	if !start.IsZero() {
		if byElapsed := start.Add(time.Duration(data.ElapsedTimeS) * time.Second); byElapsed.After(end) {
			end = byElapsed
		}
	}
	if !end.IsZero() && end.Before(start) {
		end = start
	}
	data.EndedAt = end
}
