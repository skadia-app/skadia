package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// --- GPX Export ---

type gpxRoot struct {
	XMLName     xml.Name `xml:"gpx"`
	Version     string   `xml:"version,attr"`
	Creator     string   `xml:"creator,attr"`
	Xmlns       string   `xml:"xmlns,attr"`
	XmlnsGpxTpx string   `xml:"xmlns:gpxtpx,attr"`
	Metadata    gpxMeta  `xml:"metadata"`
	Trk         gpxTrack `xml:"trk"`
}
type gpxMeta struct {
	Time string `xml:"time"`
}
type gpxTrack struct {
	Name string `xml:"name"`
	Seg  gpxSeg `xml:"trkseg"`
}
type gpxSeg struct {
	Points []gpxPoint `xml:"trkpt"`
}
type gpxPoint struct {
	Lat  string  `xml:"lat,attr"`
	Lon  string  `xml:"lon,attr"`
	Ele  *string `xml:"ele,omitempty"`
	Time string  `xml:"time"`
	Ext  *gpxExt `xml:"extensions,omitempty"`
}
type gpxExt struct {
	TrackPointExt *gpxTpExt `xml:"gpxtpx:TrackPointExtension,omitempty"`
}
type gpxTpExt struct {
	HR       *int16       `xml:"gpxtpx:hr,omitempty"`
	Cad      *int16       `xml:"gpxtpx:cad,omitempty"`
	Atemp    *int16       `xml:"gpxtpx:atemp,omitempty"`
	PowerExt *gpxPowerExt `xml:"gpxtpx:Extensions,omitempty"`
}
type gpxPowerExt struct {
	Power *int16 `xml:"power,omitempty"`
}

// encodeActivityGPX writes the shared payload; callers handle the XML declaration.
func encodeActivityGPX(w io.Writer, activity *model.Activity, streams []model.StreamPoint) error {
	name := "Activity"
	if activity.Title != nil && *activity.Title != "" {
		name = *activity.Title
	}

	gpx := gpxRoot{
		Version:     "1.1",
		Creator:     "Skadia",
		Xmlns:       "http://www.topografix.com/GPX/1/1",
		XmlnsGpxTpx: "http://www.garmin.com/xmlschemas/TrackPointExtension/v1",
		Metadata:    gpxMeta{Time: activity.StartedAt.Format(time.RFC3339)},
		Trk: gpxTrack{
			Name: name,
		},
	}

	var points []gpxPoint
	for i := range streams {
		s := &streams[i]
		if s.Lat == nil || s.Lng == nil {
			continue
		}
		pt := gpxPoint{
			Lat:  strconv.FormatFloat(*s.Lat, 'f', 7, 64),
			Lon:  strconv.FormatFloat(*s.Lng, 'f', 7, 64),
			Time: s.Time.Format(time.RFC3339),
		}
		if s.AltitudeM != nil {
			ele := strconv.FormatFloat(*s.AltitudeM, 'f', 1, 64)
			pt.Ele = &ele
		}
		if s.HeartRate != nil || s.Cadence != nil || s.TemperatureC != nil || s.PowerW != nil {
			tpExt := &gpxTpExt{
				HR:    s.HeartRate,
				Cad:   s.Cadence,
				Atemp: s.TemperatureC,
			}
			if s.PowerW != nil {
				tpExt.PowerExt = &gpxPowerExt{Power: s.PowerW}
			}
			pt.Ext = &gpxExt{TrackPointExt: tpExt}
		}
		points = append(points, pt)
	}
	gpx.Trk.Seg.Points = points

	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	return enc.Encode(gpx)
}

// GPX carries no per-point distance or speed; the effective layer changes it
// only through the window for derived activities.
func exportGPX(w http.ResponseWriter, activity *model.Activity, streams []model.StreamPoint) {
	filename := fmt.Sprintf("activity-%s.gpx", activity.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/gpx+xml")
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))

	writeResponseBody(w, []byte(`<?xml version="1.0" encoding="UTF-8"?>`))
	if err := encodeActivityGPX(w, activity, streams); err != nil {
		slog.Debug("gpx export: response write failed", "error", err)
	}
}

// --- TCX Export ---

type tcxDatabase struct {
	XMLName    xml.Name      `xml:"TrainingCenterDatabase"`
	Xmlns      string        `xml:"xmlns,attr"`
	XmlnsAE2   string        `xml:"xmlns:ae2,attr"`
	Activities tcxActivities `xml:"Activities"`
}
type tcxActivities struct {
	Activity tcxActivity `xml:"Activity"`
}
type tcxActivity struct {
	Sport string `xml:"Sport,attr"`
	Id    string `xml:"Id"`
	Lap   tcxLap `xml:"Lap"`
}
type tcxLap struct {
	StartTime        string     `xml:"StartTime,attr"`
	TotalTimeSeconds float64    `xml:"TotalTimeSeconds,omitempty"`
	DistanceMeters   float64    `xml:"DistanceMeters,omitempty"`
	Track            tcxTrack   `xml:"Track"`
	Extensions       *tcxLapExt `xml:"Extensions,omitempty"`
}
type tcxLapExt struct {
	LX *tcxLX `xml:"ae2:LX,omitempty"`
}
type tcxLX struct {
	AvgWatts *int `xml:"ae2:AvgWatts,omitempty"`
}
type tcxTrack struct {
	Points []tcxTrackpoint `xml:"Trackpoint"`
}
type tcxTrackpoint struct {
	Time           string          `xml:"Time"`
	Position       *tcxPosition    `xml:"Position,omitempty"`
	AltitudeMeters *float64        `xml:"AltitudeMeters,omitempty"`
	DistanceMeters *float64        `xml:"DistanceMeters,omitempty"`
	HeartRateBpm   *tcxHeartRate   `xml:"HeartRateBpm,omitempty"`
	Cadence        *int16          `xml:"Cadence,omitempty"`
	Extensions     *tcxTpExtension `xml:"Extensions,omitempty"`
}
type tcxPosition struct {
	LatitudeDegrees  float64 `xml:"LatitudeDegrees"`
	LongitudeDegrees float64 `xml:"LongitudeDegrees"`
}
type tcxHeartRate struct {
	Value int16 `xml:"Value"`
}
type tcxTpExtension struct {
	TPX *tcxTPX `xml:"ae2:TPX,omitempty"`
}
type tcxTPX struct {
	Watts *int16   `xml:"ae2:Watts,omitempty"`
	Speed *float64 `xml:"ae2:Speed,omitempty"`
}

func tcxSportFromActivity(activity *model.Activity) string {
	switch activity.SportType {
	case "cycling":
		return "Biking"
	case "running":
		return "Running"
	default:
		return "Other"
	}
}

func exportTCX(w http.ResponseWriter, activity *model.Activity, streams []model.StreamPoint) {
	var points []tcxTrackpoint
	for _, s := range streams {
		tp := tcxTrackpoint{
			Time: s.Time.Format(time.RFC3339),
		}
		if s.Lat != nil && s.Lng != nil {
			tp.Position = &tcxPosition{LatitudeDegrees: *s.Lat, LongitudeDegrees: *s.Lng}
		}
		if s.AltitudeM != nil {
			tp.AltitudeMeters = s.AltitudeM
		}
		if s.DistanceM != nil {
			tp.DistanceMeters = s.DistanceM
		}
		if s.HeartRate != nil {
			tp.HeartRateBpm = &tcxHeartRate{Value: *s.HeartRate}
		}
		if s.Cadence != nil {
			tp.Cadence = s.Cadence
		}
		if s.PowerW != nil || s.SpeedMS != nil {
			tpx := &tcxTPX{}
			if s.PowerW != nil {
				tpx.Watts = s.PowerW
			}
			if s.SpeedMS != nil {
				tpx.Speed = s.SpeedMS
			}
			tp.Extensions = &tcxTpExtension{TPX: tpx}
		}
		points = append(points, tp)
	}

	lap := tcxLap{
		StartTime: activity.StartedAt.Format(time.RFC3339),
		Track:     tcxTrack{Points: points},
	}
	if activity.ElapsedTimeS != nil {
		lap.TotalTimeSeconds = float64(*activity.ElapsedTimeS)
	}
	if activity.DistanceM != nil {
		lap.DistanceMeters = *activity.DistanceM
	}
	if activity.AvgPowerW != nil {
		avgPwr := int(*activity.AvgPowerW)
		lap.Extensions = &tcxLapExt{LX: &tcxLX{AvgWatts: &avgPwr}}
	}

	db := tcxDatabase{
		Xmlns:    "http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2",
		XmlnsAE2: "http://www.garmin.com/xmlschemas/ActivityExtension/v2",
		Activities: tcxActivities{
			Activity: tcxActivity{
				Sport: tcxSportFromActivity(activity),
				Id:    activity.StartedAt.Format(time.RFC3339),
				Lap:   lap,
			},
		},
	}

	filename := fmt.Sprintf("activity-%s.tcx", activity.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/vnd.garmin.tcx+xml")
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))
	writeResponseBody(w, []byte(`<?xml version="1.0" encoding="UTF-8"?>`))
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(db); err != nil {
		slog.Debug("tcx export: response write failed", "error", err)
	}
}

// --- FIT Export ---

func degToSemicircles(deg float64) int32 {
	return int32(deg * (math.Pow(2, 31) / 180.0))
}

// buildFITFileId builds a FileId message for the given activity.
func buildFITFileId(act *model.Activity) proto.Message {
	fileId := mesgdef.NewFileId(nil)
	fileId.Type = typedef.FileActivity
	fileId.Manufacturer = typedef.ManufacturerDevelopment
	fileId.TimeCreated = act.StartedAt
	return fileId.ToMesg(nil)
}

// buildFITRecord builds a Record message from a StreamPoint.
func buildFITRecord(s model.StreamPoint) proto.Message {
	rec := mesgdef.NewRecord(nil)
	rec.Timestamp = s.Time
	if s.Lat != nil && s.Lng != nil {
		rec.PositionLat = degToSemicircles(*s.Lat)
		rec.PositionLong = degToSemicircles(*s.Lng)
	}
	if s.AltitudeM != nil {
		rec.EnhancedAltitude = uint32((*s.AltitudeM + 500) * 5)
		rec.Altitude = uint16((*s.AltitudeM + 500) * 5)
	}
	if s.HeartRate != nil {
		rec.HeartRate = uint8(*s.HeartRate)
	}
	if s.PowerW != nil {
		rec.Power = uint16(*s.PowerW)
	}
	if s.Cadence != nil {
		rec.Cadence = uint8(*s.Cadence)
	}
	if s.SpeedMS != nil {
		rec.EnhancedSpeed = uint32(*s.SpeedMS * 1000)
		rec.Speed = uint16(*s.SpeedMS * 1000)
	}
	if s.DistanceM != nil {
		rec.Distance = uint32(*s.DistanceM * 100)
	}
	if s.TemperatureC != nil {
		rec.Temperature = int8(*s.TemperatureC)
	}
	return rec.ToMesg(nil)
}

// buildFITSession builds a Session message from an activity's metadata.
func buildFITSession(act *model.Activity) proto.Message {
	sess := mesgdef.NewSession(nil)
	sess.StartTime = act.StartedAt
	if act.ElapsedTimeS != nil {
		sess.TotalElapsedTime = uint32(*act.ElapsedTimeS * 1000)
		sess.TotalTimerTime = uint32(*act.ElapsedTimeS * 1000)
		if act.MovingTimeS != nil {
			sess.TotalTimerTime = uint32(*act.MovingTimeS * 1000)
		}
	}
	if act.DistanceM != nil {
		sess.TotalDistance = uint32(*act.DistanceM * 100)
	}
	if act.ElevationGainM != nil {
		sess.TotalAscent = uint16(*act.ElevationGainM)
	}
	if act.AvgHeartRate != nil {
		sess.AvgHeartRate = uint8(*act.AvgHeartRate)
	}
	if act.MaxHeartRate != nil {
		sess.MaxHeartRate = uint8(*act.MaxHeartRate)
	}
	if act.AvgPowerW != nil {
		sess.AvgPower = uint16(*act.AvgPowerW)
	}
	if act.MaxPowerW != nil {
		sess.MaxPower = uint16(*act.MaxPowerW)
	}
	if act.NormalizedPowerW != nil {
		sess.NormalizedPower = uint16(*act.NormalizedPowerW)
	}
	if act.AvgCadence != nil {
		sess.AvgCadence = uint8(*act.AvgCadence)
	}
	if act.AvgSpeedMS != nil {
		sess.AvgSpeed = uint16(*act.AvgSpeedMS * 1000)
		sess.EnhancedAvgSpeed = uint32(*act.AvgSpeedMS * 1000)
	}
	switch act.SportType {
	case "cycling":
		sess.Sport = typedef.SportCycling
	case "running":
		sess.Sport = typedef.SportRunning
	case "hiking":
		sess.Sport = typedef.SportHiking
	case "swimming":
		sess.Sport = typedef.SportSwimming
	case "skiing":
		sess.Sport = typedef.SportAlpineSkiing
	default:
		sess.Sport = typedef.SportGeneric
	}
	return sess.ToMesg(nil)
}

// buildFITActivity builds the Activity wrapper message.
func buildFITActivity(act *model.Activity, numSessions int) proto.Message {
	a := mesgdef.NewActivity(nil)
	a.Timestamp = act.StartedAt
	a.NumSessions = uint16(numSessions)
	a.Type = typedef.ActivityManual
	return a.ToMesg(nil)
}

func exportFIT(w http.ResponseWriter, activity *model.Activity, streams []model.StreamPoint) {
	filename := fmt.Sprintf("activity-%s.fit", activity.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))

	var messages []proto.Message
	messages = append(messages, buildFITFileId(activity))
	for _, s := range streams {
		messages = append(messages, buildFITRecord(s))
	}
	messages = append(messages, buildFITSession(activity))
	messages = append(messages, buildFITActivity(activity, 1))

	fit := &proto.FIT{Messages: messages}
	enc := encoder.New(w)
	if err := enc.Encode(fit); err != nil {
		slog.Warn("FIT export encode failed", "activity_id", activity.ID, "error", err)
	}
}

// exportMultisportZip packages the original files of all child activities into a single ZIP.
func exportMultisportZip(h *Handler, w http.ResponseWriter, r *http.Request, parent *model.Activity) {
	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "original files not available", r.URL.Path)
		return
	}
	children, err := h.DB.GetChildActivities(r.Context(), parent.ID)
	if err != nil || len(children) == 0 {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no child activities found", r.URL.Path)
		return
	}

	// Limit in-memory ZIP to 500 MB to prevent OOM on large multisport sessions.
	const maxZipSize = 500 << 20
	var buf bytes.Buffer
	buf.Grow(1 << 20) // pre-allocate 1 MB to reduce early reallocations
	zw := zip.NewWriter(&buf)

	for i, child := range children {
		if child.FileHash == nil || strings.HasSuffix(*child.FileHash, "-missing") {
			continue
		}
		ext := "fit"
		if child.OriginalFileFormat != nil && *child.OriginalFileFormat != "" {
			ext = *child.OriginalFileFormat
		} else if child.OriginalFilename != nil {
			parts := strings.Split(*child.OriginalFilename, ".")
			if len(parts) > 1 {
				ext = strings.ToLower(parts[len(parts)-1])
			}
		}

		// ShadowFS path (preferred): read via file_id when available.
		var data []byte
		if h.ShadowFS != nil && child.FileID != nil && *child.FileID != "" {
			rc, getErr := h.ShadowFS.Get(r.Context(), child.UserID, *child.FileID)
			if getErr == nil {
				var readErr error
				data, readErr = io.ReadAll(rc)
				rc.Close()
				if readErr != nil {
					slog.Warn("multisport zip: ShadowFS read failed, falling back to S3",
						"child_id", child.ID, "file_id", *child.FileID, "error", readErr)
					data = nil
				}
			} else {
				slog.Warn("multisport zip: ShadowFS.Get failed, falling back to S3",
					"child_id", child.ID, "file_id", *child.FileID, "error", getErr)
			}
		}
		if data == nil {
			continue
		}
		entryName := fmt.Sprintf("%02d_%s_%s.%s", i+1, child.StartedAt.Format("2006-01-02"), child.SportType, ext)
		fw, err := zw.Create(entryName)
		if err != nil {
			slog.Error("multisport zip: create entry failed", "name", entryName, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create zip entry", r.URL.Path)
			return
		}
		if _, err := fw.Write(data); err != nil {
			slog.Error("multisport zip: write entry failed", "name", entryName, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to write zip entry", r.URL.Path)
			return
		}
		if buf.Len() > maxZipSize {
			slog.Warn("multisport zip: size limit exceeded, truncating",
				"parent_id", parent.ID, "limit_bytes", maxZipSize, "buf_bytes", buf.Len())
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Too Large", "multisport ZIP exceeds 500 MB limit", r.URL.Path)
			return
		}
	}

	if err := zw.Close(); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to finalize zip", r.URL.Path)
		return
	}

	filename := fmt.Sprintf("multisport-%s.zip", parent.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))
	writeResponseBody(w, buf.Bytes())
}

// exportMultiSessionFIT writes a multi-session FIT file for a multisport parent activity.
// Each child activity contributes its own block of records followed by a session message,
// producing a valid multi-sport FIT file that consumer fitness tools can parse.
func exportMultiSessionFIT(
	ctx context.Context, w http.ResponseWriter, parent *model.Activity,
	children []model.Activity, db *database.DB,
) {
	var messages []proto.Message
	messages = append(messages, buildFITFileId(parent))

	actualSessions := 0
	for _, child := range children {
		streams, _, err := db.GetEffectiveStreamPoints(ctx, child.ID)
		if err != nil {
			slog.Warn("multi-session FIT: child streams not found", "child_id", child.ID, "error", err)
			continue
		}
		for _, s := range streams {
			messages = append(messages, buildFITRecord(s))
		}
		c := child // avoid loop variable capture
		messages = append(messages, buildFITSession(&c))
		actualSessions++
	}

	if actualSessions == 0 {
		// No child streams available — emit a single session from the parent metadata
		actualSessions = 1
		messages = append(messages, buildFITSession(parent))
	}

	messages = append(messages, buildFITActivity(parent, actualSessions))

	buf := new(bytes.Buffer)
	enc := encoder.New(buf)
	if err := enc.Encode(&proto.FIT{Messages: messages}); err != nil {
		slog.Error("multi-session FIT encode failed", "parent_id", parent.ID, "error", err)
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}

	filename := fmt.Sprintf("%s_multisport.fit", parent.StartedAt.Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))
	writeResponseBody(w, buf.Bytes())
}

// writeResponseBody writes a fully buffered body. A failure here means the
// client went away after the headers were sent, so it is only logged.
func writeResponseBody(w http.ResponseWriter, body []byte) {
	if _, err := w.Write(body); err != nil {
		slog.Debug("response write failed", "error", err)
	}
}
