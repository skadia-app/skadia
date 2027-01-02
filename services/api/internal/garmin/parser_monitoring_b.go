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
	FileTS    time.Time // first timestamp of the file, names its archived copy
}

// decodeMonitoringB decodes a raw monitoring_b FIT payload into typed samples without any I/O.
// Local days follow the offset in the file, else the account zone.
func decodeMonitoringB(raw []byte, userID string, account *time.Location) (parsedMonitoringBData, error) {
	dec := decoder.New(bytes.NewReader(raw), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		return parsedMonitoringBData{}, fmt.Errorf("decode monitoring_b FIT: %w", err)
	}

	offsets := collectFITOffsets(fit.Messages)
	collected := monitoringBCollector{userID: userID}
	for i := range fit.Messages {
		collected.collect(&fit.Messages[i], offsets, account)
	}
	if collected.unknownTime > 0 {
		slog.Info("garmin monitoring: messages without a known time left out", "count", collected.unknownTime)
	}
	return parsedMonitoringBData{
		Samples:   collected.samples(),
		RestingHR: collected.resting,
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
func processMonitoringBFIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) (skipped string, err error) {
	var writes fitWrites
	account, err := loadUserLocation(ctx, db, userID)
	if err != nil {
		return "", err
	}
	parsed, err := decodeMonitoringB(data, userID, account)
	if err != nil {
		return "", err
	}

	if err := storeHealthFIT(ctx, fs, data, userID, "monitoring_b", parsed.FileTS); err != nil {
		return "", err
	}

	if len(parsed.Samples) > 0 {
		if err := db.InsertMonitoringSamples(ctx, parsed.Samples); err != nil {
			writes.record(fmt.Errorf("insert monitoring samples: %w", err))
		} else {
			writes.record(nil)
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

// pulseReading returns a heart rate, or nil where there is none.
func pulseReading(bpm uint8) *int16 {
	if bpm == 0 || bpm == basetype.Uint8Invalid {
		return nil
	}
	return new(int16(bpm))
}

// bodyBatteryReading returns a body battery, or nil where there is none. Negative
// levels stand for a missing reading.
func bodyBatteryReading(level int) *int16 {
	if level < 0 || level > 100 {
		return nil
	}
	return new(int16(level))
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
