package fitimport

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	// mesgNumHighRateGPS is the undocumented global FIT message number that
	// carries sub-second (e.g. 5 Hz) GPS coordinates alongside 1 Hz records.
	mesgNumHighRateGPS typedef.MesgNum = 467

	// fitEpochUnix is 1989-12-31T00:00:00Z in Unix seconds.
	fitEpochUnix int64 = 631065600

	// Plausibility ceilings for sub-second high-rate GPS points anchored
	// between consecutive 1 Hz GPS fixes p0 (at T) and p1 (at T+1).
	highRateMaxStepSpeedMS     = 60.0 // 216 km/h
	highRateMaxChordMarginM    = 50.0 // absolute cap beyond direct p0->p1 chord
	highRateMinChordMarginM    = 8.0  // minimum lateral allowance for tight switchbacks
	highRateChordMarginFactor  = 1.5  // adaptive multiplier on d01
	highRateMinAnchorMovementM = 1.0  // skip sub-second interleaving while stationary
	highRateInvalidMsOffset    = uint16(0xFFFF)
	highRateFieldTimestamp     = uint8(253)
	highRateFieldBaseMs        = uint8(0)
	highRateFieldLat           = uint8(1)
	highRateFieldLng           = uint8(2)
	highRateFieldMsOffsets     = uint8(4)
)

type highRateSubPoint struct {
	ms  int
	lat float64
	lng float64
}

type highRateBurst struct {
	points   []highRateSubPoint
	consumed bool
}

// highRateGPSTimestamp extracts the whole-second UTC timestamp from field 253
// of a mesg 467 message. Returns (zero, false) when missing or invalid.
func highRateGPSTimestamp(msg *proto.Message) (time.Time, bool) {
	if msg == nil || msg.Num != mesgNumHighRateGPS {
		return time.Time{}, false
	}
	for _, fld := range msg.Fields {
		if fld.FieldBase == nil || fld.Num != highRateFieldTimestamp {
			continue
		}
		if fld.Value.Type() != proto.TypeUint32 {
			return time.Time{}, false
		}
		ts := fld.Value.Uint32()
		if ts == 0 || ts == basetype.Uint32Invalid {
			return time.Time{}, false
		}
		return time.Unix(fitEpochUnix+int64(ts), 0).UTC(), true
	}
	return time.Time{}, false
}

// decodeHighRateGPSMessages decodes all mesg 467 messages in messages into
// run-scoped bursts indexed by Unix whole-second timestamp. Multiple messages
// for the same second within the same monotonic run merge together; when a
// backward clock jump occurs, a new burst slice is started so runs at different
// locations do not overwrite each other.
func decodeHighRateGPSMessages(messages []proto.Message) map[int64][]*highRateBurst {
	var bySec map[int64][]*highRateBurst
	var currentRun map[int64]*highRateBurst
	var lastSec int64
	var hasLastSec bool

	for i := range messages {
		msg := &messages[i]
		if msg.Num != mesgNumHighRateGPS {
			continue
		}
		var (
			ts      uint32
			hasTS   bool
			baseMs  uint16
			lats    []int32
			lngs    []int32
			offsets []uint16
		)
		for _, fld := range msg.Fields {
			if fld.FieldBase == nil {
				continue
			}
			switch fld.Num {
			case highRateFieldTimestamp:
				if fld.Value.Type() == proto.TypeUint32 {
					v := fld.Value.Uint32()
					if v != 0 && v != basetype.Uint32Invalid {
						ts = v
						hasTS = true
					}
				}
			case highRateFieldBaseMs:
				if fld.Value.Type() == proto.TypeUint16 {
					v := fld.Value.Uint16()
					if v != basetype.Uint16Invalid {
						baseMs = v
					}
				}
			case highRateFieldLat:
				switch fld.Value.Type() {
				case proto.TypeSliceInt32:
					lats = fld.Value.SliceInt32()
				case proto.TypeInt32:
					lats = []int32{fld.Value.Int32()}
				}
			case highRateFieldLng:
				switch fld.Value.Type() {
				case proto.TypeSliceInt32:
					lngs = fld.Value.SliceInt32()
				case proto.TypeInt32:
					lngs = []int32{fld.Value.Int32()}
				}
			case highRateFieldMsOffsets:
				switch fld.Value.Type() {
				case proto.TypeSliceUint16:
					offsets = fld.Value.SliceUint16()
				case proto.TypeUint16:
					offsets = []uint16{fld.Value.Uint16()}
				}
			}
		}

		if !hasTS {
			continue
		}
		n := min(len(lats), len(lngs), len(offsets))
		if n == 0 {
			continue
		}

		unixSec := fitEpochUnix + int64(ts)
		if hasLastSec && unixSec < lastSec {
			// Backward clock jump: start a fresh monotonic run so reappearing
			// timestamps do not overwrite an earlier run's burst.
			currentRun = nil
		}
		lastSec = unixSec
		hasLastSec = true

		for idx := range n {
			if offsets[idx] == highRateInvalidMsOffset {
				continue
			}
			ms := int(baseMs) + int(offsets[idx])
			if ms <= 0 || ms >= 1000 {
				continue
			}
			if lats[idx] == invalidSint32 || lngs[idx] == invalidSint32 {
				continue
			}
			lat := float64(lats[idx]) * semicirclesToDegrees
			lng := float64(lngs[idx]) * semicirclesToDegrees
			if !activityutil.IsValidGPSCoord(lat, lng) {
				continue
			}
			if bySec == nil {
				bySec = make(map[int64][]*highRateBurst)
			}
			if currentRun == nil {
				currentRun = make(map[int64]*highRateBurst)
			}
			burst, ok := currentRun[unixSec]
			if !ok {
				burst = &highRateBurst{}
				currentRun[unixSec] = burst
				bySec[unixSec] = append(bySec[unixSec], burst)
			}
			burst.points = append(burst.points, highRateSubPoint{
				ms:  ms,
				lat: lat,
				lng: lng,
			})
		}
	}

	// Sort each burst by ascending ms and deduplicate identical ms
	// (deterministic: last sample for identical ms wins).
	for _, bursts := range bySec {
		for _, burst := range bursts {
			pts := burst.points
			slices.SortStableFunc(pts, func(a, b highRateSubPoint) int {
				return cmp.Compare(a.ms, b.ms)
			})
			dedup := pts[:0]
			for _, p := range pts {
				if len(dedup) > 0 && dedup[len(dedup)-1].ms == p.ms {
					dedup[len(dedup)-1] = p
				} else {
					dedup = append(dedup, p)
				}
			}
			burst.points = dedup
		}
	}
	return bySec
}

// ExtractHighRateTrackPoints builds the activity track from consolidated 1 Hz
// streams and interleaves anchored, plausibility-filtered sub-second GPS
// coordinates from mesg 467 messages directly after each matching 1 Hz point.
// activity_streams remains strictly 1 Hz.
// ExtractHighRateTrackPoints builds the full-resolution activity track from
// consolidated 1 Hz streams plus any sub-second FIT mesg 467 GPS bursts.
func ExtractHighRateTrackPoints(streams []model.StreamPoint, messages []proto.Message) []model.TrackPoint {
	pts, _ := ExtractHighRateTrackPointsWithFlag(streams, messages)
	return pts
}

// ExtractHighRateTrackPointsWithFlag behaves like ExtractHighRateTrackPoints
// and additionally reports whether at least one plausible sub-second vertex
// was emitted beyond the 1 Hz stream points.
func ExtractHighRateTrackPointsWithFlag(streams []model.StreamPoint, messages []proto.Message) ([]model.TrackPoint, bool) {
	subBySec := decodeHighRateGPSMessages(messages)

	capHint := len(streams)
	for _, bursts := range subBySec {
		for _, b := range bursts {
			capHint += len(b.points)
		}
	}
	points := make([]model.TrackPoint, 0, capHint)
	hasHighRate := false

	for i := range streams {
		sp := &streams[i]
		if sp.Lat == nil || sp.Lng == nil || !activityutil.IsValidGPSCoord(*sp.Lat, *sp.Lng) {
			continue
		}
		p0 := model.TrackPoint{Lat: *sp.Lat, Lng: *sp.Lng}
		points = append(points, p0)

		if len(subBySec) == 0 {
			continue
		}
		sec := sp.Time.UTC().Unix()
		bursts := subBySec[sec]
		if len(bursts) == 0 {
			continue
		}

		// Anchor requirement: only emit sub-second points for second T when a
		// valid 1 Hz GPS anchor exists at T+1 immediately following in the run.
		if i+1 >= len(streams) {
			continue
		}
		next := &streams[i+1]
		if next.Time.UTC().Unix() != sec+1 || next.Lat == nil || next.Lng == nil || !activityutil.IsValidGPSCoord(*next.Lat, *next.Lng) {
			continue
		}
		p1 := model.TrackPoint{Lat: *next.Lat, Lng: *next.Lng}
		d01 := activityutil.HaversineMeters(p0.Lat, p0.Lng, p1.Lat, p1.Lng)
		// Skip sub-second interleaving across a 1 Hz GPS teleport jump or while stationary.
		if d01 > highRateMaxStepSpeedMS || d01 < highRateMinAnchorMovementM {
			continue
		}
		chordMargin := math.Min(highRateMaxChordMarginM, math.Max(highRateMinChordMarginM, d01*highRateChordMarginFactor))

		for _, burst := range bursts {
			if burst.consumed || len(burst.points) == 0 {
				continue
			}
			prev := p0
			prevMs := 0
			emitted := 0
			for _, cand := range burst.points {
				dt := float64(cand.ms-prevMs) / 1000.0
				if dt <= 0 {
					continue
				}
				dStep := activityutil.HaversineMeters(prev.Lat, prev.Lng, cand.lat, cand.lng)
				if dStep/dt > highRateMaxStepSpeedMS {
					continue
				}
				d0p := activityutil.HaversineMeters(p0.Lat, p0.Lng, cand.lat, cand.lng)
				dp1 := activityutil.HaversineMeters(cand.lat, cand.lng, p1.Lat, p1.Lng)
				closingDT := float64(1000-cand.ms) / 1000.0
				if closingDT <= 0 || dp1/closingDT > highRateMaxStepSpeedMS {
					continue
				}
				if d0p+dp1 > d01+chordMargin {
					continue
				}
				accepted := model.TrackPoint{Lat: cand.lat, Lng: cand.lng}
				points = append(points, accepted)
				prev = accepted
				prevMs = cand.ms
				emitted++
			}
			if emitted > 0 {
				hasHighRate = true
				burst.consumed = true
				break
			}
		}
	}

	return points, hasHighRate
}
