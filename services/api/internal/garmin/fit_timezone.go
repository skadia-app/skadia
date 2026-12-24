package garmin

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

const (
	maxFITTimezoneOffset = 14 * time.Hour
	mesgNumSleepMetadata = typedef.MesgNum(273)
	mesgNumReadiness     = typedef.MesgNum(369)
)

// loadUserLocation loads the user's configured IANA time zone as a *time.Location.
// Falls back to time.UTC when db is nil, the value is empty, or the zone name is unknown.
// If the zone cannot be read, the import must fail: a value stored under a
// guessed day would stay there.
func loadUserLocation(ctx context.Context, db *database.DB, userID string) (*time.Location, error) {
	if db == nil {
		return time.UTC, nil
	}
	now, err := db.AccountNow(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("read account time zone: %w", err)
	}
	return now.Location(), nil
}

// localDay returns the calendar day of an instant: in the offset of the device
// file if it has one, else in the account zone.
func localDay(ts time.Time, offset, account *time.Location) string {
	loc := time.UTC
	if offset != nil {
		loc = offset
	} else if account != nil {
		loc = account
	}
	return ts.In(loc).Format(time.DateOnly)
}

// offsetLocation returns a zone with a fixed offset, false if the offset is
// not plausible.
func offsetLocation(offset time.Duration) (*time.Location, bool) {
	if offset < -maxFITTimezoneOffset || offset > maxFITTimezoneOffset {
		return nil, false
	}
	return time.FixedZone("", int(offset.Round(time.Second)/time.Second)), true
}

func offsetFromTimestampPair(utcTS, localTS time.Time) (*time.Location, bool) {
	if utcTS.IsZero() || localTS.IsZero() {
		return nil, false
	}
	if utcTS.Before(minSaneTimestamp) || localTS.Before(minSaneTimestamp) {
		return nil, false
	}
	return offsetLocation(localTS.Sub(utcTS))
}

// fitFileCreatedTime extracts file_id.time_created when present and sane.
func fitFileCreatedTime(messages []proto.Message) time.Time {
	for i := range messages {
		if messages[i].Num == typedef.MesgNumFileId {
			return plausibleCreation(mesgdef.NewFileId(&messages[i]))
		}
	}
	return time.Time{}
}

// plausibleCreation returns the creation time of a file, the zero time if it
// is missing or implausible.
func plausibleCreation(id *mesgdef.FileId) time.Time {
	if id.TimeCreated.Before(minSaneTimestamp) {
		return time.Time{}
	}
	return id.TimeCreated
}

// fitMessageLocalLocation extracts a fixed UTC-to-local offset from a single
// FIT message when it carries one:
//   - msg 55 (Monitoring): LocalTimestamp - Timestamp
//   - msg 103 (MonitoringInfo): LocalTimestamp - Timestamp
//   - msg 162 (TimestampCorrelation): LocalTimestamp - Timestamp
//   - msg 273 (sleep metadata): field 2 (signed offset in seconds, or FIT
//     local_timestamp paired with field 253 or fileCreatedUTC)
//   - msg 369 (training readiness): field 20 (local_timestamp) - field 253 (timestamp)
func fitMessageLocalLocation(msg *proto.Message, fileCreatedUTC time.Time) (*time.Location, bool) {
	switch msg.Num {
	case typedef.MesgNumMonitoring:
		mon := mesgdef.NewMonitoring(msg)
		return offsetFromTimestampPair(mon.Timestamp, mon.LocalTimestamp)
	case typedef.MesgNumMonitoringInfo: // 103
		mi := mesgdef.NewMonitoringInfo(msg)
		if mi.TimestampUint32() == basetype.Uint32Invalid || mi.LocalTimestampUint32() == basetype.Uint32Invalid {
			return nil, false
		}
		return offsetFromTimestampPair(mi.Timestamp, mi.LocalTimestamp)

	case typedef.MesgNumTimestampCorrelation: // 162
		tc := mesgdef.NewTimestampCorrelation(msg)
		if tc.TimestampUint32() == basetype.Uint32Invalid || tc.LocalTimestampUint32() == basetype.Uint32Invalid {
			return nil, false
		}
		return offsetFromTimestampPair(tc.Timestamp, tc.LocalTimestamp)

	case mesgNumSleepMetadata: // 273
		v := msg.FieldValueByNum(2)
		switch {
		case v.Type() == proto.TypeInt32 && v.Valid(basetype.Sint32):
			return offsetLocation(time.Duration(v.Int32()) * time.Second)
		case v.Type() == proto.TypeInt16 && v.Valid(basetype.Sint16):
			return offsetLocation(time.Duration(v.Int16()) * time.Second)
		case v.Type() == proto.TypeUint32 && v.Valid(basetype.Uint32):
			localTS := datetime.ToTime(v.Uint32())
			if localTS.Before(minSaneTimestamp) {
				return offsetLocation(time.Duration(v.Uint32()) * time.Second)
			}
			utcTS := fitTimestamp(msg)
			if utcTS.IsZero() {
				utcTS = fileCreatedUTC
			}
			return offsetFromTimestampPair(utcTS, localTS)
		}

	case mesgNumReadiness: // 369
		if local := msg.FieldValueByNum(20); local.Valid(basetype.Uint32) {
			return offsetFromTimestampPair(fitTimestamp(msg), datetime.ToTime(local.Uint32()))
		}
	}

	return nil, false
}

// fitOffsets records when each offset became applicable, independently of
// message ordering. The first observation also covers earlier samples.
type fitOffset struct {
	at  time.Time
	loc *time.Location
}

type fitOffsets []fitOffset

func collectFITOffsets(messages []proto.Message) fitOffsets {
	created := fitFileCreatedTime(messages)
	var offsets fitOffsets
	for i := range messages {
		msg := &messages[i]
		if loc, ok := fitMessageLocalLocation(msg, created); ok {
			ts := fitTimestamp(msg)
			if ts.IsZero() && msg.Num == mesgNumSleepMetadata {
				ts = created
			}
			offsets = append(offsets, fitOffset{ts, loc})
		}
	}
	offsets.sort()
	return offsets
}

func (offsets fitOffsets) sort() {
	sort.SliceStable(offsets, func(i, j int) bool { return offsets[i].at.Before(offsets[j].at) })
}

func (offsets fitOffsets) at(ts time.Time) *time.Location {
	i := sort.Search(len(offsets), func(i int) bool { return offsets[i].at.After(ts) })
	if len(offsets) == 0 {
		return nil
	}
	return offsets[max(0, i-1)].loc
}

func (offsets fitOffsets) seconds(ts time.Time) *int {
	if loc := offsets.at(ts); loc != nil {
		_, sec := ts.In(loc).Zone()
		return &sec
	}
	return nil
}
