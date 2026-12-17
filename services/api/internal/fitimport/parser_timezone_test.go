package fitimport

import (
	"bytes"
	"testing"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

func timezoneActivityMesg(timestamp, localTimestamp time.Time) proto.Message {
	activity := mesgdef.NewActivity(nil)
	activity.Timestamp = timestamp
	activity.LocalTimestamp = localTimestamp
	return activity.ToMesg(nil)
}

func TestParseFITPairsActivityTimezoneClocks(t *testing.T) {
	activityUTC := windowTestStart.Add(65 * time.Minute)
	activityLocal := activityUTC.Add(-30 * time.Minute)
	deviceClock := datetime.Epoch().Add(20 * time.Minute)
	var missing time.Time

	for _, tt := range []struct {
		name      string
		messages  []proto.Message
		wantLocal time.Time
		wantUTC   time.Time
	}{
		{
			name:      "same Activity message, not session start or end",
			messages:  []proto.Message{timezoneActivityMesg(activityUTC, activityLocal)},
			wantLocal: activityLocal,
			wantUTC:   activityUTC,
		},
		{
			name:      "zero offset is valid",
			messages:  []proto.Message{timezoneActivityMesg(activityUTC, activityUTC)},
			wantLocal: activityUTC,
			wantUTC:   activityUTC,
		},
		{
			name:     "incomplete messages cannot be paired",
			messages: []proto.Message{timezoneActivityMesg(activityUTC, missing), timezoneActivityMesg(missing, activityLocal)},
		},
		{
			name:     "relative device time is not an absolute clock",
			messages: []proto.Message{timezoneActivityMesg(deviceClock, deviceClock)},
		},
		{
			name:      "incomplete later message does not overwrite pair",
			messages:  []proto.Message{timezoneActivityMesg(activityUTC, activityLocal), timezoneActivityMesg(missing, activityUTC)},
			wantLocal: activityLocal,
			wantUTC:   activityUTC,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := encodeWindowTestMessages(t,
				windowTestRecords(0, time.Hour, 10*time.Minute),
				[]proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, time.Hour, time.Hour, time.Hour)},
				tt.messages,
			)
			data, err := ParseFIT(bytes.NewReader(raw), "timezone.fit")
			if err != nil {
				t.Fatalf("ParseFIT: %v", err)
			}
			if !data.LocalTimestamp.Equal(tt.wantLocal) || !data.LocalTimestampUTC.Equal(tt.wantUTC) {
				t.Fatalf("FIT local/UTC pair = %v / %v, want %v / %v",
					data.LocalTimestamp, data.LocalTimestampUTC, tt.wantLocal, tt.wantUTC)
			}
		})
	}
}

func TestParseMultiSessionFITKeepsActivityTimezonePairWhenMerged(t *testing.T) {
	activityUTC := windowTestStart.Add(65 * time.Minute)
	activityLocal := activityUTC.Add(-30 * time.Minute)
	raw := encodeWindowTestMessages(t,
		windowTestRecords(0, time.Hour, 10*time.Minute),
		[]proto.Message{
			windowTestSessionMesg(typedef.SportCycling, 0, 30*time.Minute, 30*time.Minute, 30*time.Minute),
			windowTestSessionMesg(typedef.SportCycling, 30*time.Minute, time.Hour, 30*time.Minute, 30*time.Minute),
			timezoneActivityMesg(activityUTC, activityLocal),
		},
	)
	data := parseMergedWindowTestFIT(t, raw)
	if !data.LocalTimestamp.Equal(activityLocal) || !data.LocalTimestampUTC.Equal(activityUTC) {
		t.Fatalf("merged activity lost FIT local/UTC pair: %v / %v", data.LocalTimestamp, data.LocalTimestampUTC)
	}
}
