package fitimport

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrInvalidMultisport marks a decoded multi-session file whose disciplines
// cannot be recovered safely. Single-activity and metadata fallbacks would
// silently discard part of the recording.
var ErrInvalidMultisport = errors.New("invalid multisport FIT")

// ParseMultiSessionFIT parses a FIT file and returns one ActivityData per session.
// For single-session files (the common case) it returns a slice with exactly one element.
func ParseMultiSessionFIT(data []byte, filename string) ([]*model.ActivityData, error) {
	return parseMultiSessionFIT(data, filename, false)
}

// ParseMultiSessionFITForReprocess preserves the original session boundaries
// of existing activities. Older imports combined same-sport sessions even
// across profile changes. Reprocessing an existing row cannot split it into
// a parent and children and must not drop the subsequent sessions' totals.
func ParseMultiSessionFITForReprocess(data []byte, filename string) ([]*model.ActivityData, error) {
	return parseMultiSessionFIT(data, filename, true)
}

func parseMultiSessionFIT(data []byte, filename string, preserveMergedProfiles bool) ([]*model.ActivityData, error) {
	fit, err := decodeFIT(data)
	if err != nil && strings.Contains(err.Error(), "invalid basetype") {
		patched := patchDeprecatedBaseTypes(data)
		fit, err = decodeFIT(patched)
	}
	if err != nil {
		return nil, fmt.Errorf("decode FIT (multi-session): %w", err)
	}

	sessionMsgs := fitSessionMessages(fit.Messages)
	merge := len(sessionMsgs) > 1 && canMergeSessions(sessionMsgs, preserveMergedProfiles)
	if len(sessionMsgs) <= 1 || merge {
		ad, err := buildActivityFromSessions(fit.Messages, filename, sessionMsgs, merge)
		if err != nil {
			return nil, err
		}
		return []*model.ActivityData{ad}, nil
	}

	// Multi-session: build sub-FITs partitioned by session time range
	// Collect all record and high-rate GPS (mesg 467) messages in a single pass
	var allRecords []timedRecord
	var allHighRateGPS []proto.Message
	for i := range fit.Messages {
		switch fit.Messages[i].Num {
		case typedef.MesgNumRecord:
			r := mesgdef.NewRecord(&fit.Messages[i])
			allRecords = append(allRecords, timedRecord{at: r.Timestamp, message: &fit.Messages[i]})
		case mesgNumHighRateGPS:
			allHighRateGPS = append(allHighRateGPS, fit.Messages[i])
		}
	}

	// Resolve each end before discarding records, timer events or GPS bursts
	// that may belong to a leg whose device summary closed early.
	ends := multisportSessionEnds(fit.Messages, sessionMsgs, allRecords)
	details := partitionSessionDetails(fit.Messages, sessionMsgs, ends)
	var results []*model.ActivityData
	for i, sessionMsg := range sessionMsgs {
		session := mesgdef.NewSession(&sessionMsg)

		// Bug 2: Skip the multisport summary session (sport=18). It is a
		// roll-up of all disciplines and must not be imported as a child activity.
		if session.Sport == typedef.SportMultisport {
			continue
		}

		if session.StartTime.IsZero() {
			return nil, fmt.Errorf("%w: session %d has no start time", ErrInvalidMultisport, i+1)
		}
		sessionStart := session.StartTime
		sessionEnd := ends[i]

		// Partition records that fall within this session's time range.
		var sessionRecords []proto.Message
		for _, r := range allRecords {
			if !r.at.Before(sessionStart) && !r.at.After(sessionEnd) {
				sessionRecords = append(sessionRecords, *r.message)
			}
		}

		sessionFIT := buildSessionFIT(fit, sessionMsg, sessionRecords)
		sessionFIT.Messages = append(sessionFIT.Messages, details[i]...)
		for i := range allHighRateGPS {
			if ts, ok := highRateGPSTimestamp(&allHighRateGPS[i]); ok {
				if !ts.Before(sessionStart) && (sessionEnd.IsZero() || !ts.After(sessionEnd)) {
					sessionFIT.Messages = append(sessionFIT.Messages, allHighRateGPS[i])
				}
			}
		}
		sessionFilename := fmt.Sprintf("%s_session%d", filename, i+1)

		ad, err := buildActivityFromSessions(sessionFIT.Messages, sessionFilename, []proto.Message{sessionMsg}, false)
		if err != nil {
			return nil, fmt.Errorf("%w: parse session %d: %w", ErrInvalidMultisport, i+1, err)
		}

		// A summary can overlap the next discipline. The partition boundary
		// governs the leg's durations as well as its records.
		clipSessionEnd(ad, sessionEnd)

		// Bug 1: Transition sessions (sport=3, e.g. T1/T2 in triathlon) must be
		// marked explicitly so the importer can handle them differently from real
		// sport disciplines (no Geo/ML enrichment needed).
		if session.Sport == typedef.SportTransition {
			ad.SportType = "transition"
		}

		results = append(results, ad)
	}

	if len(results) == 0 {
		return nil, fmt.Errorf("%w: no disciplines", ErrInvalidMultisport)
	}
	discardAmbiguousFTP(results)
	return results, nil
}

type timedRecord struct {
	at      time.Time
	message *proto.Message
}

// multisportSessionEnds considers records up to the next discipline. A
// record at its start may close a continuous leg, but by itself cannot
// extend an earlier summary across a gap between disciplines.
func multisportSessionEnds(all, messages []proto.Message, records []timedRecord) []time.Time {
	sessions := make([]*mesgdef.Session, len(messages))
	var starts []time.Time
	for i := range messages {
		s := mesgdef.NewSession(&messages[i])
		if s.Sport != typedef.SportMultisport && !s.StartTime.IsZero() {
			sessions[i] = s
			starts = append(starts, s.StartTime)
		}
	}
	slices.SortFunc(starts, time.Time.Compare)
	starts = slices.Compact(starts)
	limits := make([]time.Time, len(messages))
	for i, s := range sessions {
		if s != nil {
			j, _ := slices.BinarySearchFunc(starts, s.StartTime, time.Time.Compare)
			if j+1 < len(starts) {
				limits[i] = starts[j+1]
			}
		}
	}
	// A stop after an early summary still bounds the extension. Resolve
	// shared-boundary event ownership before computing each final end.
	details := partitionSessionDetails(all, messages, limits)
	ends := make([]time.Time, len(messages))
	for i, s := range sessions {
		if s == nil {
			continue
		}
		end := sessionEndTime(s, s.StartTime)
		if end.Before(s.StartTime) {
			end = s.StartTime
		}
		if !limits[i].IsZero() && !end.Before(limits[i]) {
			ends[i] = limits[i]
			continue
		}
		ends[i] = end
		if !slices.ContainsFunc(records, func(r timedRecord) bool {
			return r.at.After(end) && (limits[i].IsZero() || r.at.Before(limits[i]))
		}) {
			continue
		}
		var candidate []*mesgdef.Record
		for _, r := range records {
			if !r.at.Before(s.StartTime) && (limits[i].IsZero() || !r.at.After(limits[i])) {
				candidate = append(candidate, mesgdef.NewRecord(r.message))
			}
		}
		var events []*mesgdef.Event
		for j := range details[i] {
			if details[i][j].Num == typedef.MesgNumEvent {
				events = append(events, mesgdef.NewEvent(&details[i][j]))
			}
		}
		var distance float64
		if s.TotalDistance != basetype.Uint32Invalid {
			distance = float64(s.TotalDistance) / 100
		}
		transitions := activitytime.Transitions(ExtractEvents(events))
		ends[i] = activityutil.ContiguousRecordingEnd(ExtractStreams(candidate, nil), end, timerStoppedAt(transitions), distance, transitions)
	}
	return ends
}

// partitionSessionDetails assigns a message to at most one discipline.
// At a shared boundary a timer stop closes the earlier leg while a start
// opens the later one. Prefer the explicit lap range when present.
func partitionSessionDetails(all, messages []proto.Message, ends []time.Time) [][]proto.Message {
	parts := make([][]proto.Message, len(messages))
	sessions := make([]*mesgdef.Session, len(messages))
	for i := range messages {
		s := mesgdef.NewSession(&messages[i])
		if s.Sport != typedef.SportMultisport {
			sessions[i] = s
		}
	}
	for i := range all {
		m := &all[i]
		var at time.Time
		var closing bool
		var lap *mesgdef.Lap
		switch m.Num {
		case typedef.MesgNumLap:
			lap = mesgdef.NewLap(m)
			at = lap.StartTime
			if at.IsZero() {
				at, closing = lap.Timestamp, true
			}
		case typedef.MesgNumEvent:
			event := mesgdef.NewEvent(m)
			at = event.Timestamp
			closing = event.Event == typedef.EventTimer && event.EventType != typedef.EventTypeStart
		default:
			continue
		}
		owner := -1
		for j, session := range sessions {
			if session == nil {
				continue
			}
			if lap != nil && lap.MessageIndex != typedef.MessageIndexInvalid &&
				session.FirstLapIndex != basetype.Uint16Invalid && session.NumLaps != basetype.Uint16Invalid && session.NumLaps > 0 {
				idx := int(lap.MessageIndex&typedef.MessageIndexMask) - int(session.FirstLapIndex)
				if idx >= 0 && idx < int(session.NumLaps) {
					owner = j
					break
				}
				continue
			}
			if at.IsZero() || at.Before(session.StartTime) || (!ends[j].IsZero() && at.After(ends[j])) {
				continue
			}
			owner = j
			if (closing && !at.Equal(session.StartTime)) || (!closing && !at.Equal(ends[j])) {
				break
			}
		}
		if owner >= 0 {
			parts[owner] = append(parts[owner], *m)
		}
	}
	return parts
}

func collectSessionFITMessages(original []proto.Message, sessionMsg proto.Message, records []proto.Message) []proto.Message {
	var messages []proto.Message

	// Carry over FileId
	for i := range original {
		if original[i].Num == typedef.MesgNumFileId {
			messages = append(messages, original[i])
			break
		}
	}

	// Carry over developer data metadata in canonical order (DeveloperDataId before FieldDescription)
	// so per-session parsing preserves clear-text developer field names, definitions, and app detection.
	for i := range original {
		if original[i].Num == typedef.MesgNumDeveloperDataId {
			messages = append(messages, original[i])
		}
	}
	for i := range original {
		if original[i].Num == typedef.MesgNumFieldDescription {
			messages = append(messages, original[i])
		}
	}

	// Records for this session
	messages = append(messages, records...)

	// The session message itself
	messages = append(messages, sessionMsg)

	// DeviceInfo messages (all — they describe the recording device)
	for i := range original {
		if original[i].Num == typedef.MesgNumDeviceInfo {
			messages = append(messages, original[i])
		}
	}

	// UserProfile and ZonesTarget (same for all sessions)
	for i := range original {
		if original[i].Num == typedef.MesgNumUserProfile ||
			original[i].Num == typedef.MesgNumZonesTarget {
			messages = append(messages, original[i])
		}
	}

	return messages
}

// canMergeSessions recognises joined recordings with at least two matching
// disciplines. Compare the raw FIT pair before normalisation, which can map
// different profiles to the same subtype with different electric flags.
func canMergeSessions(messages []proto.Message, preserveMergedProfiles bool) bool {
	var first *mesgdef.Session
	count := 0
	for i := range messages {
		s := mesgdef.NewSession(&messages[i])
		if s.Sport == typedef.SportMultisport {
			continue
		}
		if first == nil {
			first = s
		} else if s.Sport != first.Sport || (!preserveMergedProfiles && s.SubSport != first.SubSport) {
			return false
		}
		count++
	}
	return count >= 2
}

// mergeSessionTotals aggregates metrics from sessions[1:] into ad.
// buildActivityData already populated ad from sessions[0]. This function
// sums additive fields (distance, time, elevation, calories, TSS), takes
// max/min for extremes (HR, power, speed, altitude), and extends the time
// range. Used when GOTOES-merged same-sport files are collapsed to one activity.
func mergeSessionTotals(ad *model.ActivityData, sessionMsgs []proto.Message) {
	if len(sessionMsgs) <= 1 {
		return
	}

	for i := 1; i < len(sessionMsgs); i++ {
		s := mesgdef.NewSession(&sessionMsgs[i])
		if s.Sport == typedef.SportMultisport {
			continue
		}

		// --- Additive fields ---
		if s.TotalDistance != 0xFFFFFFFF {
			ad.DistanceM += float64(s.TotalDistance) / 100.0
			ad.TotalsOrigins.Distance = model.OriginDeviceSession
		}
		// Timer time <= elapsed time per session (FIT semantics); a session
		// closed early by a broken exporter is raised to its timer, as for the
		// first session in buildActivityData.
		var elapsedS, timerS int
		if s.TotalElapsedTime != 0xFFFFFFFF {
			elapsedS = int(s.TotalElapsedTime / 1000)
		}
		if s.TotalTimerTime != 0xFFFFFFFF {
			timerS = int(s.TotalTimerTime / 1000)
		}
		// Only undated files lack enough information to use outer bounds.
		if ad.StartedAt.IsZero() && s.StartTime.IsZero() {
			ad.ElapsedTimeS += max(elapsedS, timerS)
		}
		ad.DeviceMovingTimeS += timerS
		if s.TotalAscent != 0xFFFF {
			ad.ElevationGainM += float64(s.TotalAscent)
			ad.TotalsOrigins.Elevation = model.OriginDeviceSession
		}
		if s.TotalDescent != 0xFFFF {
			ad.ElevationLossM += float64(s.TotalDescent)
			ad.TotalsOrigins.Elevation = model.OriginDeviceSession
		}
		if s.TotalCalories != basetype.Uint16Invalid {
			ad.TotalCalories += int(s.TotalCalories)
		}
		if s.TrainingStressScore != 0xFFFF {
			ad.TSS += float64(s.TrainingStressScore) / 10.0
		}

		// --- Max fields ---
		if s.MaxHeartRate != 0xFF && s.MaxHeartRate != 0 && int(s.MaxHeartRate) > ad.MaxHeartRate {
			ad.MaxHeartRate = int(s.MaxHeartRate)
		}
		if s.MaxPower != 0xFFFF && s.MaxPower != 0 && int(s.MaxPower) > ad.MaxPowerW {
			ad.MaxPowerW = int(s.MaxPower)
		}
		var maxSpd float64
		if s.EnhancedMaxSpeed != 0xFFFFFFFF && s.EnhancedMaxSpeed != 0 {
			maxSpd = float64(s.EnhancedMaxSpeed) / 1000.0
		} else if s.MaxSpeed != 0xFFFF {
			maxSpd = float64(s.MaxSpeed) / 1000.0
		}
		if maxSpd > ad.MaxSpeedMS {
			ad.MaxSpeedMS = maxSpd
		}
		if s.EnhancedMaxAltitude != 0xFFFFFFFF {
			maxAlt := float64(s.EnhancedMaxAltitude)/5.0 - 500.0
			if maxAlt > ad.MaxElevationM {
				ad.MaxElevationM = maxAlt
			}
		}

		// --- Min fields ---
		if s.MinHeartRate != basetype.Uint8Invalid && s.MinHeartRate != 0 {
			if ad.MinHeartRate == 0 || int(s.MinHeartRate) < ad.MinHeartRate {
				ad.MinHeartRate = int(s.MinHeartRate)
			}
		}
		if s.EnhancedMinAltitude != 0xFFFFFFFF {
			minAlt := float64(s.EnhancedMinAltitude)/5.0 - 500.0
			if ad.MinElevationM == 0 || minAlt < ad.MinElevationM {
				ad.MinElevationM = minAlt
			}
		}

		// --- Time range ---
		if !s.StartTime.IsZero() && (ad.StartedAt.IsZero() || s.StartTime.Before(ad.StartedAt)) {
			ad.StartedAt = s.StartTime
		}
		if end := sessionEndTime(s, s.StartTime); end.After(ad.EndedAt) {
			ad.EndedAt = end
		}
	}

	// Reconcile timer amounts against the same union used for later cuts.
	var sources []activitytime.Source
	for i := range sessionMsgs {
		session := mesgdef.NewSession(&sessionMsgs[i])
		if session.Sport == typedef.SportMultisport {
			continue
		}
		w := activitytime.Window{Start: session.StartTime, End: sessionEndTime(session, session.StartTime)}
		source := activitytime.Source{Window: w, Events: ad.Events}
		if session.TotalTimerTime != basetype.Uint32Invalid {
			source.Timer = new(int(math.Round(float64(session.TotalTimerTime) / 1000)))
			source.Exact = new(time.Duration(session.TotalTimerTime) * time.Millisecond)
		}
		sources = append(sources, source)
	}
	combined, transitions := activitytime.Combine(sources)
	// A missing raw session start makes its timer location unknown, but
	// cannot discard the outer bounds already recovered from its records.
	if !ad.StartedAt.IsZero() && (combined.Start.IsZero() || ad.StartedAt.Before(combined.Start)) {
		combined.Start = ad.StartedAt
	}
	if ad.EndedAt.After(combined.End) {
		combined.End = ad.EndedAt
	}
	if !combined.Start.IsZero() {
		combined.Apply(ad)
		finishActivityWindow(ad, activitytime.Transitions(ad.Events))
		if ad.TimerTimeS != nil && len(transitions) > 0 {
			ad.Events = slices.DeleteFunc(ad.Events, func(e model.EventRecord) bool { return e.Event == int16(typedef.EventTimer) })
			ad.Events = append(ad.Events, transitions...)
			slices.SortStableFunc(ad.Events, func(a, b model.EventRecord) int { return a.Timestamp.Compare(b.Timestamp) })
		}
	} else {
		ad.TimerTimeS = nil
	}
	if ad.TimerTimeS != nil {
		ad.DeviceMovingTimeS = *ad.TimerTimeS
	} else {
		ad.DeviceMovingTimeS = min(ad.DeviceMovingTimeS, ad.ElapsedTimeS)
	}
	ad.MovingTimeS = activityutil.DeviceBoundedMovingTime(ad.Streams, ad.SportType, ad.SubType, ad.DeviceMovingTimeS, ad.ElapsedTimeS)
	activityutil.SetDeviceMovingTimeOrigin(ad)

	// Recalculate avg speed from merged totals (more accurate than any single session)
	if ad.MovingTimeS > 0 && ad.DistanceM > 0 {
		ad.AvgSpeedMS = ad.DistanceM / float64(ad.MovingTimeS)
	}

	// Note: AvgHeartRate, AvgPower, AvgCadence, AvgTemperature are left from
	// sessions[0]. Computing accurate weighted averages requires timer-time weights
	// which adds complexity for marginal gain.
}
