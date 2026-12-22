package garmin

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

const (
	maxFITTimezoneOffset = 14 * time.Hour
	mesgNumSleepMetadata = typedef.MesgNum(273)
	mesgNumReadiness     = typedef.MesgNum(369)
)

// loadUserLocation loads the user's configured IANA time zone as a *time.Location.
// Falls back to time.UTC when db is nil, the value is empty, or the zone name is unknown.
func loadUserLocation(ctx context.Context, db *database.DB, userID string) *time.Location {
	if db == nil {
		return time.UTC
	}
	zone, err := db.AccountTimeZone(ctx, userID)
	if err != nil {
		slog.Warn("garmin: account time zone not available, falling back to UTC", "reason", importutil.LogReason(err))
		return time.UTC
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// resolveLocation returns primary if non-nil, else fallback if non-nil, else time.UTC.
func resolveLocation(primary, fallback *time.Location) *time.Location {
	if primary != nil {
		return primary
	}
	if fallback != nil {
		return fallback
	}
	return time.UTC
}

// fixedOffsetLocation constructs a fixed-offset *time.Location for a validated
// UTC-to-local duration offset.
func fixedOffsetLocation(offset time.Duration) *time.Location {
	secs := int(offset.Round(time.Second) / time.Second)
	sign := "+"
	abs := secs
	if abs < 0 {
		sign = "-"
		abs = -abs
	}
	name := fmt.Sprintf("UTC%s%02d:%02d", sign, abs/3600, (abs%3600)/60)
	return time.FixedZone(name, secs)
}

func validTimezoneOffset(offset time.Duration) bool {
	return offset >= -maxFITTimezoneOffset && offset <= maxFITTimezoneOffset
}

func offsetFromTimestampPair(utcTS, localTS time.Time) (*time.Location, bool) {
	if utcTS.IsZero() || localTS.IsZero() {
		return nil, false
	}
	if utcTS.Before(minSaneTimestamp) || localTS.Before(minSaneTimestamp) {
		return nil, false
	}
	offset := localTS.Sub(utcTS)
	if !validTimezoneOffset(offset) {
		return nil, false
	}
	return fixedOffsetLocation(offset), true
}

// fitFileCreatedTime extracts file_id.time_created when present and sane.
func fitFileCreatedTime(messages []proto.Message) time.Time {
	for i := range messages {
		if messages[i].Num == typedef.MesgNumFileId {
			fid := mesgdef.NewFileId(&messages[i])
			if !fid.TimeCreated.IsZero() && !fid.TimeCreated.Before(minSaneTimestamp) {
				return fid.TimeCreated
			}
			break
		}
	}
	return time.Time{}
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
		switch v.Type() {
		case proto.TypeInt32:
			if !v.Valid(basetype.Sint32) {
				return nil, false
			}
			offset := time.Duration(v.Int32()) * time.Second
			if validTimezoneOffset(offset) {
				return fixedOffsetLocation(offset), true
			}
		case proto.TypeInt16:
			if !v.Valid(basetype.Sint16) {
				return nil, false
			}
			offset := time.Duration(v.Int16()) * time.Second
			if validTimezoneOffset(offset) {
				return fixedOffsetLocation(offset), true
			}
		case proto.TypeUint32:
			if !v.Valid(basetype.Uint32) {
				return nil, false
			}
			raw := v.Uint32()
			if localTS := datetime.ToTime(raw); !localTS.IsZero() && !localTS.Before(minSaneTimestamp) {
				utcTS := fileCreatedUTC
				if rawUTC := msg.FieldValueByNum(253); rawUTC.Valid(basetype.Uint32) {
					if candidate := datetime.ToTime(rawUTC.Uint32()); !candidate.IsZero() && !candidate.Before(minSaneTimestamp) {
						utcTS = candidate
					}
				}
				return offsetFromTimestampPair(utcTS, localTS)
			}
			offset := time.Duration(raw) * time.Second
			if validTimezoneOffset(offset) {
				return fixedOffsetLocation(offset), true
			}
		}

	case mesgNumReadiness: // 369
		rawUTC := msg.FieldValueByNum(253)
		rawLocal := msg.FieldValueByNum(20)
		if !rawUTC.Valid(basetype.Uint32) || !rawLocal.Valid(basetype.Uint32) {
			return nil, false
		}
		return offsetFromTimestampPair(datetime.ToTime(rawUTC.Uint32()), datetime.ToTime(rawLocal.Uint32()))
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
