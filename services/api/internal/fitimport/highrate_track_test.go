package fitimport

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func degToSemi(deg float64) int32 {
	return int32(math.Round(deg / semicirclesToDegrees))
}

func makeMesg467Array(ts time.Time, baseMs uint16, lats, lngs []int32, offsets []uint16) proto.Message {
	fitTS := uint32(ts.UTC().Unix() - fitEpochUnix)
	return proto.Message{
		Num: mesgNumHighRateGPS,
		Fields: []proto.Field{
			{FieldBase: &proto.FieldBase{Num: highRateFieldTimestamp, BaseType: basetype.Uint32}, Value: proto.Uint32(fitTS)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldBaseMs, BaseType: basetype.Uint16}, Value: proto.Uint16(baseMs)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldLat, BaseType: basetype.Sint32, Array: true}, Value: proto.SliceInt32(lats)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldLng, BaseType: basetype.Sint32, Array: true}, Value: proto.SliceInt32(lngs)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldMsOffsets, BaseType: basetype.Uint16, Array: true}, Value: proto.SliceUint16(offsets)},
		},
	}
}

func makeMesg467Scalar(ts time.Time, baseMs uint16, lat, lng int32, offset uint16) proto.Message {
	fitTS := uint32(ts.UTC().Unix() - fitEpochUnix)
	return proto.Message{
		Num: mesgNumHighRateGPS,
		Fields: []proto.Field{
			{FieldBase: &proto.FieldBase{Num: highRateFieldTimestamp, BaseType: basetype.Uint32}, Value: proto.Uint32(fitTS)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldBaseMs, BaseType: basetype.Uint16}, Value: proto.Uint16(baseMs)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldLat, BaseType: basetype.Sint32}, Value: proto.Int32(lat)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldLng, BaseType: basetype.Sint32}, Value: proto.Int32(lng)},
			{FieldBase: &proto.FieldBase{Num: highRateFieldMsOffsets, BaseType: basetype.Uint16}, Value: proto.Uint16(offset)},
		},
	}
}

func TestExtractStreams_SameSecondConsolidationAndNullIslandFilter(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

	recA := mesgdef.NewRecord(nil)
	recA.Timestamp = t0
	recA.PositionLat = degToSemi(47.1000)
	recA.PositionLong = degToSemi(11.2000)

	// Complementary HR at same timestamp
	recB := mesgdef.NewRecord(nil)
	recB.Timestamp = t0
	recB.HeartRate = 148

	// Conflicting HR at same timestamp (ConflictLastNonNil -> 152 wins)
	recC := mesgdef.NewRecord(nil)
	recC.Timestamp = t0
	recC.HeartRate = 152

	// Null-island (0,0) GPS spike at t+1s -> Lat/Lng must be nil
	recSpike := mesgdef.NewRecord(nil)
	recSpike.Timestamp = t0.Add(time.Second)
	recSpike.PositionLat = 0
	recSpike.PositionLong = 0
	recSpike.HeartRate = 155

	streams := ExtractStreams([]*mesgdef.Record{recA, recB, recC, recSpike}, nil)
	if len(streams) != 2 {
		t.Fatalf("consolidated streams len = %d, want 2", len(streams))
	}
	if streams[0].Lat == nil || streams[0].Lng == nil || math.Abs(*streams[0].Lat-47.1) > 1e-4 {
		t.Fatalf("t0 GPS lost during complementary merge: %+v", streams[0])
	}
	if streams[0].HeartRate == nil || *streams[0].HeartRate != 152 {
		t.Fatalf("t0 HR = %v, want 152 (last non-nil)", streams[0].HeartRate)
	}
	if streams[1].Lat != nil || streams[1].Lng != nil {
		t.Fatalf("t+1s (0,0) GPS spike was not filtered out: lat=%v lng=%v", streams[1].Lat, streams[1].Lng)
	}
	if streams[1].HeartRate == nil || *streams[1].HeartRate != 155 {
		t.Fatalf("t+1s HR = %v, want 155", streams[1].HeartRate)
	}
}

func TestExtractHighRateTrackPoints_ArrayScalarPlausibilityAndAnchors(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	// Synthetic straight track moving north ~11.1m/s (~0.0001 deg lat per second)
	rec0 := mesgdef.NewRecord(nil)
	rec0.Timestamp = t0
	rec0.PositionLat = degToSemi(47.00000)
	rec0.PositionLong = degToSemi(11.00000)

	rec1 := mesgdef.NewRecord(nil)
	rec1.Timestamp = t0.Add(1 * time.Second)
	rec1.PositionLat = degToSemi(47.00010)
	rec1.PositionLong = degToSemi(11.00000)

	rec2 := mesgdef.NewRecord(nil)
	rec2.Timestamp = t0.Add(2 * time.Second)
	rec2.PositionLat = degToSemi(47.00020)
	rec2.PositionLong = degToSemi(11.00000)

	// Gap to t+5s (no T+1 anchor for rec2 at t+2s!)
	rec5 := mesgdef.NewRecord(nil)
	rec5.Timestamp = t0.Add(5 * time.Second)
	rec5.PositionLat = degToSemi(47.00050)
	rec5.PositionLong = degToSemi(11.00000)

	streams := ExtractStreams([]*mesgdef.Record{rec0, rec1, rec2, rec5}, nil)
	if len(streams) != 4 {
		t.Fatalf("streams len = %d, want 4", len(streams))
	}

	msgs := []proto.Message{
		// t0 (5-slot array):
		// - slot 0: ms=0 (skipped because ms==0 is 1Hz record)
		// - slot 1: ms=200 plausible
		// - slot 2: ms=400 teleport spike (48.0, 12.0 -> rejected by speed & chord)
		// - slot 3: ms=600 (0,0) null-island spike -> rejected
		// - slot 4: ms=800 plausible
		makeMesg467Array(
			t0, 0,
			[]int32{degToSemi(47.00000), degToSemi(47.00002), degToSemi(48.0), 0, degToSemi(47.00008)},
			[]int32{degToSemi(11.00000), degToSemi(11.00000), degToSemi(12.0), 0, degToSemi(11.00000)},
			[]uint16{0, 200, 400, 600, 800},
		),
		// t1 (1-slot scalar encoding): ms=500 plausible
		makeMesg467Scalar(t0.Add(1*time.Second), 0, degToSemi(47.00015), degToSemi(11.00000), 500),
		// t1 extra burst with invalid 0xFFFF offset and invalid 0x7FFFFFFF coord -> skipped
		makeMesg467Array(
			t0.Add(1*time.Second), 0,
			[]int32{invalidSint32, degToSemi(47.00018)},
			[]int32{invalidSint32, degToSemi(11.00000)},
			[]uint16{200, 0xFFFF},
		),
		// t2 (unanchored: no 1Hz record at t+3s -> entire burst skipped)
		makeMesg467Array(
			t0.Add(2*time.Second), 0,
			[]int32{degToSemi(47.00022), degToSemi(47.00024)},
			[]int32{degToSemi(11.00000), degToSemi(11.00000)},
			[]uint16{200, 400},
		),
	}

	track := ExtractHighRateTrackPoints(streams, msgs)
	// Expected: 4 (1Hz) + 2 (t0: 200ms, 800ms) + 1 (t1: 500ms scalar) = 7 track points
	if len(track) != 7 {
		t.Fatalf("track len = %d, want 7 (got %+v)", len(track), track)
	}
	// Verify chronological ordering: latitudes strictly increase across all 7 points
	for i := 1; i < len(track); i++ {
		if track[i].Lat <= track[i-1].Lat {
			t.Fatalf("track not monotonically ordered at idx %d: %.6f <= %.6f", i, track[i].Lat, track[i-1].Lat)
		}
	}
}

func TestParseFITMultiSession_PreservesMesg467PerSession(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = t0

	// Session 1: cycling [t0, t0+3s] with 5 Hz mesg 467 at t0 and t0+1s
	s1 := mesgdef.NewSession(nil)
	s1.Sport = typedef.SportCycling
	s1.StartTime = t0
	s1.Timestamp = t0.Add(3 * time.Second)
	s1.TotalElapsedTime = 3000 // ms

	// Session 2: running [t0+10s, t0+13s] with no mesg 467
	s2 := mesgdef.NewSession(nil)
	s2.Sport = typedef.SportRunning
	s2.StartTime = t0.Add(10 * time.Second)
	s2.Timestamp = t0.Add(13 * time.Second)
	s2.TotalElapsedTime = 3000

	makeRec := func(at time.Time, lat, lng float64) proto.Message {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = at
		r.PositionLat = degToSemi(lat)
		r.PositionLong = degToSemi(lng)
		return r.ToMesg(nil)
	}

	msgs := []proto.Message{
		fileID.ToMesg(nil),
		makeRec(t0, 47.00000, 11.00000),
		makeMesg467Array(
			t0, 0,
			[]int32{degToSemi(47.00000), degToSemi(47.00002), degToSemi(47.00004), degToSemi(47.00006), degToSemi(47.00008)},
			[]int32{degToSemi(11.00000), degToSemi(11.00000), degToSemi(11.00000), degToSemi(11.00000), degToSemi(11.00000)},
			[]uint16{0, 200, 400, 600, 800},
		),
		makeRec(t0.Add(1*time.Second), 47.00010, 11.00000),
		makeRec(t0.Add(2*time.Second), 47.00020, 11.00000),
		s1.ToMesg(nil),
		makeRec(t0.Add(10*time.Second), 47.00100, 11.00000),
		makeRec(t0.Add(11*time.Second), 47.00110, 11.00000),
		s2.ToMesg(nil),
	}

	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode multisport FIT: %v", err)
	}

	sessions, err := ParseMultiSessionFIT(buf.Bytes(), "multisport.fit")
	if err != nil {
		t.Fatalf("ParseFITMultiSession: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions len = %d, want 2", len(sessions))
	}

	// Session 1 (cycling): 3 1Hz streams, 3 + 4 = 7 track points!
	if len(sessions[0].Streams) != 3 {
		t.Fatalf("session 1 streams = %d, want 3", len(sessions[0].Streams))
	}
	if len(sessions[0].TrackPoints) != 7 {
		t.Fatalf("session 1 track points = %d, want 7 (3 1Hz + 4 mesg 467)", len(sessions[0].TrackPoints))
	}

	// Session 2 (running): 2 1Hz streams, 2 track points (session 1 mesg 467 must NOT bleed into session 2)
	if len(sessions[1].Streams) != 2 || len(sessions[1].TrackPoints) != 2 {
		t.Fatalf("session 2 streams=%d track=%d, want 2 and 2", len(sessions[1].Streams), len(sessions[1].TrackPoints))
	}
}

func TestExtractHighRateTrackPoints_ClosingSpeedAnchorTeleportBaseMsAndClockJump(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)

	makeRec := func(at time.Time, lat, lng float64) *mesgdef.Record {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = at
		r.PositionLat = degToSemi(lat)
		r.PositionLong = degToSemi(lng)
		return r
	}

	// 1. baseMs != 0 + out-of-order offsets + duplicate ms + ms >= 1000 ignored + closing-speed spike rejected
	r0 := makeRec(t0, 47.00000, 11.00000)
	r1 := makeRec(t0.Add(time.Second), 47.00010, 11.00000) // ~11.1m north
	// r2 is a 1 Hz GPS teleport (+10 km north) -> sub-second interleaving across r1->r2 must be skipped
	r2 := makeRec(t0.Add(2*time.Second), 47.10000, 11.00000)
	// r3 has nil GPS -> sub-second burst for r2 must be skipped
	r3 := mesgdef.NewRecord(nil)
	r3.Timestamp = t0.Add(3 * time.Second)
	r3.HeartRate = 140

	streams := ExtractStreams([]*mesgdef.Record{r0, r1, r2, r3}, nil)
	msgs := []proto.Message{
		// baseMs=200 + offsets [400, 0, 0, 800, 600]:
		// - ms=600 (out of order), ms=200 (dup -> last wins), ms=1000 (out of window),
		// - ms=800 placed 24m past r1 (47.00032 -> ~24.5m from r1 in 0.2s = 122 m/s closing speed -> rejected!)
		makeMesg467Array(
			t0, 200,
			[]int32{degToSemi(47.00006), degToSemi(47.00001), degToSemi(47.00002), degToSemi(47.00012), degToSemi(47.00032)},
			[]int32{degToSemi(11.00000), degToSemi(11.00000), degToSemi(11.00000), degToSemi(11.00000), degToSemi(11.00000)},
			[]uint16{400, 0, 0, 800, 600},
		),
		// Burst on r1->r2 (1 Hz teleport > 60 m/s) -> must be skipped
		makeMesg467Scalar(t0.Add(time.Second), 0, degToSemi(47.00015), degToSemi(11.00000), 500),
		// Burst on r2->r3 (r3 has no GPS) -> must be skipped
		makeMesg467Scalar(t0.Add(2*time.Second), 0, degToSemi(47.10005), degToSemi(11.00000), 500),
	}

	track := ExtractHighRateTrackPoints(streams, msgs)
	// Expected: 3 valid 1Hz GPS points (r0, r1, r2) + 2 plausible sub-second points (ms=200, ms=600) = 5
	if len(track) != 5 {
		t.Fatalf("track len = %d, want 5 (got %+v)", len(track), track)
	}
	if math.Abs(track[1].Lat-47.00002) > 1e-5 || math.Abs(track[2].Lat-47.00006) > 1e-5 {
		t.Fatalf("expected sorted deduped sub-second points (47.00002, 47.00006), got (%.6f, %.6f)", track[1].Lat, track[2].Lat)
	}

	// 2. Clock jump: same timestamp t0 appears in Run 1 (47.0) and Run 2 (48.0) -> BOTH runs get their 5 Hz points!
	jumpStreams := ExtractStreams([]*mesgdef.Record{
		makeRec(t0, 47.00000, 11.00000),
		makeRec(t0.Add(time.Second), 47.00010, 11.00000),
		// Clock jump backward to t0-1s, then t0 and t0+1s at Location B (48.0)
		makeRec(t0.Add(-time.Second), 47.99990, 12.00000),
		makeRec(t0, 48.00000, 12.00000),
		makeRec(t0.Add(time.Second), 48.00010, 12.00000),
	}, nil)
	jumpMsgs := []proto.Message{
		makeMesg467Scalar(t0, 0, degToSemi(47.00005), degToSemi(11.00000), 500),
		makeMesg467Scalar(t0.Add(-time.Second), 0, degToSemi(47.99995), degToSemi(12.00000), 500),
		makeMesg467Scalar(t0, 0, degToSemi(48.00005), degToSemi(12.00000), 500),
	}
	jumpTrack := ExtractHighRateTrackPoints(jumpStreams, jumpMsgs)
	// 5 (1Hz) + 3 (one 500ms point in Run 1 at t0, plus t0-1s and t0 in Run 2) = 8
	if len(jumpTrack) != 8 {
		t.Fatalf("clock-jump track len = %d, want 8 (got %+v)", len(jumpTrack), jumpTrack)
	}
}

func TestParseMultiSessionFIT_InvalidTotalElapsedTimeDoesNotLeakMesg467(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 16, 0, 0, 0, time.UTC)

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = t0

	// Session 1 has TotalElapsedTime == Uint32Invalid -> must fall back to session.Timestamp (t0+2s)
	s1 := mesgdef.NewSession(nil)
	s1.Sport = typedef.SportRunning
	s1.StartTime = t0
	s1.Timestamp = t0.Add(2 * time.Second)
	s1.TotalElapsedTime = basetype.Uint32Invalid

	// Session 2 has mesg 467 at t0+10s -> must NOT leak into Session 1
	s2 := mesgdef.NewSession(nil)
	s2.Sport = typedef.SportCycling
	s2.StartTime = t0.Add(10 * time.Second)
	s2.Timestamp = t0.Add(12 * time.Second)
	s2.TotalElapsedTime = 2000

	makeRec := func(at time.Time, lat, lng float64) proto.Message {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = at
		r.PositionLat = degToSemi(lat)
		r.PositionLong = degToSemi(lng)
		return r.ToMesg(nil)
	}

	msgs := []proto.Message{
		fileID.ToMesg(nil),
		makeRec(t0, 47.00000, 11.00000),
		makeRec(t0.Add(time.Second), 47.00010, 11.00000),
		s1.ToMesg(nil),
		makeRec(t0.Add(10*time.Second), 47.01000, 11.00000),
		makeMesg467Scalar(t0.Add(10*time.Second), 0, degToSemi(47.01005), degToSemi(11.00000), 500),
		makeRec(t0.Add(11*time.Second), 47.01010, 11.00000),
		s2.ToMesg(nil),
	}

	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode FIT: %v", err)
	}
	sessions, err := ParseMultiSessionFIT(buf.Bytes(), "invalid_elapsed.fit")
	if err != nil {
		t.Fatalf("ParseMultiSessionFIT: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions len = %d, want 2", len(sessions))
	}
	if len(sessions[0].Streams) != 2 || len(sessions[0].TrackPoints) != 2 {
		t.Fatalf("session 1 leaked session 2 records/mesg467: streams=%d track=%d", len(sessions[0].Streams), len(sessions[0].TrackPoints))
	}
	if len(sessions[1].Streams) != 2 || len(sessions[1].TrackPoints) != 3 {
		t.Fatalf("session 2 expected 2 streams & 3 track points (incl mesg 467), got streams=%d track=%d", len(sessions[1].Streams), len(sessions[1].TrackPoints))
	}
	if sessions[0].HasHighRateTrack {
		t.Fatal("session 1 should have HasHighRateTrack == false")
	}
	if !sessions[1].HasHighRateTrack {
		t.Fatal("session 2 should have HasHighRateTrack == true")
	}
}

func TestExtractHighRateTrackPoints_SkipsStationaryJitterAndReportsFlag(t *testing.T) {
	t0 := time.Date(2026, 4, 15, 11, 0, 0, 0, time.UTC)
	lat, lng := 47.00000, 11.00000
	// Stationary 1 Hz anchors (d01 == 0 m < 1.0 m).
	streams := []model.StreamPoint{
		{Time: t0, Lat: &lat, Lng: &lng},
		{Time: t0.Add(time.Second), Lat: &lat, Lng: &lng},
	}
	// Sub-second jitter 5 m away while stationary must be rejected.
	msgs := []proto.Message{
		makeMesg467Scalar(t0, 0, degToSemi(47.00005), degToSemi(11.00000), 500),
	}
	pts, isHighRate := ExtractHighRateTrackPointsWithFlag(streams, msgs)
	if len(pts) != 2 || isHighRate {
		t.Fatalf("stationary jitter should not emit sub-points: len=%d isHighRate=%v, want 2 and false", len(pts), isHighRate)
	}
}
