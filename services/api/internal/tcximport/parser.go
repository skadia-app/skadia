package tcximport

import (
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
	"github.com/skadia-app/skadia/services/api/internal/model"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
)

// xmlFlexInt unmarshals XML text as int16, tolerating float notation ("711.0", "143.56").
type xmlFlexInt int16

func (f *xmlFlexInt) UnmarshalText(text []byte) error {
	s := string(text)
	if v, err := strconv.ParseInt(s, 10, 16); err == nil {
		*f = xmlFlexInt(v)
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = xmlFlexInt(math.Round(v))
	return nil
}

// xmlFlexIntLarge is like xmlFlexInt but for int (calories and implausible power
// can exceed the int16 range).
type xmlFlexIntLarge int

func (f *xmlFlexIntLarge) UnmarshalText(text []byte) error {
	s := string(text)
	if v, err := strconv.ParseInt(s, 10, 32); err == nil {
		*f = xmlFlexIntLarge(v)
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = xmlFlexIntLarge(math.Round(v))
	return nil
}

// TCX XML structures

type tcxDatabase struct {
	XMLName    xml.Name      `xml:"TrainingCenterDatabase"`
	Activities tcxActivities `xml:"Activities"`
}

type tcxActivities struct {
	Activity []tcxActivity `xml:"Activity"`
}

type tcxActivity struct {
	Sport   string     `xml:"Sport,attr"`
	ID      string     `xml:"Id"`
	Creator tcxCreator `xml:"Creator"`
	Laps    []tcxLap   `xml:"Lap"`
}

type tcxCreator struct {
	Name      string `xml:"Name"`
	ProductID int    `xml:"ProductID"`
}

type tcxLap struct {
	StartTime        string          `xml:"StartTime,attr"`
	TotalTimeSeconds *float64        `xml:"TotalTimeSeconds"`
	DistanceMeters   float64         `xml:"DistanceMeters"`
	MaximumSpeed     *float64        `xml:"MaximumSpeed"`
	Calories         xmlFlexIntLarge `xml:"Calories"`
	AvgHR            *tcxHRVal       `xml:"AverageHeartRateBpm"`
	MaxHR            *tcxHRVal       `xml:"MaximumHeartRateBpm"`
	AvgCadence       *xmlFlexInt     `xml:"Cadence"`
	Track            []tcxTrack      `xml:"Track"`
	Extensions       *tcxLapExt      `xml:"Extensions"`
}

type tcxTiming struct {
	Timer  *float64 `xml:"TimerSeconds"`
	Moving *float64 `xml:"MovingSeconds"`
}
type tcxLapExt struct {
	Timing *tcxTiming `xml:"urn:skadia:activity:1 Timing"`
	LX     *tcxLX     `xml:"LX"`
}

type tcxLX struct {
	AvgSpeed   *float64    `xml:"AvgSpeed"`
	AvgWatts   *xmlFlexInt `xml:"AvgWatts"`
	MaxWatts   *xmlFlexInt `xml:"MaxWatts"`
	MaxBikeCad *xmlFlexInt `xml:"MaxBikeCadence"`
	AvgRunCad  *xmlFlexInt `xml:"AvgRunCadence"`
	MaxRunCad  *xmlFlexInt `xml:"MaxRunCadence"`
}

type tcxTrack struct {
	Points []tcxTrackpoint `xml:"Trackpoint"`
}

type tcxHRVal struct {
	Value xmlFlexInt `xml:"Value"`
}

type tcxTrackpoint struct {
	Time      string       `xml:"Time"`
	Position  *tcxPosition `xml:"Position"`
	Altitude  *float64     `xml:"AltitudeMeters"`
	Distance  *float64     `xml:"DistanceMeters"`
	HR        *tcxHRVal    `xml:"HeartRateBpm"`
	Cadence   *xmlFlexInt  `xml:"Cadence"`
	Extension tcxTPExt     `xml:"Extensions"`
}

type tcxPosition struct {
	Lat float64 `xml:"LatitudeDegrees"`
	Lon float64 `xml:"LongitudeDegrees"`
}

type tcxTPExt struct {
	TPX tcxTPX `xml:"TPX"`
}

type tcxTPX struct {
	Watts *xmlFlexIntLarge `xml:"Watts"`
	Speed *float64         `xml:"Speed"`
}

// timeBounds are the times a recording covers. Laps and points outside them
// were written with a wrong clock.
type timeBounds struct{ first, last time.Time }

func (b timeBounds) contains(t time.Time) bool {
	return !t.IsZero() && !t.Before(b.first) && !t.After(b.last)
}

func (b timeBounds) within(points []model.StreamPoint) []model.StreamPoint {
	var kept []model.StreamPoint
	for i := range points {
		if b.contains(points[i].Time) {
			kept = append(kept, model.StreamPoint{Time: points[i].Time})
		}
	}
	return kept
}

// recordingBounds judges all laps together: one lap can consist of a single
// point and has nothing to compare it with. A lap without points counts with
// its start and end.
func recordingBounds(laps []tcxLap) timeBounds {
	var times []model.StreamPoint
	add := func(t time.Time) { times = append(times, model.StreamPoint{Time: t}) }
	for i := range laps {
		if start, err := time.Parse(time.RFC3339Nano, laps[i].StartTime); err == nil {
			add(start)
			if s := activityutil.FinitePtr(laps[i].TotalTimeSeconds); s != nil && *s >= 0 && *s <= math.MaxInt32 {
				add(start.Add(time.Duration(*s * float64(time.Second))))
			}
		}
		for _, track := range laps[i].Track {
			for _, point := range track.Points {
				if t, err := time.Parse(time.RFC3339Nano, point.Time); err == nil {
					add(t)
				}
			}
		}
	}
	first, last := activityutil.RecordingBounds(times)
	return timeBounds{first, last}
}

func validPointDistance(distance *float64) bool {
	return distance == nil || elevfilter.ValidImportDistance(*distance)
}

// Check raw readings before duplicate timestamps can overwrite them.
func (track tcxTrack) appendStreams(streams []model.StreamPoint) ([]model.StreamPoint, error) {
	for _, pt := range track.Points {
		distance := activityutil.FinitePtr(pt.Distance)
		if !validPointDistance(distance) {
			return nil, fmt.Errorf("invalid TCX trackpoint distance")
		}
		t, err := time.Parse(time.RFC3339Nano, pt.Time)
		if err != nil {
			continue
		}

		sp := model.StreamPoint{Time: t, DistanceM: distance}

		if pt.Position != nil && activityutil.IsValidGPSCoord(pt.Position.Lat, pt.Position.Lon) {
			lat := pt.Position.Lat
			lng := pt.Position.Lon
			sp.Lat = &lat
			sp.Lng = &lng
		}

		sp.AltitudeM = activityutil.FinitePtr(pt.Altitude)

		if pt.HR != nil {
			hr := int16(pt.HR.Value)
			sp.HeartRate = &hr
		}

		if pt.Cadence != nil {
			v := int16(*pt.Cadence)
			sp.Cadence = &v
		}

		if w := pt.Extension.TPX.Watts; w != nil && *w >= 0 && *w <= math.MaxInt16 {
			v := int16(*w)
			sp.PowerW = &v
		}

		sp.SpeedMS = activityutil.FinitePtr(pt.Extension.TPX.Speed)

		streams = append(streams, sp)
	}
	return streams, nil
}

func ParseTCX(r io.Reader, filename string) (*model.ActivityData, error) {
	var tcx tcxDatabase
	if err := xml.NewDecoder(r).Decode(&tcx); err != nil {
		return nil, fmt.Errorf("decode TCX: %w", err)
	}

	if len(tcx.Activities.Activity) == 0 {
		return nil, fmt.Errorf("no activities found in TCX file")
	}

	act := tcx.Activities.Activity[0]

	resolved := mapTCXSport(act.Sport)
	source, sourceDevice, recordingDevice := parseTCXCreator(act.Creator)

	tuple, patch, err := sporttax.NormalizeSportTuple(resolved.Tuple.SportType, resolved.Tuple.SubType)
	if err != nil {
		return nil, err
	}
	modifiers := sporttax.ApplyModifierPatch(sporttax.ModifierValues{}, patch)
	modifiers = sporttax.ApplyModifierPatch(modifiers, resolved.Patch)
	sport, subType := tuple.SportType, tuple.SubType

	data := &model.ActivityData{
		FileFormat:      "tcx",
		OriginalName:    filename,
		Source:          source,
		SourceDevice:    sourceDevice,
		SportType:       sport,
		SubType:         subType,
		IsElectric:      modifiers.IsElectric,
		IsVirtual:       modifiers.IsVirtual,
		RecordingDevice: recordingDevice,
	}

	// Aggregate lap data
	var totalTime float64
	var totalDistance float64
	var totalHRWeighted float64
	var totalHRTime float64
	var maxHR int

	// L35: Max 10M trackpoints to prevent OOM from malformed/malicious files.
	const maxTrackpoints = 10_000_000
	var totalPoints int

	var streams []model.StreamPoint
	var trackPoints []model.TrackPoint
	var elevGain, elevLoss float64
	var maxEle, minEle float64
	var maxSpeed float64
	var allElevations []float64 // Collect elevations for filtering
	var allDistances []float64  // Collect cumulative distances for elevation filtering
	minEle = math.MaxFloat64
	maxEle = -math.MaxFloat64

	data.StartedAt, _ = time.Parse(time.RFC3339, act.ID)
	var windows []activitytime.Source
	bounds := recordingBounds(act.Laps)
	for index, lap := range act.Laps {
		// "NaN" and "Infinity" parse as floats; such values count as absent.
		var lapSeconds float64
		var recorded *int
		if timer := activityutil.FinitePtr(lap.TotalTimeSeconds); timer != nil && *timer >= 0 && *timer <= math.MaxInt32 {
			lapSeconds = *timer
			recorded = new(int(math.Round(lapSeconds)))
		}
		timerSeconds := lapSeconds
		if lap.Extensions != nil && lap.Extensions.Timing != nil {
			// Generated summaries put wall time in the standard duration field.
			recorded = nil
			timerSeconds = 0
			if v := activityutil.FinitePtr(lap.Extensions.Timing.Timer); v != nil && *v >= 0 && *v <= lapSeconds {
				recorded = new(int(math.Round(*v)))
				timerSeconds = *v
			}
		}
		lap.DistanceMeters = activityutil.FiniteValue(lap.DistanceMeters)
		lap.MaximumSpeed = activityutil.FinitePtr(lap.MaximumSpeed)
		totalTime += lapSeconds
		totalDistance += lap.DistanceMeters
		if !elevfilter.ValidImportDistance(lap.DistanceMeters) || !elevfilter.ValidImportDistance(totalDistance) {
			return nil, fmt.Errorf("invalid TCX lap distance")
		}

		// Count trackpoints for limit check.
		for _, track := range lap.Track {
			totalPoints += len(track.Points)
		}
		if totalPoints > maxTrackpoints {
			return nil, fmt.Errorf("TCX file exceeds %d trackpoint limit", maxTrackpoints)
		}

		if lap.AvgHR != nil && lapSeconds > 0 {
			totalHRWeighted += float64(lap.AvgHR.Value) * lapSeconds
			totalHRTime += lapSeconds
		}
		if lap.MaxHR != nil && int(lap.MaxHR.Value) > maxHR {
			maxHR = int(lap.MaxHR.Value)
		}

		// Build Lap entry
		lapStart, _ := time.Parse(time.RFC3339, lap.StartTime)
		l := model.LapRecord{
			MessageIndex:      index,
			ID:                uuid.New().String(),
			StartTime:         lapStart,
			TotalElapsedTimeS: lapSeconds,
			TotalTimerTimeS:   timerSeconds,
			HasTimer:          recorded != nil,
			TotalDistanceM:    lap.DistanceMeters,
			TotalCalories:     int(lap.Calories),
		}
		if lap.Extensions != nil && lap.Extensions.Timing != nil {
			if m := activityutil.FinitePtr(lap.Extensions.Timing.Moving); m != nil && *m >= 0 && *m <= lapSeconds {
				l.TotalMovingTimeS = *m
				if len(act.Laps) == 1 {
					data.ExportedMovingTimeS = new(int(math.Round(*m)))
				}
			}
		}
		if lap.AvgHR != nil {
			l.AvgHeartRate = int(lap.AvgHR.Value)
		}
		if lap.MaxHR != nil {
			l.MaxHeartRate = int(lap.MaxHR.Value)
		}
		if lap.AvgCadence != nil {
			l.AvgCadence = int(*lap.AvgCadence)
		}
		if lap.MaximumSpeed != nil {
			l.MaxSpeedMS = *lap.MaximumSpeed
			if *lap.MaximumSpeed > maxSpeed {
				maxSpeed = *lap.MaximumSpeed
			}
		}
		if lap.Extensions != nil && lap.Extensions.LX != nil {
			lx := lap.Extensions.LX
			if lx.AvgWatts != nil {
				l.AvgPowerW = int(*lx.AvgWatts)
			}
			if lx.MaxWatts != nil {
				l.MaxPowerW = int(*lx.MaxWatts)
			}
			if lx.MaxBikeCad != nil {
				l.MaxCadence = int(*lx.MaxBikeCad)
			}
			if lx.AvgRunCad != nil {
				l.AvgCadence = int(*lx.AvgRunCad)
			}
			if lx.MaxRunCad != nil {
				l.MaxCadence = int(*lx.MaxRunCad)
			} else if lx.MaxBikeCad != nil {
				l.MaxCadence = int(*lx.MaxBikeCad)
			}
		}
		offset := len(streams)
		for _, track := range lap.Track {
			streams, err = track.appendStreams(streams)
			if err != nil {
				return nil, err
			}
		}

		// Track coverage belongs to this lap only. A later unsampled lap
		// still contributes its duration and any gap before its start.
		first, last := activityutil.StreamTimeBounds(bounds.within(streams[offset:]))
		if !bounds.contains(l.StartTime) {
			l.StartTime = first
		}
		if l.StartTime.IsZero() || (!first.IsZero() && first.Before(l.StartTime)) {
			l.StartTime = first
		}
		if l.StartTime.IsZero() {
			l.StartTime = data.EndedAt
			if l.StartTime.IsZero() {
				l.StartTime = data.StartedAt
			}
		}
		if !l.StartTime.IsZero() {
			if data.StartedAt.IsZero() || l.StartTime.Before(data.StartedAt) {
				data.StartedAt = l.StartTime
			}
			l.EndTime = l.StartTime.Add(time.Duration(lapSeconds * float64(time.Second)))
			if last.After(l.EndTime) {
				l.EndTime = last
			}
			if l.EndTime.After(data.EndedAt) {
				data.EndedAt = l.EndTime
			}
		}
		w := activitytime.Window{Start: l.StartTime, End: l.EndTime, Timer: recorded}
		if !w.Start.IsZero() {
			l.TotalElapsedTimeS = w.End.Sub(w.Start).Seconds()
		}
		lapSource := activitytime.Source{Window: w}
		if recorded != nil {
			lapSource.Exact = new(time.Duration(l.TotalTimerTimeS * float64(time.Second)))
		}
		windows = append(windows, lapSource)
		data.Laps = append(data.Laps, l)
	}

	// Consolidate duplicate timestamps (preserving distinct sub-second points)
	// before computing device maxSpeed, track geometry, and summary stats.
	// Capture device-reported TPX maxSpeed BEFORE FillMissingDistanceAndSpeed
	// so TCX files without TPX speed do not derive inflated maxSpeed from
	// raw unsmoothed distance deltas (especially on sub-second intervals).
	streams = activityutil.ConsolidateParsedStreams(streams, activityutil.ConflictLastNonNil).Points
	for i := range streams {
		if streams[i].SpeedMS != nil && *streams[i].SpeedMS > maxSpeed {
			maxSpeed = *streams[i].SpeedMS
		}
	}
	streams = activityutil.FillMissingDistanceAndSpeed(activityutil.FixDistanceResets(streams))
	for i := range streams {
		sp := &streams[i]
		// Resets and GPS gaps can push otherwise valid readings over the limit.
		if !validPointDistance(sp.DistanceM) {
			return nil, fmt.Errorf("invalid TCX cumulative distance")
		}
		if sp.Lat != nil && sp.Lng != nil {
			trackPoints = append(trackPoints, model.TrackPoint{Lat: *sp.Lat, Lng: *sp.Lng})
		}
		if sp.AltitudeM != nil {
			alt := *sp.AltitudeM
			if sp.DistanceM != nil {
				allElevations = append(allElevations, alt)
				allDistances = append(allDistances, *sp.DistanceM)
			}
			if alt < minEle {
				minEle = alt
			}
			if alt > maxEle {
				maxEle = alt
			}
		}
	}

	data.Streams = streams
	window, events := activitytime.CombineRoundedLaps(windows)
	if !window.Start.IsZero() {
		window.Apply(data)
		if len(windows) > 1 {
			data.Events = events
		}
	} else {
		data.ElapsedTimeS = int(math.Round(totalTime))
	}
	if data.TimerTimeS != nil {
		data.DeviceMovingTimeS = *data.TimerTimeS
	}
	activityutil.RecomputeMovingTimeForSport(data, sport, subType)

	// Distance / Elevation
	data.DistanceM = totalDistance
	data.TotalsOrigins.Distance = model.OriginParserDerived
	data.TotalsOrigins.Elevation = model.OriginParserDerived

	// Apply Savitzky-Goyal filter to reduce elevation noise (GPS ±5-15m)
	// Calculate average speed for determining filter window size
	var avgSpeed float64
	if totalTime > 0 {
		avgSpeed = totalDistance / totalTime
	}
	if len(allElevations) > 0 {
		elevGain, elevLoss = elevfilter.FilterElevationGainLoss(allElevations, allDistances, avgSpeed)
	}

	data.ElevationGainM = elevGain
	data.ElevationLossM = elevLoss
	if minEle != math.MaxFloat64 {
		data.MinElevationM = minEle
	}
	if maxEle != -math.MaxFloat64 {
		data.MaxElevationM = maxEle
	}

	// Speed
	if totalTime > 0 {
		data.AvgSpeedMS = totalDistance / totalTime
	}
	data.MaxSpeedMS = maxSpeed

	// Heart rate
	if totalHRTime > 0 {
		data.AvgHeartRate = totalHRWeighted / totalHRTime
	}
	data.MaxHeartRate = maxHR

	data.TrackPoints = trackPoints
	data.HasGPS = len(trackPoints) >= 2
	data.IsIndoor = modifiers.IsIndoor

	if data.HasGPS {
		data.StartLat = trackPoints[0].Lat
		data.StartLng = trackPoints[0].Lng
		last := trackPoints[len(trackPoints)-1]
		data.EndLat = last.Lat
		data.EndLng = last.Lng
	}

	return data, nil
}

func mapTCXSport(sport string) sporttax.ResolveResult {
	t := strings.ToLower(strings.TrimSpace(sport))
	if t == "" {
		return sporttax.ResolveResult{Tuple: sporttax.Tuple{SportType: "unknown"}, Resolved: true}
	}

	result, err := sporttax.ResolveSport(sporttax.ResolveInput{Source: sporttax.SourceTCXFile, RawSport: t})
	if err != nil || !result.Resolved {
		return sporttax.ResolveResult{Tuple: sporttax.Tuple{SportType: "unknown"}, Resolved: true}
	}
	return result
}

// parseTCXCreator extracts source app and device from TCX Creator element.
func parseTCXCreator(creator tcxCreator) (source, device string, du *model.DeviceUpsert) {
	name := strings.TrimSpace(creator.Name)
	if name == "" {
		return "", "", nil
	}

	nl := strings.ToLower(name)
	switch {
	case strings.Contains(nl, "strava"):
		source = "Strava"
	case strings.HasPrefix(nl, "garmin"):
		source = "Garmin"
		device = name
	case strings.Contains(nl, "wahoo"):
		source = "Wahoo"
		device = name
	case strings.Contains(nl, "hammerhead"):
		source = "Hammerhead"
		device = name
	case strings.Contains(nl, "suunto"):
		source = "Suunto"
		device = name
	case strings.Contains(nl, "polar"):
		source = "Polar"
		device = name
	case strings.Contains(nl, "coros"):
		source = "Coros"
		device = name
	case strings.Contains(nl, "zwift"):
		source = "Zwift"
	case strings.Contains(nl, "trainingpeaks"):
		source = "TrainingPeaks"
	default:
		source = name
	}

	if device != "" {
		du = &model.DeviceUpsert{
			Type:         "recorder",
			Manufacturer: source,
			ProductName:  device,
		}
	}

	return source, device, du
}
