package gpximport

import (
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
	"github.com/skadia-app/skadia/services/api/internal/model"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
)

// GPX XML structures

type gpxFile struct {
	XMLName  xml.Name   `xml:"gpx"`
	Creator  string     `xml:"creator,attr"`
	Metadata gpxMeta    `xml:"metadata"`
	Tracks   []gpxTrack `xml:"trk"`
}

type gpxMeta struct {
	Name string `xml:"name"`
	Time string `xml:"time"`
}

type gpxTrack struct {
	Name     string       `xml:"name"`
	Type     string       `xml:"type"`
	Segments []gpxSegment `xml:"trkseg"`
}

type gpxSegment struct {
	Points []gpxPoint `xml:"trkpt"`
}

type gpxPoint struct {
	Lat        float64       `xml:"lat,attr"`
	Lon        float64       `xml:"lon,attr"`
	Elevation  *float64      `xml:"ele"`
	Time       string        `xml:"time"`
	Extensions gpxExtensions `xml:"extensions"`
}

type gpxExtensions struct {
	TPExt gpxTPExtension `xml:"TrackPointExtension"`
}

type gpxTPExtension struct {
	HR   *int16   `xml:"hr"`
	Cad  *int16   `xml:"cad"`
	Temp *float64 `xml:"atemp"`
}

func ParseGPX(r io.Reader, filename string) (*model.ActivityData, error) {
	var gpx gpxFile
	if err := xml.NewDecoder(r).Decode(&gpx); err != nil {
		return nil, fmt.Errorf("decode GPX: %w", err)
	}

	if len(gpx.Tracks) == 0 {
		return nil, fmt.Errorf("no tracks found in GPX file")
	}

	trk := gpx.Tracks[0]

	// L35: Max 10M trackpoints to prevent OOM from malformed/malicious files.
	const maxTrackpoints = 10_000_000

	// Collect all points across segments
	var allPoints []gpxPoint
	for _, seg := range trk.Segments {
		allPoints = append(allPoints, seg.Points...)
		if len(allPoints) > maxTrackpoints {
			return nil, fmt.Errorf("GPX file exceeds %d trackpoint limit", maxTrackpoints)
		}
	}

	if len(allPoints) == 0 {
		return nil, fmt.Errorf("no trackpoints found in GPX file")
	}

	resolved := mapGPXType(trk.Type)
	source, sourceDevice, recordingDevice := parseGPXCreator(gpx.Creator)

	// If the GPX has no type but the creator identifies it as an e-bike app,
	// default to e_biking so the normalisation below picks it up correctly.
	if resolved.Tuple.SportType == "unknown" && source == "Bosch eBike App" {
		resolved = sporttax.ResolveResult{Tuple: sporttax.Tuple{SportType: "e_biking"}, Resolved: true}
	}

	tuple, patch, err := sporttax.NormalizeSportTuple(resolved.Tuple.SportType, resolved.Tuple.SubType)
	if err != nil {
		return nil, err
	}
	modifiers := sporttax.ApplyModifierPatch(sporttax.ModifierValues{}, patch)
	modifiers = sporttax.ApplyModifierPatch(modifiers, resolved.Patch)
	sport, subType := tuple.SportType, tuple.SubType

	// Prefer the track name; fall back to the metadata name (used e.g. by Bosch eBike).
	activityTitle := strings.TrimSpace(trk.Name)
	if activityTitle == "" {
		activityTitle = strings.TrimSpace(gpx.Metadata.Name)
	}

	data := &model.ActivityData{
		FileFormat:      "gpx",
		OriginalName:    filename,
		Title:           activityTitle,
		Source:          source,
		SourceDevice:    sourceDevice,
		SportType:       sport,
		SubType:         subType,
		IsElectric:      modifiers.IsElectric,
		IsVirtual:       modifiers.IsVirtual,
		RecordingDevice: recordingDevice,
	}

	// 1. Parse raw track points into StreamPoints before consolidation so
	// duplicate same-second records are merged prior to summary statistics.
	rawStreams := make([]model.StreamPoint, 0, len(allPoints))
	for _, pt := range allPoints {
		t, err := time.Parse(time.RFC3339Nano, pt.Time)
		if err != nil {
			continue
		}

		sp := model.StreamPoint{
			Time: t,
		}

		if activityutil.IsValidGPSCoord(pt.Lat, pt.Lon) {
			lat := pt.Lat
			lng := pt.Lon
			sp.Lat = &lat
			sp.Lng = &lng
		}

		if pt.Elevation != nil {
			alt := *pt.Elevation
			sp.AltitudeM = &alt
		}

		if pt.Extensions.TPExt.HR != nil {
			hr := *pt.Extensions.TPExt.HR
			sp.HeartRate = &hr
		}
		if pt.Extensions.TPExt.Cad != nil {
			cad := *pt.Extensions.TPExt.Cad
			sp.Cadence = &cad
		}
		if pt.Extensions.TPExt.Temp != nil {
			temp := int16(*pt.Extensions.TPExt.Temp)
			sp.TemperatureC = &temp
		}

		rawStreams = append(rawStreams, sp)
	}

	streams := activityutil.ConsolidateParsedStreams(rawStreams, activityutil.ConflictLastNonNil).Points

	// 2. Compute track, distance, speed, elevation, and HR stats on consolidated streams.
	var trackPoints []model.TrackPoint
	var totalDistance float64
	var elevGain, elevLoss float64
	var maxEle, minEle float64
	var maxSpeed float64
	var totalHR float64
	var hrCount int
	var hasPrevGPS bool
	var prevLat, prevLon float64
	var prevGPSTime time.Time
	var allElevations []float64 // Collect elevations for filtering
	var allDistances []float64  // Collect cumulative distances for elevation filtering
	minEle = math.MaxFloat64
	maxEle = -math.MaxFloat64

	for i := range streams {
		sp := &streams[i]

		if sp.Lat != nil && sp.Lng != nil {
			trackPoints = append(trackPoints, model.TrackPoint{Lat: *sp.Lat, Lng: *sp.Lng})

			// Distance & speed calculation (haversine) strictly between consecutive valid GPS fixes
			if hasPrevGPS {
				d := activityutil.HaversineMeters(prevLat, prevLon, *sp.Lat, *sp.Lng)
				totalDistance += d

				dist := totalDistance
				sp.DistanceM = &dist

				// Speed — don't derive across gaps > 5min (pauses or session boundaries)
				dt := sp.Time.Sub(prevGPSTime).Seconds()
				if dt > 0 && dt <= 300 {
					spd := d / dt
					sp.SpeedMS = &spd
					if spd > maxSpeed {
						maxSpeed = spd
					}
				}
			}
			prevLat = *sp.Lat
			prevLon = *sp.Lng
			prevGPSTime = sp.Time
			hasPrevGPS = true
		}

		if sp.AltitudeM != nil {
			alt := *sp.AltitudeM
			// Only collect elevation+distance for filter when GPS is present
			if sp.Lat != nil {
				allElevations = append(allElevations, alt)
				allDistances = append(allDistances, totalDistance)
			}
			// min/max independent of GPS
			if alt < minEle {
				minEle = alt
			}
			if alt > maxEle {
				maxEle = alt
			}
		}

		if sp.HeartRate != nil {
			totalHR += float64(*sp.HeartRate)
			hrCount++
		}
	}

	// Parse start/end times
	firstTime, _ := time.Parse(time.RFC3339Nano, allPoints[0].Time)
	lastTime, _ := time.Parse(time.RFC3339Nano, allPoints[len(allPoints)-1].Time)
	if len(streams) > 0 {
		firstTime = streams[0].Time
		lastTime = streams[len(streams)-1].Time
	}

	data.StartedAt = firstTime
	data.EndedAt = lastTime
	elapsed := max(int(lastTime.Sub(firstTime).Seconds()), 0)
	data.ElapsedTimeS = elapsed

	// For merged GPX files with multi-hour gaps (or backward clock jumps), align
	// ElapsedTimeS with recording time.
	if len(streams) >= 2 {
		recordingTime := activityutil.CalcRecordingTime(streams)
		if recordingTime > 0 && (data.ElapsedTimeS == 0 || recordingTime < data.ElapsedTimeS) {
			data.ElapsedTimeS = recordingTime
		}
	}

	// Moving time from the positions (standstill noise excluded); a track
	// without positions falls back to the (recording-time capped) elapsed
	// time. Callers that replace the sport afterwards recompute it with
	// activityutil.StreamMovingTime.
	data.MovingTimeS = activityutil.StreamMovingTime(streams, sport, subType, data.ElapsedTimeS)

	data.DistanceM = totalDistance
	data.TotalsOrigins = model.TotalsOrigins{
		Distance:   model.OriginParserDerived,
		Elevation:  model.OriginParserDerived,
		MovingTime: model.OriginParserDerived,
	}

	// Apply Savitzky-Golay filter to reduce elevation noise (GPS ±5-15m)
	// Calculate average speed for determining filter window size
	var avgSpeed float64
	if data.ElapsedTimeS > 0 {
		avgSpeed = totalDistance / float64(data.ElapsedTimeS)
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

	if data.ElapsedTimeS > 0 {
		data.AvgSpeedMS = totalDistance / float64(data.ElapsedTimeS)
	}
	data.MaxSpeedMS = maxSpeed

	if hrCount > 0 {
		data.AvgHeartRate = totalHR / float64(hrCount)
	}

	data.Streams = streams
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

func mapGPXType(gpxType string) sporttax.ResolveResult {
	t := strings.ToLower(strings.TrimSpace(gpxType))
	if t == "" {
		return sporttax.ResolveResult{Tuple: sporttax.Tuple{SportType: "unknown"}, Resolved: true}
	}

	result, err := sporttax.ResolveSport(sporttax.ResolveInput{Source: sporttax.SourceGPXFile, RawSport: t})
	if err != nil || !result.Resolved {
		return sporttax.ResolveResult{Tuple: sporttax.Tuple{SportType: "unknown"}, Resolved: true}
	}
	return result
}

// parseGPXCreator extracts source app and device from the GPX creator attribute.
func parseGPXCreator(creator string) (source, device string, du *model.DeviceUpsert) {
	c := strings.TrimSpace(creator)
	cl := strings.ToLower(c)

	switch {
	case strings.Contains(cl, "stravagpx") || strings.Contains(cl, "strava"):
		source = "Strava"
	case strings.Contains(cl, "komoot"):
		source = "Komoot"
	case strings.Contains(cl, "osmtracker"):
		source = "OSMTracker"
	case strings.HasPrefix(cl, "garmin"):
		source = "Garmin"
		// Creator is often the device name: "Garmin Instinct 2X"
		device = c
	case strings.Contains(cl, "wahoo"):
		source = "Wahoo"
		device = c
	case strings.Contains(cl, "hammerhead"):
		source = "Hammerhead"
		device = c
	case strings.Contains(cl, "suunto"):
		source = "Suunto"
		device = c
	case strings.Contains(cl, "polar"):
		source = "Polar"
		device = c
	case strings.Contains(cl, "coros"):
		source = "Coros"
		device = c
	case strings.Contains(cl, "bryton"):
		source = "Bryton"
		device = c
	case strings.Contains(cl, "bosch-ebike.com") || strings.Contains(cl, "bosch ebike"):
		source = "Bosch eBike App"
	case strings.Contains(cl, "zwift"):
		source = "Zwift"
	case strings.Contains(cl, "endomondo"):
		source = "Endomondo"
	case strings.Contains(cl, "runtastic"):
		source = "Runtastic"
	case strings.Contains(cl, "runalyze"):
		source = "Runalyze"
	case strings.Contains(cl, "trainingpeaks"):
		source = "TrainingPeaks"
	case c != "":
		source = c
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
