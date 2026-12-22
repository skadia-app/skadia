package fitimport

import (
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type fitActivityMessages struct {
	fileId               *mesgdef.FileId
	records              []*mesgdef.Record
	deviceInfos          []*mesgdef.DeviceInfo
	userProfile          *mesgdef.UserProfile
	zonesTarget          *mesgdef.ZonesTarget
	timeInZones          []*mesgdef.TimeInZone
	laps                 []*mesgdef.Lap
	splits               []*mesgdef.Split
	splitSummaries       []*mesgdef.SplitSummary
	lengths              []*mesgdef.Length
	climbPros            []*mesgdef.ClimbPro
	rrIntervals          []uint16
	events               []*mesgdef.Event
	sets                 []*mesgdef.Set
	jumps                []*mesgdef.Jump
	hrs                  []*mesgdef.Hr
	segmentLaps          []*mesgdef.SegmentLap
	workout              *mesgdef.Workout
	workoutSteps         []*mesgdef.WorkoutStep
	devDataIds           []*mesgdef.DeveloperDataId
	fieldDescs           []*mesgdef.FieldDescription
	diveSummary          *mesgdef.DiveSummary
	diveSettingsMsg      *mesgdef.DiveSettings
	diveGasMsgs          []*mesgdef.DiveGas
	maxMetData           *mesgdef.MaxMetData
	fileCreatorSWVersion int
	deviceSettingsMsg    *mesgdef.DeviceSettings

	// GPS heading points from gps_metadata messages (timestamp → heading in degrees)
	gpsHeadings []gpsHeadingPoint

	// Sport message (MesgNum 12) fallback for files with no sport in session (Polar, WHOOP)
	sportFallbackSport    typedef.Sport
	sportFallbackSubSport typedef.SubSport
	sportFallbackName     string
	// Activity message: NumSessions for multi-sport and two clocks for timezone fallback.
	activityNumSessions    int
	activityLocalTimestamp time.Time
	activityTimestamp      time.Time
}

func fitSessionMessages(messages []proto.Message) []proto.Message {
	var sessions []proto.Message
	for i := range messages {
		if messages[i].Num == typedef.MesgNumSession {
			sessions = append(sessions, messages[i])
		}
	}
	return sessions
}

func collectFITActivityMessages(raw []proto.Message) fitActivityMessages {
	var messages fitActivityMessages
	for i := range raw {
		switch raw[i].Num {
		case typedef.MesgNumFileId:
			messages.fileId = mesgdef.NewFileId(&raw[i])
		case typedef.MesgNumRecord:
			messages.records = append(messages.records, mesgdef.NewRecord(&raw[i]))
		case typedef.MesgNumDeviceInfo:
			messages.deviceInfos = append(messages.deviceInfos, mesgdef.NewDeviceInfo(&raw[i]))
		case typedef.MesgNumUserProfile:
			messages.userProfile = mesgdef.NewUserProfile(&raw[i])
		case typedef.MesgNumZonesTarget:
			messages.zonesTarget = mesgdef.NewZonesTarget(&raw[i])
		case typedef.MesgNumTimeInZone:
			messages.timeInZones = append(messages.timeInZones, mesgdef.NewTimeInZone(&raw[i]))
		case typedef.MesgNumLap:
			messages.laps = append(messages.laps, mesgdef.NewLap(&raw[i]))
		case typedef.MesgNumSplit:
			messages.splits = append(messages.splits, mesgdef.NewSplit(&raw[i]))
		case typedef.MesgNumSplitSummary:
			messages.splitSummaries = append(messages.splitSummaries, mesgdef.NewSplitSummary(&raw[i]))
		case typedef.MesgNumLength:
			messages.lengths = append(messages.lengths, mesgdef.NewLength(&raw[i]))
		case typedef.MesgNumClimbPro:
			messages.climbPros = append(messages.climbPros, mesgdef.NewClimbPro(&raw[i]))
		case typedef.MesgNumHrv:
			hrv := mesgdef.NewHrv(&raw[i])
			for _, rrMs := range hrv.Time {
				// HRV Time: Scale 1000, Units s → raw uint16 value = ms
				// Valid range: 1–4999 ms (20–1200 bpm). 0 and 0xFFFF are invalid.
				if rrMs > 0 && rrMs != 0xFFFF && rrMs < 5000 {
					messages.rrIntervals = append(messages.rrIntervals, rrMs)
				}
			}
		case typedef.MesgNumEvent:
			messages.events = append(messages.events, mesgdef.NewEvent(&raw[i]))
		case typedef.MesgNumSet:
			messages.sets = append(messages.sets, mesgdef.NewSet(&raw[i]))
		case typedef.MesgNumJump:
			messages.jumps = append(messages.jumps, mesgdef.NewJump(&raw[i]))
		case typedef.MesgNumHr:
			messages.hrs = append(messages.hrs, mesgdef.NewHr(&raw[i]))
		case typedef.MesgNumSegmentLap:
			messages.segmentLaps = append(messages.segmentLaps, mesgdef.NewSegmentLap(&raw[i]))
		case typedef.MesgNumWorkout:
			messages.workout = mesgdef.NewWorkout(&raw[i])
		case typedef.MesgNumWorkoutStep:
			messages.workoutSteps = append(messages.workoutSteps, mesgdef.NewWorkoutStep(&raw[i]))
		case typedef.MesgNumDeveloperDataId:
			messages.devDataIds = append(messages.devDataIds, mesgdef.NewDeveloperDataId(&raw[i]))
		case typedef.MesgNumFieldDescription:
			messages.fieldDescs = append(messages.fieldDescs, mesgdef.NewFieldDescription(&raw[i]))
		case typedef.MesgNumDiveSummary:
			messages.diveSummary = mesgdef.NewDiveSummary(&raw[i])
		case typedef.MesgNumDiveSettings:
			messages.diveSettingsMsg = mesgdef.NewDiveSettings(&raw[i])
		case typedef.MesgNumDiveGas:
			messages.diveGasMsgs = append(messages.diveGasMsgs, mesgdef.NewDiveGas(&raw[i]))
		case typedef.MesgNumMaxMetData:
			messages.maxMetData = mesgdef.NewMaxMetData(&raw[i])
		case typedef.MesgNumGpsMetadata:
			gm := mesgdef.NewGpsMetadata(&raw[i])
			if gm.Heading != basetype.Uint16Invalid {
				// Scale: 100, Units: degrees (uint16 / 100.0 = degrees)
				messages.gpsHeadings = append(messages.gpsHeadings, gpsHeadingPoint{
					Time:    gm.Timestamp,
					Heading: float64(gm.Heading) / 100.0,
				})
			}
		case typedef.MesgNumSport:
			sportMsg := mesgdef.NewSport(&raw[i])
			if sportMsg.Sport != typedef.SportInvalid {
				messages.sportFallbackSport = sportMsg.Sport
				messages.sportFallbackSubSport = sportMsg.SubSport
			}
			if sportMsg.Name != basetype.StringInvalid && sportMsg.Name != "" {
				messages.sportFallbackName = sportMsg.Name
			}
		case typedef.MesgNumActivity:
			actMsg := mesgdef.NewActivity(&raw[i])
			if actMsg.NumSessions != basetype.Uint16Invalid && actMsg.NumSessions > 0 {
				messages.activityNumSessions = int(actMsg.NumSessions)
			}
			// Relative device times or unpaired clocks cannot determine a UTC offset.
			timestamp, localTimestamp := actMsg.TimestampUint32(), actMsg.LocalTimestampUint32()
			if timestamp >= typedef.DateTimeMin.Uint32() && timestamp != typedef.DateTimeInvalid.Uint32() &&
				localTimestamp >= typedef.LocalDateTimeMin.Uint32() && localTimestamp != typedef.LocalDateTimeInvalid.Uint32() {
				messages.activityLocalTimestamp, messages.activityTimestamp = actMsg.LocalTimestamp, actMsg.Timestamp
			}
		case typedef.MesgNumFileCreator:
			fc := mesgdef.NewFileCreator(&raw[i])
			if fc.SoftwareVersion != basetype.Uint16Invalid {
				messages.fileCreatorSWVersion = int(fc.SoftwareVersion)
			}
		case typedef.MesgNumDeviceSettings:
			messages.deviceSettingsMsg = mesgdef.NewDeviceSettings(&raw[i])
		}
	}

	return messages
}

func applyActivityStreams(data *model.ActivityData, messages fitActivityMessages, fileMessages []proto.Message) {
	if messages.generated() {
		for _, record := range messages.records {
			record.Timestamp = FractionalRecordTime(record)
		}
	}
	// Extract streams, track, sensors
	data.Streams = ExtractStreams(messages.records, messages.fieldDescs)
	data.RRIntervals = messages.rrIntervals
	if len(data.Streams) > 0 {
		data.TrackPoints, data.HasHighRateTrack = ExtractHighRateTrackPointsWithFlag(data.Streams, fileMessages)
	} else {
		data.TrackPoints = ExtractTrackPoints(messages.records)
	}
	data.Sensors = ExtractSensors(messages.deviceInfos)
}

func applyActivityCollections(data *model.ActivityData, messages fitActivityMessages) {
	// Extract laps, splits, lengths, climb pro events
	data.Laps = ExtractLaps(messages.laps)
	data.Splits = ExtractSplits(messages.splits)
	data.SplitSummaries = ExtractSplitSummaries(messages.splitSummaries)
	data.Lengths = ExtractLengths(messages.lengths)
	data.ClimbProEvents = ExtractClimbProEvents(messages.climbPros)

	// New FIT SDK record collections
	data.Events = ExtractEvents(messages.events)
	data.Sets = ExtractSets(messages.sets)
	data.Jumps = ExtractJumps(messages.jumps)
	data.HrData = ExtractHrData(messages.hrs)
	data.SegmentLaps = ExtractSegmentLaps(messages.segmentLaps)
}
