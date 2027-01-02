package garmin

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/muktihari/fit/profile/basetype"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The readings that the platform gives over a day. The limits are those of the
// device files. A day without a reading has no samples and no error. An error
// means that there are readings which cannot be understood; its text has none of
// them.

// PulseOfDay converts the pulse of one day.
func PulseOfDay(userID string, day time.Time, a *garminapi.DailyHeartRate) ([]model.MonitoringSample, error) {
	if a == nil {
		return nil, nil
	}
	var columns []readingColumn
	for _, d := range a.HeartRateValueDescriptors {
		columns = append(columns, readingColumn{d.Index, d.Key})
	}
	return dayReadings(userID, day, columns, "heartrate", a.HeartRateValues, func(s *model.MonitoringSample, v uint8) {
		s.HeartRate = pulseReading(v)
	})
}

// BodyBatteryOfDay converts the body battery of one day.
func BodyBatteryOfDay(userID string, r garminapi.BodyBatteryDailyReport) ([]model.MonitoringSample, error) {
	day, err := time.Parse(time.DateOnly, r.Date)
	if err != nil {
		return nil, errors.New("body battery without a day")
	}
	var columns []readingColumn
	for _, d := range r.BodyBatteryValueDescriptorDTOList {
		columns = append(columns, readingColumn{d.BodyBatteryValueDescriptorIndex, d.BodyBatteryValueDescriptorKey})
	}
	return dayReadings(userID, day, columns, "level", r.BodyBatteryValuesArray, func(s *model.MonitoringSample, v uint8) {
		s.BodyBattery = bodyBatteryReading(int(v))
	})
}

// OxygenOfDay converts the oxygen saturation of one day. Only single readings
// count. The hourly means in the same answer are not measurements.
func OxygenOfDay(userID string, day time.Time, a *garminapi.DailySpO2) ([]model.MonitoringSample, error) {
	if a == nil {
		return nil, nil
	}
	var columns []readingColumn
	for _, d := range a.SpO2SingleValuesDescriptorList {
		columns = append(columns, readingColumn{d.Spo2ValueDescriptorIndex, d.Spo2ValueDescriptorKey})
	}
	return dayReadings(userID, day, columns, "spo2", a.SpO2SingleValues, func(s *model.MonitoringSample, v uint8) {
		s.SpO2Pct, _ = oxygenReading(v, basetype.Uint8Invalid)
	})
}

// readingColumn describes a column of a list of readings.
type readingColumn struct {
	index *float64
	key   string
}

// dayReadings converts rows with a time in milliseconds and a value. set stores a
// value in its field unless it is out of range. Of two readings at the same time
// the first counts, for oxygen the higher one.
func dayReadings(userID string, day time.Time, columns []readingColumn, value string, rows [][]json.RawMessage, set func(*model.MonitoringSample, uint8)) ([]model.MonitoringSample, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	// The day of the account in any zone.
	const maxZoneOffset = 14 * time.Hour
	from, to := day.Add(-maxZoneOffset), day.Add(24*time.Hour+maxZoneOffset)
	ofDay := func(at time.Time) bool { return !at.Before(from) && at.Before(to) }

	atColumn, valueColumn, ok := findReadingColumns(columns, value)
	if !ok {
		// Garmin lists the times of a day without readings and describes nothing.
		if !slices.ContainsFunc(rows, func(row []json.RawMessage) bool { return !onlyTime(row, ofDay) }) {
			return nil, nil
		}
		return nil, errors.New("readings without a description")
	}

	samples := samplesByTime{}
	unreadable := false
	for _, row := range rows {
		v, ok := readingNumber(row, valueColumn)
		if ok && (v == nil || *v < 0 || *v > math.MaxUint8) {
			continue
		}
		at, timed := readingNumber(row, atColumn)
		if !ok || !timed || at == nil {
			unreadable = true
			continue
		}
		sample := model.MonitoringSample{UserID: userID, TS: time.UnixMilli(int64(*at)).UTC()}
		if !ofDay(sample.TS) {
			unreadable = true
			continue
		}
		bare := sample
		if set(&sample, uint8(math.Round(*v))); sample != bare {
			samples.add([]model.MonitoringSample{sample})
		}
	}
	if len(samples) == 0 && unreadable {
		return nil, errors.New("no readable time or value")
	}
	return samples.sorted(), nil
}

// onlyTime tells whether a row holds a time of the day and nothing else.
func onlyTime(row []json.RawMessage, ofDay func(time.Time) bool) bool {
	times := 0
	for column := range row {
		v, ok := readingNumber(row, column)
		if !ok || v != nil && !ofDay(time.UnixMilli(int64(*v))) {
			return false
		}
		if v != nil {
			times++
		}
	}
	return times == 1
}

// findReadingColumns finds the time and the value whose key contains the given
// word. Of two columns the one that is not the time is the value.
func findReadingColumns(columns []readingColumn, word string) (at, value int, ok bool) {
	at, value = -1, -1
	for _, c := range columns {
		if c.index == nil || *c.index < 0 || *c.index > math.MaxInt16 || *c.index != math.Trunc(*c.index) {
			continue
		}
		index, key := int(*c.index), strings.ToLower(c.key)
		switch {
		case strings.Contains(key, "timestamp"):
			if at < 0 {
				at = index
			}
		case value < 0 && (len(columns) == 2 || strings.Contains(key, word)):
			value = index
		}
	}
	return at, value, at >= 0 && value >= 0 && at != value
}

// readingNumber returns a number of a row, nil if it is missing. ok is false for
// any other kind of value.
func readingNumber(row []json.RawMessage, column int) (v *float64, ok bool) {
	if column >= len(row) {
		return nil, true
	}
	if json.Unmarshal(row[column], &v) != nil {
		return nil, false
	}
	return v, true
}
