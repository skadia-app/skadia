package importer

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The same synthetic ride in three formats. A missing sensor and a zero
// reading must remain distinguishable on the wire.
type rideFile struct {
	samples                           []int
	end, delay                        int
	hr, cadence                       *uint8
	power, omitAltitude, laps, indoor bool
	zones                             *mesgdef.TimeInZone
}

func offsets(first, last, step int) []int {
	var out []int
	for i := first; i <= last; i += step {
		out = append(out, i)
	}
	return out
}

func rideAt(second int) time.Time { return ivStart.Add(time.Duration(second) * time.Second) }
func rideLat(second int) float64  { return 11 + float64(second)*0.00005 }

const rideLng = 250540000.0 / 2147483648 * 180

func (r rideFile) fit(t *testing.T) (*model.ActivityData, string) {
	t.Helper()
	file := mesgdef.NewFileId(nil)
	file.Type, file.Manufacturer, file.TimeCreated = typedef.FileActivity, typedef.ManufacturerDevelopment, ivStart
	msg := []proto.Message{file.ToMesg(nil)}
	for _, s := range r.samples {
		p := mesgdef.NewRecord(nil)
		p.Timestamp = rideAt(s)
		if !r.indoor {
			p.PositionLat, p.PositionLong = int32(rideLat(s)/180*2147483648), int32(rideLng/180*2147483648)
		}
		p.Speed, p.Distance = 5500, uint32(s*550)
		if !r.omitAltitude {
			p.Altitude = 3000
		}
		if r.hr != nil {
			p.HeartRate = *r.hr
		}
		if r.cadence != nil {
			p.Cadence, p.FractionalCadence = *r.cadence, 0
		}
		if r.power {
			p.Power = 200
		}
		msg = append(msg, p.ToMesg(nil))
	}
	if r.laps {
		for i := range 2 {
			lap := mesgdef.NewLap(nil)
			lap.MessageIndex = typedef.MessageIndex(i)
			lap.StartTime, lap.Timestamp = rideAt(i*300), rideAt((i+1)*300+i*r.delay)
			lap.TotalElapsedTime, lap.TotalTimerTime = 300000, 300000
			msg = append(msg, lap.ToMesg(nil))
		}
	}
	if r.zones != nil {
		seg := mesgdef.NewSegmentLap(nil)
		seg.MessageIndex, seg.StartTime, seg.Timestamp = 0, ivStart, rideAt(300)
		msg = append(msg, seg.ToMesg(nil), r.zones.ToMesg(nil))
	}
	session := mesgdef.NewSession(nil)
	session.StartTime, session.Timestamp = ivStart, rideAt(r.end+r.delay)
	session.Sport = typedef.SportCycling
	session.TotalElapsedTime, session.TotalTimerTime = uint32(r.end*1000), uint32(r.end*1000)
	msg = append(msg, session.ToMesg(nil))
	var raw bytes.Buffer
	if err := encoder.New(&raw).Encode(&proto.FIT{Messages: msg}); err != nil {
		t.Fatal(err)
	}
	d, err := fitimport.ParseFIT(bytes.NewReader(raw.Bytes()), "ride.fit")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Streams) != len(r.samples) || (r.laps && len(d.Laps) != 2) {
		t.Fatal("unexpected FIT sample or lap count")
	}
	return d, raw.String()
}

func (r rideFile) tcx(t *testing.T) (*model.ActivityData, string) {
	t.Helper()
	var xml strings.Builder
	fmt.Fprintf(&xml, `<TrainingCenterDatabase><Activities><Activity Sport="Biking"><Id>%s</Id>`, ivStart.Format(time.RFC3339))
	i := 0
	for _, start := range []int{0, 300} {
		fmt.Fprintf(&xml, `<Lap StartTime="%s"><TotalTimeSeconds>300</TotalTimeSeconds><DistanceMeters>1650</DistanceMeters><Track>`, rideAt(start).Format(time.RFC3339))
		for ; i < len(r.samples) && r.samples[i] <= start+300; i++ {
			s := r.samples[i]
			fmt.Fprintf(&xml, `<Trackpoint><Time>%s</Time><Position><LatitudeDegrees>%.7f</LatitudeDegrees><LongitudeDegrees>%.7f</LongitudeDegrees></Position><AltitudeMeters>100</AltitudeMeters><DistanceMeters>%.1f</DistanceMeters>`, rideAt(s).Format(time.RFC3339), rideLat(s), rideLng, float64(s)*5.5)
			if r.hr != nil {
				fmt.Fprintf(&xml, `<HeartRateBpm><Value>%d</Value></HeartRateBpm>`, *r.hr)
			}
			if r.cadence != nil {
				fmt.Fprintf(&xml, `<Cadence>%d</Cadence>`, *r.cadence)
			}
			xml.WriteString(`<Extensions><TPX><Speed>5.5</Speed></TPX></Extensions></Trackpoint>`)
		}
		xml.WriteString("</Track></Lap>")
	}
	xml.WriteString("</Activity></Activities></TrainingCenterDatabase>")
	d, err := tcximport.ParseTCX(strings.NewReader(xml.String()), "ride.tcx")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Streams) != len(r.samples) || len(d.Laps) != 2 {
		t.Fatal("unexpected TCX sample or lap count")
	}
	return d, xml.String()
}

func (r rideFile) gpx(t *testing.T) (*model.ActivityData, string) {
	t.Helper()
	var xml strings.Builder
	xml.WriteString(`<gpx creator="test"><trk><type>cycling</type><trkseg>`)
	for _, s := range r.samples {
		fmt.Fprintf(&xml, `<trkpt lat="%.7f" lon="%.7f"><ele>100</ele><time>%s</time>`, rideLat(s), rideLng, rideAt(s).Format(time.RFC3339))
		if r.hr != nil {
			fmt.Fprintf(&xml, `<extensions><TrackPointExtension><hr>%d</hr></TrackPointExtension></extensions>`, *r.hr)
		}
		xml.WriteString("</trkpt>")
	}
	xml.WriteString("</trkseg></trk></gpx>")
	d, err := gpximport.ParseGPX(strings.NewReader(xml.String()), "ride.gpx")
	if err != nil {
		t.Fatal(err)
	}
	return d, xml.String()
}

func TestImportRecordingFormats(t *testing.T) {
	ride := rideFile{samples: offsets(0, 600, 60), end: 600, laps: true}
	hr, zero, cycling := new(uint8(130)), new(uint8(0)), new(uint8(80))
	t.Run("gpx_to_fit_by_position", func(t *testing.T) {
		r := ride
		r.hr = zero
		old, a := r.gpx(t)
		r.hr = hr
		next, b := r.fit(t)
		if old.Streams[0].HeartRate == nil || *old.Streams[0].HeartRate != 0 {
			t.Fatal("expected GPX heart rate of zero")
		}
		e := finishEnv(t, "local", 0)
		id := e.finishRecording(old, a, ImportMetadata{}).ActivityID
		match, err := CheckTier1(e.ctx, e.db, e.user, []byte(b), next, 0, 0, 0)
		if err != nil || match == nil || match.Confidence != "gps_identity" {
			t.Fatalf("GPS match: %+v %v", match, err)
		}
		e.checkReplacement(id, next, a, b, ImportMetadata{ConflictStrategy: StrategyEnrichMissing}, true)
	})
	for _, tc := range []struct {
		name          string
		before, after *uint8
		delay         int
	}{
		{"zero_cadence", zero, nil, 0},
		{"same_cadence_late_save", cycling, cycling, 30},
	} {
		t.Run("fit_to_tcx/"+tc.name, func(t *testing.T) {
			r := ride
			r.end, r.delay, r.cadence, r.samples = 600+tc.delay, tc.delay, tc.before, offsets(0, 600, 30)
			old, a := r.fit(t)
			r.hr, r.cadence, r.samples = hr, tc.after, offsets(0, 600, 60)
			next, b := r.tcx(t)
			if *old.Streams[0].SpeedMS != *next.Streams[0].SpeedMS || *old.Streams[0].AltitudeM != *next.Streams[0].AltitudeM {
				t.Fatal("speed or altitude units differ")
			}
			importOverStored(t, old, next, a, b, true)
		})
	}
	t.Run("tcx_to_fit_late_save", func(t *testing.T) {
		r := ride
		r.hr = zero
		old, a := r.tcx(t)
		r.hr, r.end, r.delay = hr, 630, 30
		next, b := r.fit(t)
		if !next.Laps[1].EndTime.Equal(rideAt(630)) || !next.EndedAt.Equal(rideAt(630)) {
			t.Fatal("expected a delayed lap timestamp")
		}
		importRecordings(t, old, next, a, b, ImportMetadata{ConflictStrategy: StrategyEnrichMissing}, true)
	})
	t.Run("zero_sensors_and_altitude_source", func(t *testing.T) {
		r := ride
		old, a := r.fit(t)
		e := finishEnv(t, "local", 0)
		meta := ImportMetadata{ConflictStrategy: StrategyEnrichMissing, StravaActivityID: 45678}
		id := e.finishRecording(old, a, meta).ActivityID
		r.hr = zero
		withoutHR, tcx := r.tcx(t)
		e.checkReplacement(id, withoutHR, a, tcx, meta, false)
		r.hr, r.cadence = nil, zero
		withoutCadence, fit := r.fit(t)
		e.checkReplacement(id, withoutCadence, a, fit, meta, false)
		r.omitAltitude, r.hr, r.cadence = true, hr, nil
		next, b := r.fit(t)
		e.checkReplacement(id, next, a, b, meta, false)
		e.exec("UPDATE activities SET elevation_source=$2 WHERE id=$1", id, valuecheck.AltitudeSourceDEM)
		// The selected terrain model hides the origin of the stored
		// altitude. Equivalent recordings must not alternate on import.
		equivalent, other := ride.tcx(t)
		e.checkReplacement(id, equivalent, a, other, meta, false)
		next, b = r.fit(t)
		e.checkReplacement(id, next, a, b, meta, false)
	})
}

func TestImportSampleGaps(t *testing.T) {
	regular := offsets(0, 600, 30)
	hole := append(offsets(0, 240, 60), offsets(360, 600, 60)...)
	short := offsets(0, 100, 20)
	sparse := offsets(0, 3660, 61)
	ends := append(offsets(0, 60, 10), offsets(3600, 3660, 10)...)
	paused := append(offsets(0, 1200, 30), offsets(2400, 3600, 30)...)
	shifted := append(offsets(0, 1800, 30), offsets(3000, 3600, 30)...)
	// Omitting 1, 2 or 3 consecutive samples creates a gap over
	// one minute, leaving exactly 99, 98 or 97 of 100 covered.
	full := offsets(0, 3069, 31)
	gap := func(n int) []int {
		return append(full[:50:50], full[50+n:]...)
	}
	for _, tc := range []struct {
		name           string
		before, after  []int
		oldEnd, newEnd int
		want           bool
	}{
		{"missing_tail", regular, short, 600, 600, false},
		{"idle_tail", short, short, 600, 100, true},
		{"missing_middle", regular, hole, 600, 600, false},
		{"same_pause", hole, hole, 600, 600, true},
		{"edges_30s", regular, offsets(30, 570, 30), 600, 600, true},
		{"edges_60s", regular, offsets(60, 540, 60), 600, 600, true},
		{"edge_61s", regular, append([]int{61}, offsets(120, 600, 60)...), 600, 600, false},
		{"sparse", sparse, sparse, 3660, 3660, true},
		{"sparse_missing_middle", sparse, ends, 3660, 3660, false},
		{"shifted_pause", paused, shifted, 3600, 3600, false},
		{"no_recording", nil, regular, 700, 600, true},
		{"gap_just_below_limit", full, gap(1), 3069, 3069, true},
		{"gap_limit", full, gap(2), 3069, 3069, true},
		{"gap_above_limit", full, gap(3), 3069, 3069, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rideFile{samples: tc.before, end: tc.oldEnd, hr: new(uint8(130)), indoor: true}
			old, a := r.fit(t)
			r.end, r.samples, r.power = tc.newEnd, tc.after, true
			next, b := r.fit(t)
			importOverStored(t, old, next, a, b, tc.want)
		})
	}
}

func TestImportZoneTimes(t *testing.T) {
	zones := func(parent typedef.MesgNum, power bool, seconds uint32) *mesgdef.TimeInZone {
		z := mesgdef.NewTimeInZone(nil)
		z.ReferenceMesg, z.ReferenceIndex = parent, 0
		values := []uint32{seconds * 1000, seconds * 1000}
		if power {
			z.TimeInPowerZone = values
		} else {
			z.TimeInHrZone = values
		}
		return z
	}
	hr := zones(typedef.MesgNumSession, false, 20)
	empty := zones(typedef.MesgNumSession, false, 0)
	lap := zones(typedef.MesgNumLap, false, 20)
	segment := zones(typedef.MesgNumSegmentLap, false, 20)
	for _, tc := range []struct {
		name          string
		before, after *mesgdef.TimeInZone
		want          bool
	}{
		{"stored_zeros", empty, lap, true},
		{"incoming_zeros", hr, empty, false},
		{"power_to_hr", zones(typedef.MesgNumSession, true, 20), hr, false},
		{"session_to_lap", hr, lap, false},
		{"lap_to_segment", lap, segment, false},
		{"segment_to_session", segment, hr, false},
		{"segment_kept", segment, segment, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rideFile{samples: offsets(0, 600, 60), end: 600, laps: true, zones: tc.before, indoor: true}
			old, a := r.fit(t)
			r.hr, r.zones = new(uint8(130)), tc.after
			next, b := r.fit(t)
			importOverStored(t, old, next, a, b, tc.want)
		})
	}
}
