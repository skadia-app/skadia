package fusion

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func encodeTestFIT(t *testing.T, v proto.Version, msgs []proto.Message) []byte {
	t.Helper()
	var buf bytes.Buffer
	var opts []encoder.Option
	if v != 0 {
		opts = append(opts, encoder.WithProtocolVersion(v))
	}
	enc := encoder.New(&buf, opts...)
	if err := enc.Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encodeTestFIT: %v", err)
	}
	return buf.Bytes()
}

func decodeTestFIT(t *testing.T, data []byte) *proto.FIT {
	t.Helper()
	dec := decoder.New(bytes.NewReader(data))
	if !dec.Next() {
		t.Fatal("decodeTestFIT: no FIT data")
	}
	fit, err := dec.Decode()
	if err != nil {
		t.Fatalf("decodeTestFIT: %v", err)
	}
	return fit
}

func makeFileID(ts time.Time) proto.Message {
	fid := mesgdef.NewFileId(nil)
	fid.Type = typedef.FileActivity
	fid.Manufacturer = typedef.ManufacturerDevelopment
	fid.TimeCreated = ts
	return fid.ToMesg(nil)
}

func makeSession(start, end time.Time, sport typedef.Sport) proto.Message {
	s := mesgdef.NewSession(nil)
	s.StartTime = start
	s.Timestamp = end
	s.Sport = sport
	s.TotalElapsedTime = uint32(end.Sub(start).Milliseconds())
	s.TotalTimerTime = s.TotalElapsedTime
	return s.ToMesg(nil)
}

func makeActivity(ts time.Time) proto.Message {
	a := mesgdef.NewActivity(nil)
	a.Timestamp = ts
	a.NumSessions = 1
	a.Type = typedef.ActivityManual
	return a.ToMesg(nil)
}

func makeDevDataID(idx byte, appID []byte) proto.Message {
	d := mesgdef.NewDeveloperDataId(nil)
	d.DeveloperDataIndex = idx
	d.ApplicationId = appID
	return d.ToMesg(nil)
}

func makeFieldDesc(idx, num byte, name, units string, bt basetype.BaseType, scale uint8) proto.Message {
	fd := mesgdef.NewFieldDescription(nil)
	fd.DeveloperDataIndex = idx
	fd.FieldDefinitionNumber = num
	fd.FieldName = []string{name}
	if units != "" {
		fd.Units = []string{units}
	}
	fd.FitBaseTypeId = bt
	if scale != 0 {
		fd.Scale = scale
	}
	return fd.ToMesg(nil)
}

func TestMergeFITFiles_PureV1RemainsV1(t *testing.T) {
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	rec1 := mesgdef.NewRecord(nil)
	rec1.Timestamp = base
	rec1.HeartRate = 140

	rec2 := mesgdef.NewRecord(nil)
	rec2.Timestamp = base
	rec2.Power = 220

	target := encodeTestFIT(t, proto.V1, []proto.Message{
		makeFileID(base),
		rec1.ToMesg(nil),
		makeSession(base, base.Add(time.Second), typedef.SportCycling),
		makeActivity(base.Add(time.Second)),
	})
	source := encodeTestFIT(t, proto.V1, []proto.Message{
		makeFileID(base),
		rec2.ToMesg(nil),
		makeSession(base, base.Add(time.Second), typedef.SportCycling),
		makeActivity(base.Add(time.Second)),
	})

	res, err := MergeFITFiles(target, source, nil, "src")
	if err != nil {
		t.Fatalf("MergeFITFiles failed: %v", err)
	}
	if res.RecordCount != 1 {
		t.Fatalf("RecordCount = %d, want 1", res.RecordCount)
	}

	merged := decodeTestFIT(t, res.Data)
	if merged.FileHeader.ProtocolVersion != proto.V1 {
		t.Errorf("ProtocolVersion = %v, want V1", merged.FileHeader.ProtocolVersion)
	}
}

func TestMergeFITFiles_ProtocolV2CollidingDeveloperIndices(t *testing.T) {
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t0 := base
	t1 := base.Add(time.Second)
	t2 := base.Add(2 * time.Second)

	targetAppID := []byte{0x18, 0xfb, 0x2c, 0xf0, 0x1a, 0x4b, 0x43, 0x0d, 0xad, 0x66, 0x98, 0x8c, 0x84, 0x74, 0x21, 0xf4}
	sourceAppID := []byte{0x69, 0x57, 0xfe, 0x68, 0x83, 0xfe, 0x4e, 0xd6, 0x86, 0x13, 0x41, 0x3f, 0x70, 0x62, 0x4b, 0xb5}

	// Target has DeveloperDataIndex 0 with field 0 = "Power" (uint16) at t0 and t1.
	tr0 := mesgdef.NewRecord(nil)
	tr0.Timestamp = t0
	tr0.HeartRate = 145
	tr0.SetDeveloperFields(proto.DeveloperField{DeveloperDataIndex: 0, Num: 0, Value: proto.Uint16(250)})

	tr1 := mesgdef.NewRecord(nil)
	tr1.Timestamp = t1
	tr1.HeartRate = 150
	tr1.SetDeveloperFields(proto.DeveloperField{DeveloperDataIndex: 0, Num: 0, Value: proto.Uint16(260)})

	target := encodeTestFIT(t, proto.V2, []proto.Message{
		makeFileID(t0),
		makeDevDataID(0, targetAppID),
		makeFieldDesc(0, 0, "Power", "Watts", basetype.Uint16, 0),
		tr0.ToMesg(nil),
		tr1.ToMesg(nil),
		makeSession(t0, t1, typedef.SportRunning),
		makeActivity(t1),
	})

	// Source ALSO uses DeveloperDataIndex 0, with field 0 = "skin_temperature" (uint16, scale 100)
	// and field 1 = "Power" (uint16, colliding name with target) at t1 and t2.
	sr1 := mesgdef.NewRecord(nil)
	sr1.Timestamp = t1
	sr1.Cadence = 90
	sr1.SetDeveloperFields(
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 0, Value: proto.Uint16(3310)},
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 1, Value: proto.Uint16(999)},
	)

	sr2 := mesgdef.NewRecord(nil)
	sr2.Timestamp = t2
	sr2.Cadence = 92
	sr2.SetDeveloperFields(
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 0, Value: proto.Uint16(3320)},
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 1, Value: proto.Uint16(275)},
	)

	source := encodeTestFIT(t, proto.V2, []proto.Message{
		makeFileID(t1),
		makeDevDataID(0, sourceAppID),
		makeFieldDesc(0, 0, "skin_temperature", "C", basetype.Uint16, 100),
		makeFieldDesc(0, 1, "Power", "Watts", basetype.Uint16, 0),
		sr1.ToMesg(nil),
		sr2.ToMesg(nil),
		makeSession(t1, t2, typedef.SportRunning),
		makeActivity(t2),
	})

	res, err := MergeFITFiles(target, source, nil, "src")
	if err != nil {
		t.Fatalf("MergeFITFiles with V2 developer fields failed: %v", err)
	}
	if res.RecordCount != 3 {
		t.Fatalf("RecordCount = %d, want 3", res.RecordCount)
	}

	merged := decodeTestFIT(t, res.Data)
	if merged.FileHeader.ProtocolVersion != proto.V2 {
		t.Errorf("ProtocolVersion = %v, want V2", merged.FileHeader.ProtocolVersion)
	}

	// Build field description map from decoded merged FIT.
	type key struct{ idx, num byte }
	fieldNames := map[key]string{}
	devIDCount := 0
	var records []*mesgdef.Record
	for i := range merged.Messages {
		switch merged.Messages[i].Num {
		case typedef.MesgNumDeveloperDataId:
			devIDCount++
		case typedef.MesgNumFieldDescription:
			fd := mesgdef.NewFieldDescription(&merged.Messages[i])
			fieldNames[key{fd.DeveloperDataIndex, fd.FieldDefinitionNumber}] = strings.Join(fd.FieldName, "")
		case typedef.MesgNumRecord:
			records = append(records, mesgdef.NewRecord(&merged.Messages[i]))
		}
	}

	if devIDCount != 2 {
		t.Fatalf("DeveloperDataId count = %d, want 2", devIDCount)
	}
	if len(records) != 3 {
		t.Fatalf("decoded records = %d, want 3", len(records))
	}

	resolve := func(rec *mesgdef.Record) map[string]any {
		m := make(map[string]any, len(rec.DeveloperFields))
		for _, df := range rec.DeveloperFields {
			name := fieldNames[key{df.DeveloperDataIndex, df.Num}]
			m[name] = df.Value.Any()
		}
		return m
	}

	// t0: target only -> Power=250
	m0 := resolve(records[0])
	if got, ok := m0["Power"].(uint16); !ok || got != 250 {
		t.Errorf("t0 Power = %#v, want uint16(250)", m0["Power"])
	}

	// t1: shared -> target Power=260 wins (not 999), source skin_temperature=3310 gap-filled.
	m1 := resolve(records[1])
	if got, ok := m1["Power"].(uint16); !ok || got != 260 {
		t.Errorf("t1 Power = %#v, want uint16(260) (target must win)", m1["Power"])
	}
	if got, ok := m1["skin_temperature"].(uint16); !ok || got != 3310 {
		t.Errorf("t1 skin_temperature = %#v, want uint16(3310)", m1["skin_temperature"])
	}

	// t2: source only -> remapped skin_temperature=3320 and Power=275.
	m2 := resolve(records[2])
	if got, ok := m2["skin_temperature"].(uint16); !ok || got != 3320 {
		t.Errorf("t2 skin_temperature = %#v, want uint16(3320)", m2["skin_temperature"])
	}
	if got, ok := m2["Power"].(uint16); !ok || got != 275 {
		t.Errorf("t2 Power = %#v, want uint16(275)", m2["Power"])
	}
}

func TestMergeFITFiles_V1TargetWithV2Source(t *testing.T) {
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t0 := base
	t1 := base.Add(time.Second)

	sourceAppID := []byte{0xc5, 0xd9, 0x49, 0xc3, 0x9a, 0xcb, 0x4e, 0x00, 0xbb, 0x2d, 0xc3, 0xb8, 0x71, 0xe9, 0xe7, 0x33}

	tr0 := mesgdef.NewRecord(nil)
	tr0.Timestamp = t0
	tr0.HeartRate = 135

	target := encodeTestFIT(t, proto.V1, []proto.Message{
		makeFileID(t0),
		tr0.ToMesg(nil),
		makeSession(t0, t0, typedef.SportCycling),
		makeActivity(t0),
	})

	sr0 := mesgdef.NewRecord(nil)
	sr0.Timestamp = t0
	sr0.SetDeveloperFields(proto.DeveloperField{DeveloperDataIndex: 0, Num: 0, Value: proto.Uint8(2)})

	sr1 := mesgdef.NewRecord(nil)
	sr1.Timestamp = t1
	sr1.SetDeveloperFields(proto.DeveloperField{DeveloperDataIndex: 0, Num: 0, Value: proto.Uint8(1)})

	source := encodeTestFIT(t, proto.V2, []proto.Message{
		makeFileID(t0),
		makeDevDataID(0, sourceAppID),
		makeFieldDesc(0, 0, "radar_current", "", basetype.Uint8, 0),
		sr0.ToMesg(nil),
		sr1.ToMesg(nil),
		makeSession(t0, t1, typedef.SportCycling),
		makeActivity(t1),
	})

	res, err := MergeFITFiles(target, source, nil, "src")
	if err != nil {
		t.Fatalf("MergeFITFiles(V1 target, V2 source) failed: %v", err)
	}

	merged := decodeTestFIT(t, res.Data)
	if merged.FileHeader.ProtocolVersion != proto.V2 {
		t.Errorf("ProtocolVersion = %v, want V2", merged.FileHeader.ProtocolVersion)
	}

	var records []*mesgdef.Record
	for i := range merged.Messages {
		if merged.Messages[i].Num == typedef.MesgNumRecord {
			records = append(records, mesgdef.NewRecord(&merged.Messages[i]))
		}
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	if len(records[0].DeveloperFields) != 1 || records[0].DeveloperFields[0].Value.Uint8() != 2 {
		t.Errorf("record[0] dev fields = %#v, want [2]", records[0].DeveloperFields)
	}
	if len(records[1].DeveloperFields) != 1 || records[1].DeveloperFields[0].Value.Uint8() != 1 {
		t.Errorf("record[1] dev fields = %#v, want [1]", records[1].DeveloperFields)
	}
}

func TestMergeFITFiles_DeviceInfoDeveloperFieldsStayValid(t *testing.T) {
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	appID := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}

	devInfo := mesgdef.NewDeviceInfo(nil)
	devInfo.Timestamp = base
	devInfo.Manufacturer = typedef.ManufacturerGarmin
	devInfo.SetDeveloperFields(proto.DeveloperField{
		DeveloperDataIndex: 0,
		Num:                0,
		Value:              proto.String("sensor-fw-1.2"),
	})

	tr := mesgdef.NewRecord(nil)
	tr.Timestamp = base
	tr.HeartRate = 140

	sr := mesgdef.NewRecord(nil)
	sr.Timestamp = base
	sr.Power = 200

	target := encodeTestFIT(t, proto.V2, []proto.Message{
		makeFileID(base),
		makeDevDataID(0, appID),
		makeFieldDesc(0, 0, "device_model", "", basetype.String, 0),
		devInfo.ToMesg(nil),
		tr.ToMesg(nil),
		makeSession(base, base, typedef.SportCycling),
		makeActivity(base),
	})
	source := encodeTestFIT(t, proto.V1, []proto.Message{
		makeFileID(base),
		sr.ToMesg(nil),
		makeSession(base, base, typedef.SportCycling),
		makeActivity(base),
	})

	res, err := MergeFITFiles(target, source, nil, "src")
	if err != nil {
		t.Fatalf("MergeFITFiles failed: %v", err)
	}

	merged := decodeTestFIT(t, res.Data)
	var gotDevInfo *mesgdef.DeviceInfo
	for i := range merged.Messages {
		if merged.Messages[i].Num == typedef.MesgNumDeviceInfo {
			gotDevInfo = mesgdef.NewDeviceInfo(&merged.Messages[i])
			break
		}
	}
	if gotDevInfo == nil {
		t.Fatal("expected DeviceInfo message in merged FIT")
	}
	if len(gotDevInfo.DeveloperFields) != 1 || gotDevInfo.DeveloperFields[0].Value.String() != "sensor-fw-1.2" {
		t.Errorf("DeviceInfo DeveloperFields = %#v, want [sensor-fw-1.2]", gotDevInfo.DeveloperFields)
	}
}

func TestFITRecordingCopiesOnlyInWindowMetadata(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	rec := mesgdef.NewRecord(nil)
	rec.Timestamp = start
	rec.HeartRate = 140
	other := mesgdef.NewRecord(nil)
	other.Timestamp = end
	other.Power = 220
	sess := mesgdef.NewSession(nil)
	sess.StartTime = start
	sess.Timestamp = end
	sess.TotalElapsedTime = 60000
	out := NewFITRecording(makeFileID(start), sess.ToMesg(nil), makeActivity(end), []proto.Message{rec.ToMesg(nil), other.ToMesg(nil)}, nil)
	for i, name := range []string{"one", "two", "three"} {
		event := mesgdef.NewEvent(nil)
		event.Timestamp = end
		event.Event = typedef.EventTimer
		event.EventType = typedef.EventTypeStopAll
		raw := mesgdef.NewRecord(nil)
		raw.Timestamp = start
		raw.HeartRate = 190
		raw.SetDeveloperFields(proto.DeveloperField{DeveloperDataIndex: 0, Num: 0, Value: proto.Uint16(uint16(200 + i))})
		first := raw.ToMesg(nil)
		raw.Timestamp = end
		id := make([]byte, 16)
		id[0] = byte(i + 1)
		data := encodeTestFIT(t, proto.V2, []proto.Message{makeFileID(start), makeDevDataID(0, id), makeFieldDesc(0, 0, name, "", basetype.Uint16, 0), first, raw.ToMesg(nil), event.ToMesg(nil), makeSession(start, end, typedef.SportCycling), makeActivity(end)})
		if err := out.AddOriginal(data, []activitytime.Window{{Start: start.Add(time.Second), End: end}}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := out.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var got []*mesgdef.Record
	for _, m := range decodeTestFIT(t, data).Messages {
		switch m.Num {
		case typedef.MesgNumEvent:
			t.Fatal("partial timer event copied")
		case typedef.MesgNumRecord:
			got = append(got, mesgdef.NewRecord(&m))
		case typedef.MesgNumSession:
			if mesgdef.NewSession(&m).TotalTimerTime != basetype.Uint32Invalid {
				t.Fatal("synthetic timer")
			}
		}
	}
	if len(got) != 2 || got[0].HeartRate != 140 || len(got[0].DeveloperFields) != 0 || got[1].Power != 220 || got[1].HeartRate != basetype.Uint8Invalid || len(got[1].DeveloperFields) != 3 {
		t.Fatalf("unexpected merged records: %+v", got)
	}
}

func TestMergeFITFilesPartialTimerIsNotGlobal(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	recording := func(offset time.Duration) []byte {
		first, last := start.Add(offset), start.Add(offset+10*time.Minute)
		a, b := mesgdef.NewRecord(nil), mesgdef.NewRecord(nil)
		a.Timestamp, b.Timestamp = first, last
		stop := mesgdef.NewEvent(nil)
		stop.Timestamp, stop.Event, stop.EventType = last, typedef.EventTimer, typedef.EventTypeStopAll
		return encodeTestFIT(t, proto.V1, []proto.Message{makeFileID(first), a.ToMesg(nil), b.ToMesg(nil), stop.ToMesg(nil), makeSession(first, last, typedef.SportCycling), makeActivity(last)})
	}
	result, err := MergeFITFiles(recording(0), recording(5*time.Minute), nil, "other")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range decodeTestFIT(t, result.Data).Messages {
		if m.Num == typedef.MesgNumEvent && mesgdef.NewEvent(&m).Event == typedef.EventTimer {
			t.Fatal("partial timer transition")
		}
		if m.Num == typedef.MesgNumSession {
			s := mesgdef.NewSession(&m)
			if s.TotalElapsedTime != 900000 || s.TotalTimerTime != basetype.Uint32Invalid {
				t.Fatalf("elapsed=%d, timer=%d", s.TotalElapsedTime, s.TotalTimerTime)
			}
		}
	}
}

// A merged recording keeps its recorder's identity. Reading it again must
// still use the values Skadia wrote and keep points of the same second.
func TestFITRecordingReadsBackAsGenerated(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	record := func(at time.Time, half bool, speed uint32) proto.Message {
		r := mesgdef.NewRecord(nil)
		r.Timestamp, r.EnhancedSpeed = at, speed
		if half {
			r.Time128 = 64
		}
		return r.ToMesg(nil)
	}
	sess := mesgdef.NewSession(nil)
	sess.StartTime, sess.Timestamp = start, end
	sess.Sport = typedef.SportCycling
	sess.TotalElapsedTime, sess.TotalTimerTime, sess.TotalMovingTime = 60000, 55000, 20000
	source := encodeTestFIT(t, proto.V1, []proto.Message{makeFileID(start), record(start, false, 5000), makeSession(start, end, typedef.SportCycling), makeActivity(end)})
	out := NewFITRecording(makeFileID(start), sess.ToMesg(nil), makeActivity(end),
		[]proto.Message{record(start, false, 5000), record(start, true, 6000), record(end, false, 5000)}, nil)
	for range 2 {
		if err := out.AddOriginal(source, []activitytime.Window{{Start: start, End: end}}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := out.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ad, err := fitimport.ParseFIT(bytes.NewReader(data), "merged.fit")
		if err != nil {
			t.Fatal(err)
		}
		if ad.MovingTimeS != 20 || ad.TimerTimeS == nil || *ad.TimerTimeS != 55 {
			t.Fatalf("moving=%d timer=%v", ad.MovingTimeS, ad.TimerTimeS)
		}
		if len(ad.Streams) != 3 || !ad.Streams[1].Time.Equal(start.Add(500*time.Millisecond)) {
			t.Fatalf("points: %+v", ad.Streams)
		}
		// Merging a merged file must not repeat the mark.
		again := NewFITRecording(makeFileID(start), sess.ToMesg(nil), makeActivity(end),
			[]proto.Message{record(start, false, 5000), record(start, true, 6000), record(end, false, 5000)}, nil)
		if err := again.AddOriginal(data, []activitytime.Window{{Start: start, End: end}}); err != nil {
			t.Fatal(err)
		}
		if data, err = again.Encode(); err != nil {
			t.Fatal(err)
		}
		marks := 0
		for _, m := range decodeTestFIT(t, data).Messages {
			if m.Num == typedef.MesgNumDeveloperDataId && fitimport.IsGeneratedApplication(mesgdef.NewDeveloperDataId(&m).ApplicationId) {
				marks++
			}
		}
		if marks != 1 {
			t.Fatalf("generator marks = %d", marks)
		}
	}
}

// The session power of a merged file follows the rule of every other average:
// recorded zeros count, records without power do not, and a recording of
// nothing but zeros has none.
func TestMergeFITFiles_SessionPower(t *testing.T) {
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	const none = basetype.Uint16Invalid
	for name, c := range map[string]struct {
		watts    []uint16
		avg, max uint16
	}{
		"freewheeling counts":      {[]uint16{200, 0, none, 101}, 100, 200},
		"zeros are no measurement": {[]uint16{0, 0, none, 0}, none, none},
	} {
		t.Run(name, func(t *testing.T) {
			end := base.Add(time.Duration(len(c.watts)) * time.Second)
			messages := []proto.Message{makeFileID(base)}
			for i, w := range c.watts {
				rec := mesgdef.NewRecord(nil)
				rec.Timestamp = base.Add(time.Duration(i) * time.Second)
				rec.HeartRate = 140
				rec.Power = w
				messages = append(messages, rec.ToMesg(nil))
			}
			target := encodeTestFIT(t, proto.V1, append(messages, makeSession(base, end, typedef.SportCycling), makeActivity(end)))
			other := mesgdef.NewRecord(nil)
			other.Timestamp = end
			other.HeartRate = 141
			source := encodeTestFIT(t, proto.V1, []proto.Message{
				makeFileID(end), other.ToMesg(nil), makeSession(end, end, typedef.SportCycling), makeActivity(end),
			})
			res, err := MergeFITFiles(target, source, nil, "src")
			if err != nil {
				t.Fatalf("MergeFITFiles: %v", err)
			}
			for _, m := range decodeTestFIT(t, res.Data).Messages {
				if m.Num != typedef.MesgNumSession {
					continue
				}
				if s := mesgdef.NewSession(&m); s.AvgPower != c.avg || s.MaxPower != c.max {
					t.Errorf("session power = %d avg, %d max, want %d, %d", s.AvgPower, s.MaxPower, c.avg, c.max)
				}
			}
		})
	}
}

// The merged file holds the foot pod power of the recording chosen for the
// power, whatever the order of the originals. Reading it again gives the merged
// result.
func TestFITRecordingKeepsChosenDeveloperPower(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Second)
	original := func(app byte, watts uint16) []byte {
		msgs := []proto.Message{makeFileID(start), makeDevDataID(0, append(make([]byte, 15), app)),
			makeFieldDesc(0, 0, model.DeveloperPowerField, "Watts", basetype.Uint16, 0), makeFieldDesc(0, 1, "Cadence", "", basetype.Uint8, 0)}
		for _, at := range []time.Time{start, end} {
			r := mesgdef.NewRecord(nil)
			r.Timestamp = at
			r.SetDeveloperFields(proto.DeveloperField{Num: 0, Value: proto.Uint16(watts)}, proto.DeveloperField{Num: 1, Value: proto.Uint8(90)})
			msgs = append(msgs, r.ToMesg(nil))
		}
		return encodeTestFIT(t, proto.V2, append(msgs, makeSession(start, end, typedef.SportRunning), makeActivity(end)))
	}
	record := func(at time.Time) proto.Message {
		r := mesgdef.NewRecord(nil)
		r.Timestamp, r.Power = at, 300
		return r.ToMesg(nil)
	}
	for name, c := range map[string]struct {
		chosen map[int]float64
		want   any
	}{
		"first original":  {map[int]float64{0: 200, 1: 200}, uint16(200)},
		"second original": {map[int]float64{0: 250, 1: 250}, uint16(250)},
		"no foot pod":     {nil, nil},
	} {
		out := NewFITRecording(makeFileID(start), makeSession(start, end, typedef.SportRunning), makeActivity(end),
			[]proto.Message{record(start), record(end)}, nil)
		out.SetDeveloperPower(c.chosen)
		for i, watts := range []uint16{200, 250} {
			if err := out.AddOriginal(original(byte(i+1), watts), []activitytime.Window{{Start: start, End: end}}); err != nil {
				t.Fatal(err)
			}
		}
		data, err := out.Encode()
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := fitimport.ParseFIT(bytes.NewReader(data), "merged.fit")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range parsed.Streams {
			if got := p.DeveloperFields[model.DeveloperPowerField]; got != c.want {
				t.Errorf("%s: foot pod power %v, want %v", name, got, c.want)
			}
			if p.DeveloperFields["Cadence"] == nil {
				t.Errorf("%s: other developer fields are missing", name)
			}
		}
	}
}
