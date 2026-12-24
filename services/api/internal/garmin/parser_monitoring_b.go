package garmin

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// minSaneTimestamp is the earliest timestamp we accept from FIT files.
var minSaneTimestamp = time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)

// parsedMonitoringBData holds the pure decode output of a monitoring_b FIT file.
type parsedMonitoringBData struct {
	Samples   []model.MonitoringSample
	RestingHR restingHR
	FileTS    time.Time // earliest valid message timestamp, used for ShadowFS naming
}

// decodeMonitoringB decodes a raw monitoring_b FIT payload into typed samples without any I/O.
// Local days follow the offset in the file, else the account zone.
func decodeMonitoringB(raw []byte, userID string, account *time.Location) (parsedMonitoringBData, error) {
	dec := decoder.New(bytes.NewReader(raw), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		return parsedMonitoringBData{}, fmt.Errorf("decode monitoring_b FIT: %w", err)
	}

	// --- Pass 1: Collect all messages into typed slices ---

	var (
		// Legacy sources
		legacyMonitoring []model.MonitoringSample // msg 55
		legacyStress     []model.MonitoringSample // msg 227 stress
		legacyBB         []model.MonitoringSample // msg 227 body battery
		legacyResp       []model.MonitoringSample // msg 297
		legacySpo2       []model.MonitoringSample // msg 269

		// HSA sources
		hsaStress []model.MonitoringSample // msg 306
		hsaBB     []model.MonitoringSample // msg 314
		hsaResp   []model.MonitoringSample // msg 307
		hsaHR     []model.MonitoringSample // msg 308
		hsaSpo2   []model.MonitoringSample // msg 305
		hsaWristT []model.MonitoringSample // msg 409

		hasHsaStress bool
		hasHsaBB     bool
		hasHsaSpo2   bool

		resting restingHR
	)
	offsets := collectFITOffsets(fit.Messages)
	var clock monitoringClock
	var unknownTime int // monitoring messages left out

	for i := range fit.Messages {
		msg := &fit.Messages[i]
		clock.observe(fitTimestamp(msg))

		switch msg.Num {
		case typedef.MesgNumMonitoringInfo, typedef.MesgNumTimestampCorrelation: // 103, 162
			clock.set(msg)

		case typedef.MesgNumMonitoring: // 55 — non-cumulative fields only
			mon := mesgdef.NewMonitoring(msg)
			ts := clock.time(msg, mon.Timestamp16)
			if ts.IsZero() {
				unknownTime++
				continue
			}
			s := model.MonitoringSample{
				UserID: userID,
				TS:     ts,
			}
			hasField := false

			// HeartRate (field 27, uint8)
			if mon.HeartRate != basetype.Uint8Invalid && mon.HeartRate > 0 {
				hr := int16(mon.HeartRate)
				s.HeartRate = &hr
				hasField = true
			}

			// ActivityType (field 5, byte→int16)
			if mon.ActivityType != typedef.ActivityTypeInvalid {
				at := int16(mon.ActivityType)
				s.ActivityType = &at
				hasField = true
			}

			// Intensity (field 28, uint8 RAW — NOT divided by scale 10)
			if mon.Intensity != basetype.Uint8Invalid {
				intensity := int16(mon.Intensity)
				s.Intensity = &intensity
				hasField = true
			}

			// Temperature (field 12, int16 /100)
			if mon.Temperature != basetype.Sint16Invalid {
				temp := float64(mon.Temperature) / 100.0
				s.TemperatureC = &temp
				hasField = true
			}

			// TemperatureMin (field 14, int16 /100)
			if mon.TemperatureMin != basetype.Sint16Invalid {
				temp := float64(mon.TemperatureMin) / 100.0
				s.TemperatureMinC = &temp
				hasField = true
			}

			// TemperatureMax (field 15, int16 /100)
			if mon.TemperatureMax != basetype.Sint16Invalid {
				temp := float64(mon.TemperatureMax) / 100.0
				s.TemperatureMaxC = &temp
				hasField = true
			}

			if hasField {
				legacyMonitoring = append(legacyMonitoring, s)
			}

		case typedef.MesgNumStressLevel: // 227 — stress + body battery (undocumented)
			sl := mesgdef.NewStressLevel(msg)
			ts := sl.StressLevelTime // NOTE: use StressLevelTime, NOT Timestamp
			clock.observe(ts)
			if ts.IsZero() || ts.Before(minSaneTimestamp) {
				continue
			}

			// Stress: field 0 (int16), only store 0-100; negative → NULL
			if sl.StressLevelValue != basetype.Sint16Invalid && sl.StressLevelValue >= 0 && sl.StressLevelValue <= 100 {
				stress := sl.StressLevelValue
				legacyStress = append(legacyStress, model.MonitoringSample{
					UserID: userID,
					TS:     ts,
					Stress: &stress,
				})
			}

			// Body Battery: undocumented field 3 (int8, 0-100)
			bbVal := msg.FieldValueByNum(3)
			if bbVal.Valid(basetype.Sint8) {
				bb := bbVal.Int8()
				if bb >= 0 && bb <= 100 {
					bbInt16 := int16(bb)
					sample := model.MonitoringSample{
						UserID:      userID,
						TS:          ts,
						BodyBattery: &bbInt16,
					}
					// Body Battery Delta: undocumented field 2 (int8)
					bbDeltaVal := msg.FieldValueByNum(2)
					if bbDeltaVal.Valid(basetype.Sint8) {
						delta := int16(bbDeltaVal.Int8())
						sample.BodyBatteryDelta = &delta
					}
					legacyBB = append(legacyBB, sample)
				}
			}

		case typedef.MesgNumHsaStressData: // 306 — HSA stress array
			hsa := mesgdef.NewHsaStressData(msg)
			if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			hasHsaStress = true
			interval := hsaInterval(hsa.ProcessingInterval)
			for i, v := range hsa.StressLevel {
				// Negative values are blanks/errors: -1 off wrist, -2 motion, -3 not enough data,
				// -4 recovering, -5 unidentified, -16 blank → all NULL
				if v < 0 || v > 100 {
					continue
				}
				ts := hsa.Timestamp.Add(time.Duration(i) * interval)
				if ts.Before(minSaneTimestamp) {
					continue
				}
				stress := int16(v)
				hsaStress = append(hsaStress, model.MonitoringSample{
					UserID: userID,
					TS:     ts,
					Stress: &stress,
				})
			}

		case typedef.MesgNumRespirationRate: // 297 — legacy respiration
			rr := mesgdef.NewRespirationRate(msg)
			if rr.Timestamp.IsZero() || rr.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			raw := rr.RespirationRate
			// Special blank markers: -300, -200, -100, and basetype invalid
			if raw == basetype.Sint16Invalid || raw == -300 || raw == -200 || raw == -100 {
				continue
			}
			scaled := float64(raw) / 100.0
			if scaled <= 0 || scaled > 100 {
				continue
			}
			legacyResp = append(legacyResp, model.MonitoringSample{
				UserID:          userID,
				TS:              rr.Timestamp,
				RespirationRate: &scaled,
			})

		case typedef.MesgNumHsaRespirationData: // 307 — HSA respiration array
			hsa := mesgdef.NewHsaRespirationData(msg)
			if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			interval := hsaInterval(hsa.ProcessingInterval)
			for i, raw := range hsa.RespirationRate {
				// Blanks: raw 240, 25200, 25300, 25400, 25500, and basetype.Sint16Invalid(32767)
				if raw == basetype.Sint16Invalid || raw == 240 || raw == 25200 || raw == 25300 || raw == 25400 || raw == 25500 {
					continue
				}
				ts := hsa.Timestamp.Add(time.Duration(i) * interval)
				if ts.Before(minSaneTimestamp) {
					continue
				}
				scaled := float64(raw) / 100.0
				if scaled <= 0 || scaled > 100 {
					continue
				}
				hsaResp = append(hsaResp, model.MonitoringSample{
					UserID:          userID,
					TS:              ts,
					RespirationRate: &scaled,
				})
			}

		case typedef.MesgNumHsaHeartRateData: // 308 — HSA HR, status-gated
			hsa := mesgdef.NewHsaHeartRateData(msg)
			if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			// Status: 0=SEARCHING, 1=LOCKED. Only import if locked.
			if hsa.Status != 1 {
				continue
			}
			interval := hsaInterval(hsa.ProcessingInterval)
			for i, hr := range hsa.HeartRate {
				if hr == 0 || hr == basetype.Uint8Invalid { // no reading
					continue
				}
				ts := hsa.Timestamp.Add(time.Duration(i) * interval)
				if ts.Before(minSaneTimestamp) {
					continue
				}
				hrVal := int16(hr)
				hsaHR = append(hsaHR, model.MonitoringSample{
					UserID:    userID,
					TS:        ts,
					HeartRate: &hrVal,
				})
			}

		case typedef.MesgNumHsaBodyBatteryData: // 314 — HSA body battery array
			hsa := mesgdef.NewHsaBodyBatteryData(msg)
			if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			hasHsaBB = true
			interval := hsaInterval(hsa.ProcessingInterval)
			for i, v := range hsa.Level {
				// Blank: -16 → NULL. Valid range: 0-100.
				if v == -16 || v < 0 || v > 100 {
					continue
				}
				ts := hsa.Timestamp.Add(time.Duration(i) * interval)
				if ts.Before(minSaneTimestamp) {
					continue
				}
				bb := int16(v)
				hsaBB = append(hsaBB, model.MonitoringSample{
					UserID:      userID,
					TS:          ts,
					BodyBattery: &bb,
				})
			}

		case typedef.MesgNumHsaWristTemperatureData: // 409 — HSA wrist temperature array
			hsa := mesgdef.NewHsaWristTemperatureData(msg)
			if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			interval := hsaInterval(hsa.ProcessingInterval)
			for i, raw := range hsa.Value {
				if raw == basetype.Uint16Invalid {
					continue
				}
				ts := hsa.Timestamp.Add(time.Duration(i) * interval)
				if ts.Before(minSaneTimestamp) {
					continue
				}
				tempC := float64(raw) / 1000.0
				hsaWristT = append(hsaWristT, model.MonitoringSample{
					UserID:            userID,
					TS:                ts,
					WristTemperatureC: &tempC,
				})
			}

		case typedef.MesgNumSpo2Data: // 269 — legacy SpO2
			spo2 := mesgdef.NewSpo2Data(msg)
			if spo2.Timestamp.IsZero() || spo2.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			pct, confidence := oxygenReading(spo2.ReadingSpo2, spo2.ReadingConfidence)
			if pct == nil {
				continue
			}
			sample := model.MonitoringSample{
				UserID:         userID,
				TS:             spo2.Timestamp,
				SpO2Pct:        pct,
				SpO2Confidence: confidence,
			}
			legacySpo2 = append(legacySpo2, sample)

		case typedef.MesgNumHsaSpo2Data: // 305 — HSA SpO2 array
			hsa := mesgdef.NewHsaSpo2Data(msg)
			if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
				continue
			}
			hasHsaSpo2 = true
			interval := hsaInterval(hsa.ProcessingInterval)
			for i, reading := range hsa.ReadingSpo2 {
				pct, confidence := oxygenReading(reading, confidenceAt(hsa.Confidence, i))
				if pct == nil {
					continue
				}
				ts := hsa.Timestamp.Add(time.Duration(i) * interval)
				if ts.Before(minSaneTimestamp) {
					continue
				}
				sample := model.MonitoringSample{
					UserID:         userID,
					TS:             ts,
					SpO2Pct:        pct,
					SpO2Confidence: confidence,
				}
				hsaSpo2 = append(hsaSpo2, sample)
			}

		case typedef.MesgNumMonitoringHrData: // 211 — resting HR
			resting.add(msg, offsets, account)
		}
	}

	if unknownTime > 0 {
		slog.Info("garmin monitoring: messages without a known time left out", "count", unknownTime)
	}

	// --- Pass 2: Merge with source priority ---
	merged := samplesByTime{}
	mergeSamples := merged.add

	// The first value of a field wins: HSA HR before that of monitoring (msg 55).
	mergeSamples(hsaHR)
	mergeSamples(legacyMonitoring)
	mergeSamples(hsaWristT)

	// Stress: prefer HSA if present, else legacy
	if hasHsaStress {
		mergeSamples(hsaStress)
	} else {
		mergeSamples(legacyStress)
	}

	// Body Battery: prefer HSA if present, else legacy (from msg 227)
	if hasHsaBB {
		mergeSamples(hsaBB)
	} else {
		mergeSamples(legacyBB)
	}

	// Respiration: HSA replaces legacy (no flag needed — HSA is always preferred)
	if len(hsaResp) > 0 {
		mergeSamples(hsaResp)
	} else {
		mergeSamples(legacyResp)
	}

	// SpO2: prefer HSA if present, else legacy
	if hasHsaSpo2 {
		mergeSamples(hsaSpo2)
	} else {
		mergeSamples(legacySpo2)
	}

	// NOTE: When HSA stress is present, we still want Body Battery from msg 227
	// if there is no HSA BB. The hasHsaStress flag only suppresses stress from 227,
	// not BB. This is already handled above since legacyStress and legacyBB are
	// separate slices with independent priority flags.

	return parsedMonitoringBData{
		Samples:   merged.sorted(),
		RestingHR: resting,
		FileTS:    firstFITTimestamp(fit.Messages),
	}, nil
}

// processMonitoringBFIT parses Garmin monitoring FIT file types 15, 28, 32.
// These files contain high-resolution sensor data: heart rate, stress, body battery,
// respiration, SpO2, wrist temperature, and activity type/intensity.
//
// Two-pass approach:
//  1. Collect all messages into typed slices, track HSA presence flags.
//  2. Merge into final []model.MonitoringSample with source priority (HSA > legacy).
func processMonitoringBFIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, window *monitoringWindow) (skipped string, err error) {
	var writes fitWrites
	account, err := loadUserLocation(ctx, db, userID)
	if err != nil {
		return "", err
	}
	parsed, err := decodeMonitoringB(data, userID, account)
	if err != nil {
		return "", err
	}

	if err := storeHealthFIT(ctx, fs, data, userID, "monitoring_b",
		fmt.Sprintf("monitoring_b_%s.fit", parsed.FileTS.Format("20060102_150405")), parsed.FileTS); err != nil {
		return "", err
	}

	if len(parsed.Samples) > 0 {
		if err := db.InsertMonitoringSamples(ctx, parsed.Samples); err != nil {
			writes.record(fmt.Errorf("insert monitoring samples: %w", err))
		} else {
			writes.record(nil)
			window.include(parsed.Samples)
		}
	}

	parsed.RestingHR.store(ctx, db, userID, &writes)
	return writes.result()
}

// monitoringClock completes the short timestamps of monitoring messages. Most of
// them, among them all with a heart rate, only carry the lower 16 bits
// (timestamp_16) and refer to the last full timestamp before them.
type monitoringClock struct {
	ref uint32 // FIT time, 0 while unknown
}

// maxMonitoringDisorder is how far, in seconds, a message can lie before the
// reference. The records of several sensors are not strictly in order.
const maxMonitoringDisorder = 3600

// set takes the full timestamp of a message, if it has one, as reference. An
// implausible one leaves none. It returns the zero time without a usable one.
func (c *monitoringClock) set(msg *proto.Message) time.Time {
	full := msg.FieldValueByNum(253)
	if !full.Valid(basetype.Uint32) {
		return time.Time{}
	}
	ts := fitTimestamp(msg)
	c.ref = 0
	if !ts.IsZero() {
		c.ref = full.Uint32()
	}
	return ts
}

// observe takes the full timestamp of any message. Only monitoring messages
// provide the reference, but another one shows a gap after which the 16 bits
// have wrapped. A gap without any message inside stays unnoticed.
func (c *monitoringClock) observe(at time.Time) {
	if c.ref != 0 && !at.IsZero() && int64(datetime.ToUint32(at))-int64(c.ref) > math.MaxInt16 {
		c.ref = 0
	}
}

// time returns the time of a monitoring message, the zero time if it is unknown.
func (c *monitoringClock) time(msg *proto.Message, short uint16) time.Time {
	if msg.FieldValueByNum(253).Valid(basetype.Uint32) {
		return c.set(msg)
	}
	if short == basetype.Uint16Invalid || c.ref == 0 {
		return time.Time{}
	}
	// The signed difference also places messages shortly before the reference.
	delta := int16(short - uint16(c.ref))
	if delta < -maxMonitoringDisorder {
		// More likely a gap of more than nine hours. It cannot be told from an
		// earlier time, nor can the messages after it.
		c.ref = 0
		return time.Time{}
	}
	at := c.ref + uint32(int32(delta))
	c.ref = max(c.ref, at)
	return datetime.ToTime(at)
}

// hsaInterval returns the processing interval as a time.Duration.
// Falls back to 60s if the interval is zero.
func hsaInterval(processingInterval uint16) time.Duration {
	if processingInterval == 0 || processingInterval == basetype.Uint16Invalid {
		return 60 * time.Second
	}
	return time.Duration(processingInterval) * time.Second
}

// oxygenReading returns an oxygen saturation and its confidence, or nil where
// the device has none. 0 and 240 stand for a missing reading.
func oxygenReading(reading, confidence uint8) (pct, conf *int16) {
	if reading == 0 || reading == 240 || reading == basetype.Uint8Invalid {
		return nil, nil
	}
	if confidence != basetype.Uint8Invalid {
		conf = new(int16(confidence))
	}
	return new(int16(reading)), conf
}

// confidenceAt reads a list that can be shorter than that of the readings.
func confidenceAt(list []uint8, i int) uint8 {
	if i < len(list) {
		return list[i]
	}
	return basetype.Uint8Invalid
}

// samplesByTime holds one sample for each time of a file. The database rejects
// a batch that names the same time twice.
type samplesByTime map[time.Time]*model.MonitoringSample

func (s samplesByTime) add(batch []model.MonitoringSample) {
	for i := range batch {
		src := &batch[i]
		// Equal instants must share a key, whatever zone they carry.
		at := src.TS.UTC()
		dst, ok := s[at]
		if !ok {
			dst = &model.MonitoringSample{UserID: src.UserID, TS: src.TS}
			s[at] = dst
		}
		mergeMonitoringSample(dst, src)
	}
}

func (s samplesByTime) sorted() []model.MonitoringSample {
	samples := make([]model.MonitoringSample, 0, len(s))
	for _, sample := range s {
		samples = append(samples, *sample)
	}
	slices.SortFunc(samples, func(a, b model.MonitoringSample) int { return a.TS.Compare(b.TS) })
	return samples
}

// mergeMonitoringSample merges non-nil fields from src into dst.
// Except for SpO2, existing fields in dst are not overwritten.
func mergeMonitoringSample(dst, src *model.MonitoringSample) {
	if dst.HeartRate == nil && src.HeartRate != nil {
		dst.HeartRate = src.HeartRate
	}
	if dst.ActivityType == nil && src.ActivityType != nil {
		dst.ActivityType = src.ActivityType
	}
	if dst.Intensity == nil && src.Intensity != nil {
		dst.Intensity = src.Intensity
	}
	if dst.TemperatureC == nil && src.TemperatureC != nil {
		dst.TemperatureC = src.TemperatureC
	}
	if dst.TemperatureMinC == nil && src.TemperatureMinC != nil {
		dst.TemperatureMinC = src.TemperatureMinC
	}
	if dst.TemperatureMaxC == nil && src.TemperatureMaxC != nil {
		dst.TemperatureMaxC = src.TemperatureMaxC
	}
	if dst.Stress == nil && src.Stress != nil {
		dst.Stress = src.Stress
	}
	if dst.BodyBattery == nil && src.BodyBattery != nil {
		dst.BodyBattery = src.BodyBattery
	}
	if dst.BodyBatteryDelta == nil && src.BodyBatteryDelta != nil {
		dst.BodyBatteryDelta = src.BodyBatteryDelta
	}
	if dst.RespirationRate == nil && src.RespirationRate != nil {
		dst.RespirationRate = src.RespirationRate
	}
	// Value and confidence belong to one reading. Of two readings the higher
	// value counts, then the higher confidence, as in InsertMonitoringSamples.
	if src.SpO2Pct != nil && (dst.SpO2Pct == nil || *src.SpO2Pct > *dst.SpO2Pct ||
		*src.SpO2Pct == *dst.SpO2Pct && src.SpO2Confidence != nil &&
			(dst.SpO2Confidence == nil || *src.SpO2Confidence > *dst.SpO2Confidence)) {
		dst.SpO2Pct, dst.SpO2Confidence = src.SpO2Pct, src.SpO2Confidence
	}
	if dst.SleepLevel == nil && src.SleepLevel != nil {
		dst.SleepLevel = src.SleepLevel
	}
	if dst.WristTemperatureC == nil && src.WristTemperatureC != nil {
		dst.WristTemperatureC = src.WristTemperatureC
	}
}
