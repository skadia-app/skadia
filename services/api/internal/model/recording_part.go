package model

import "time"

// ReportedValues are the values a service lists for an activity itself, in
// contrast to those of its recording. 0 is absent.
type ReportedValues struct {
	StartedAt       time.Time
	ElapsedTimeS    int
	AvgHeartRate    float64
	MaxHeartRate    int
	AvgCadence      float64
	AvgTemperatureC float64
	MaxElevationM   float64
	MinElevationM   float64
	TotalCalories   int
	TSS             float64
}

// ShownStreams returns the points of the part the activity shows, which are all
// points unless Partial is set.
func (d *ActivityData) ShownStreams() []StreamPoint {
	if !d.Partial {
		return d.Streams
	}
	return StreamPointsBetween(d.Streams, &d.StartedAt, &d.EndedAt)
}

// StreamPointsBetween returns the points recorded between both times, in their
// order. A nil bound is open, and both are inclusive.
func StreamPointsBetween(points []StreamPoint, from, to *time.Time) []StreamPoint {
	var result []StreamPoint
	for _, p := range points {
		if TimeBetween(p.Time, from, to) {
			result = append(result, p)
		}
	}
	return result
}

// TimeBetween reports whether t is between both times. A nil bound is open, and
// both are inclusive.
func TimeBetween(t time.Time, from, to *time.Time) bool {
	return (from == nil || !t.Before(*from)) && (to == nil || !t.After(*to))
}

// PartOfRecording returns a copy for an activity that shows only a part of the
// recording. It keeps what holds for every part: identity, sport, devices and
// the rows of the recording. It leaves out every value measured or summed up
// over the whole recording, such as distance, heart rate, calories, training
// load, time in zones and pedal analytics. Only the caller knows which of them
// the part has. Writers of a stored activity keep its value for those that stay
// absent (see Partial).
//
// A new field belongs in the copy only if it holds for every part.
func (d *ActivityData) PartOfRecording() *ActivityData {
	part := &ActivityData{
		Partial: true,

		ImportPendingHash:     d.ImportPendingHash,
		ImportGearIDs:         d.ImportGearIDs,
		ImportGearCandidates:  d.ImportGearCandidates,
		ImportGearUnavailable: d.ImportGearUnavailable,
		ImportGearOutcome:     d.ImportGearOutcome,
		MoreRecordings:        d.MoreRecordings,
		Reported:              d.Reported,

		FileHash:             d.FileHash,
		FileFormat:           d.FileFormat,
		OriginalName:         d.OriginalName,
		Source:               d.Source,
		FileCreatorSWVersion: d.FileCreatorSWVersion,
		Timezone:             d.Timezone,
		Title:                d.Title,
		Description:          d.Description,
		Tags:                 d.Tags,
		Visibility:           d.Visibility,
		SportType:            d.SportType,
		SubType:              d.SubType,
		FitSportID:           d.FitSportID,
		FitSubSportID:        d.FitSubSportID,
		SportName:            d.SportName,
		SportProfileName:     d.SportProfileName,
		SportIndex:           d.SportIndex,
		NumSessions:          d.NumSessions,
		IsIndoor:             d.IsIndoor,
		IsElectric:           d.IsElectric,
		IsVirtual:            d.IsVirtual,
		IsCommute:            d.IsCommute,
		IsManualEntry:        d.IsManualEntry,
		SportConflictPending: d.SportConflictPending,
		SwimStroke:           d.SwimStroke,
		PoolLengthM:          d.PoolLengthM,
		PoolLengthUnit:       d.PoolLengthUnit,
		Workout:              d.Workout,
		WorkoutSteps:         d.WorkoutSteps,
		WorkoutID:            d.WorkoutID,
		StartedAt:            d.StartedAt,
		EndedAt:              d.EndedAt,
		ElapsedTimeS:         d.ElapsedTimeS,
	}
	part.CopyRecordingRowsFrom(d)
	return part
}

// CopyRecordingRowsFrom shares the file's samples, detail records and device
// identity with the activity. Session zones and totals describe a particular
// window, so the caller selects them separately.
func (d *ActivityData) CopyRecordingRowsFrom(file *ActivityData) {
	d.RecordingProfile = file.RecordingProfile
	d.SourceDevice = file.SourceDevice
	d.RecordingDevice = file.RecordingDevice
	d.Sensors = file.Sensors
	d.DeveloperFieldDefs = file.DeveloperFieldDefs
	d.DeveloperApps = file.DeveloperApps
	d.LocalTimestamp = file.LocalTimestamp
	d.LocalTimestampUTC = file.LocalTimestampUTC
	d.DeviceUtcOffset = file.DeviceUtcOffset
	d.DeviceTzOffsetQuarters = file.DeviceTzOffsetQuarters
	d.DiveSettings = file.DiveSettings
	d.DiveGases = file.DiveGases
	d.HasGPS = file.HasGPS
	d.Streams = file.Streams
	d.TrackPoints = file.TrackPoints
	d.HasHighRateTrack = file.HasHighRateTrack
	d.RRIntervals = file.RRIntervals
	d.HrData = file.HrData
	d.Events = file.Events
	d.Laps = file.Laps
	d.LapTimeInZones = file.LapTimeInZones
	d.SegmentLaps = file.SegmentLaps
	d.SegmentLapTimeInZones = file.SegmentLapTimeInZones
	d.Splits = file.Splits
	d.SplitSummaries = file.SplitSummaries
	d.Lengths = file.Lengths
	d.ClimbProEvents = file.ClimbProEvents
	d.Sets = file.Sets
	d.Jumps = file.Jumps
}
