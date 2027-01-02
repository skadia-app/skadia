package tcximport

import (
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
)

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
		MoreRecordings:  len(tcx.Activities.Activity) > 1,
	}

	data.StartedAt, _ = time.Parse(time.RFC3339, act.ID)
	recording, err := collectTCXLaps(data, act.Laps)
	if err != nil {
		return nil, err
	}
	if err := completeTCXStreams(data, recording.streams, recording.maxSpeed, recording.averageSpeed()); err != nil {
		return nil, err
	}
	recording.applySummary(data)
	data.IsIndoor = modifiers.IsIndoor
	return data, nil
}

func (r tcxRecording) averageSpeed() float64 {
	if r.totalTime > 0 {
		return r.totalDistance / r.totalTime
	}
	return 0
}

func (r tcxRecording) applySummary(data *model.ActivityData) {
	window, events := activitytime.CombineRoundedLaps(r.windows)
	if !window.Start.IsZero() {
		window.Apply(data)
		if len(r.windows) > 1 {
			data.Events = events
		}
	} else {
		data.ElapsedTimeS = int(math.Round(r.totalTime))
	}
	if data.TimerTimeS != nil {
		data.DeviceMovingTimeS = *data.TimerTimeS
	}
	activityutil.RecomputeMovingTimeForSport(data, data.SportType, data.SubType)

	// Distance / Elevation
	data.DistanceM = r.totalDistance
	data.TotalsOrigins.Distance = model.OriginParserDerived
	data.TotalsOrigins.Elevation = model.OriginParserDerived

	data.AvgSpeedMS = r.averageSpeed()
	if r.totalHRTime > 0 {
		data.AvgHeartRate = r.totalHRWeighted / r.totalHRTime
	}
	data.MaxHeartRate = r.maxHR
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
