package importer

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func sampleRecording(n int) *model.ActivityData {
	d := &model.ActivityData{
		SportType: "cycling", FileFormat: "fit", StartedAt: ivStart, EndedAt: ivStart.Add(100 * time.Second), ElapsedTimeS: 100,
		Streams: make([]model.StreamPoint, n),
	}
	for i := range d.Streams {
		d.Streams[i].Time = ivStart.Add(time.Duration(i) * 100 * time.Second / time.Duration(n-1))
	}
	return d
}

func importPair(t *testing.T, old, next *model.ActivityData, want bool) {
	t.Helper()
	importOverStored(t, old, next, "first", "second", want)
}

// Seed the stored side of the boundary cases without running enrichment
// for each fixture. The second file goes through the full import.
func importOverStored(t *testing.T, old, next *model.ActivityData, first, second string, want bool) {
	t.Helper()
	e := finishEnv(t, "local", 0)
	meta := ImportMetadata{ConflictStrategy: StrategyEnrichMissing, StravaActivityID: 45678}
	old.FileHash = finishHash(first)
	a, err := e.db.InsertActivity(e.ctx, e.user, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.SetActivityStravaID(e.ctx, e.user, a.ID, meta.StravaActivityID, false); err != nil {
		t.Fatal(err)
	}
	if err := e.db.InsertStreams(e.ctx, a.ID, old.Streams); err != nil {
		t.Fatal(err)
	}
	if len(old.TrackPoints) > 0 {
		if err := e.db.InsertTrack(e.ctx, a.ID, old.TrackPoints); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.db.ReplaceRecordingRows(e.ctx, e.user, a.ID, old, old, database.AllRecordingRows()); err != nil {
		t.Fatal(err)
	}
	file, err := e.original(first)(e.ctx, a.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.LinkActivityOriginalFile(e.ctx, a.ID, file.ID, "fit", "ride.fit"); err != nil {
		t.Fatal(err)
	}
	e.checkReplacement(a.ID, next, first, second, meta, want)
}

func importRecordings(t *testing.T, old, next *model.ActivityData, first, second string, meta ImportMetadata, want bool) {
	t.Helper()
	e := finishEnv(t, "local", 0)
	meta.StravaActivityID = 45678
	a := e.finishRecording(old, first, ImportMetadata{StravaActivityID: meta.StravaActivityID})
	e.checkReplacement(a.ActivityID, next, first, second, meta, want)
}

func (e *ivEnv) finishRecording(data *model.ActivityData, body string, meta ImportMetadata) *ActivityResult {
	e.t.Helper()
	meta.SaveOriginal = RecordingStore(e.svc.ShadowFS, e.user, "ride."+data.FileFormat, finishHash(body), []byte(body), ActivitySchemaTagsInputFromData(data.FileFormat, "upload", data))
	result, err := e.svc.FinishActivity(e.ctx, e.user, data, []byte(body), data.FileFormat, "ride."+data.FileFormat, meta)
	if err != nil {
		e.t.Fatal(err)
	}
	return result
}

func (e *ivEnv) checkReplacement(id string, next *model.ActivityData, first, second string, meta ImportMetadata, want bool) {
	e.t.Helper()
	b := e.finishRecording(next, second, meta)
	if id != b.ActivityID || b.RecordingReplaced != want || b.ShouldPostProcess() != want {
		e.t.Fatalf("same activity = %v, recording replaced = %v, processed = %v, want replacement = %v", id == b.ActivityID, b.RecordingReplaced, b.ShouldPostProcess(), want)
	}
	body := first
	if want {
		body = second
	}
	e.assertOriginal(body)
}

func TestImportPreservesHeartRate(t *testing.T) {
	old, next := sampleRecording(10), sampleRecording(10)
	for i := range old.Streams {
		old.Streams[i].HeartRate = new(int16(132))
		next.Streams[i].Cadence = new(int16(78))
		next.Streams[i].TemperatureC = new(int16(20))
	}
	importRecordings(t, old, next, "first", "second", ImportMetadata{ConflictStrategy: StrategyEnrichMissing}, false)
}

func TestImportReplacementStrategies(t *testing.T) {
	for _, tc := range []struct {
		name     string
		strategy ConflictStrategy
		summary  bool
		replace  bool
	}{
		{"skip_better", StrategySkip, false, false},
		{"replace_poorer", StrategyReplaceAll, false, true},
		{"keep_file_over_summary", StrategyReplaceAll, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := withHeartRate(10), sampleRecording(10)
			if tc.strategy == StrategySkip {
				old, next = next, old
			}
			if tc.summary {
				next.Streams = nil
			}
			importRecordings(t, old, next, "first", "second", ImportMetadata{ConflictStrategy: tc.strategy, SummaryOnly: tc.summary}, tc.replace)
		})
	}
}

func TestImportRechecksMeasurementsAfterStorage(t *testing.T) {
	e := finishEnv(t, "local", 0)
	meta := ImportMetadata{StravaActivityID: 45678, ConflictStrategy: StrategyEnrichMissing, SaveOriginal: e.original("first")}
	if _, err := e.svc.FinishActivity(e.ctx, e.user, sampleRecording(10), []byte("first"), "fit", "ride.fit", meta); err != nil {
		t.Fatal(err)
	}
	stored := false
	meta.SaveOriginal = func(ctx context.Context, owner, old string) (shadowfs.FileRecord, error) {
		rec, err := e.original("second")(ctx, owner, old)
		if err == nil {
			// A new measurement arrived after the first comparison.
			stored = true
			err = e.db.InsertStreams(ctx, owner, []model.StreamPoint{{Time: ivStart.Add(time.Second), Cadence: new(int16(75))}})
		}
		return rec, err
	}
	result, err := e.svc.FinishActivity(e.ctx, e.user, withHeartRate(10), []byte("second"), "fit", "ride.fit", meta)
	if err != nil || !stored || result.RecordingReplaced || result.ShouldPostProcess() {
		t.Fatalf("changed coverage during storage: stored=%v result=%+v error=%v", stored, result, err)
	}
	e.assertOriginal("first")
}

func withHeartRate(n int) *model.ActivityData {
	d := sampleRecording(n)
	for i := range d.Streams {
		d.Streams[i].HeartRate = new(int16(132))
	}
	return d
}

func TestImportCoverageThresholds(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		before, after, extra int
		want                 bool
	}{
		{"single", 0, 1, 0, false}, {"below_tenth", 0, 9, 0, false}, {"tenth", 0, 10, 0, true}, {"above_tenth", 0, 11, 0, true},
		{"below_nine_tenths", 100, 89, 10, false}, {"nine_tenths", 100, 90, 10, true}, {"above_nine_tenths", 100, 91, 10, true},
		{"sparse_lost", 1, 0, 10, false}, {"sparse_kept", 1, 1, 10, true}, {"more_samples_only", 1, 100, 0, false},
		{"relative_limit", 50, 45, 10, true}, {"relative_loss", 50, 44, 10, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := sampleRecording(100), sampleRecording(100)
			for i := range tc.before {
				old.Streams[i].HeartRate = new(int16(130))
			}
			for i := range tc.after {
				next.Streams[i].HeartRate = new(int16(130))
			}
			for i := range tc.extra {
				next.Streams[i].TemperatureC = new(int16(0))
			}
			importPair(t, old, next, tc.want)
		})
	}
	t.Run("coarser_indoor", func(t *testing.T) {
		old, next := withHeartRate(100), withHeartRate(10)
		old.IsIndoor, next.IsIndoor = true, true
		next.Streams[9].HeartRate = nil
		next.Streams[1].PowerW = new(int16(200))
		importPair(t, old, next, true)
	})
	t.Run("zero_power_and_cadence", func(t *testing.T) {
		old, next := withHeartRate(10), withHeartRate(10)
		for i := range next.Streams {
			p := &next.Streams[i]
			p.Cadence, p.PowerW = new(int16(0)), new(int16(0))
			p.DeveloperFields = map[string]any{model.DeveloperPowerField: 0}
		}
		importPair(t, old, next, false)
	})
	t.Run("stored_zeros_and_technical_fields", func(t *testing.T) {
		old, next := sampleRecording(10), withHeartRate(10)
		for i := range old.Streams {
			p := &old.Streams[i]
			p.Cadence, p.PowerW = new(int16(0)), new(int16(0))
			p.DeveloperFields = map[string]any{model.DeveloperPowerField: 0, "radar_total": 15}
			for _, f := range activityutil.StreamScalars() {
				if f.Present != nil {
					continue
				}
				v := reflect.ValueOf(p).Elem().FieldByName(f.Field)
				v.Set(reflect.New(v.Type().Elem()))
			}
		}
		importPair(t, old, next, true)
	})
	t.Run("other_developer_key", func(t *testing.T) {
		old, next := sampleRecording(10), withHeartRate(10)
		for i := range old.Streams {
			old.Streams[i].DeveloperFields = map[string]any{"first": 0}
			next.Streams[i].DeveloperFields = map[string]any{"second": 1}
		}
		importPair(t, old, next, false)
	})
	t.Run("duplicate_points_collapse", func(t *testing.T) {
		old, next := sampleRecording(100), sampleRecording(100)
		for i := range 9 {
			next.Streams[i].HeartRate = new(int16(123))
		}
		next.Streams = append([]model.StreamPoint{next.Streams[0], next.Streams[0]}, next.Streams...)
		importPair(t, old, next, false)
	})
	t.Run("track_only", func(t *testing.T) {
		old := sampleRecording(0)
		old.HasGPS = true
		old.TrackPoints = []model.TrackPoint{{Lat: 5, Lng: -2}, {Lat: 5.001, Lng: -2}}
		importPair(t, old, withHeartRate(10), false)
	})
	t.Run("track_without_samples", func(t *testing.T) {
		next := sampleRecording(0)
		next.HasGPS = true
		next.TrackPoints = []model.TrackPoint{{Lat: 5, Lng: -2}, {Lat: 5.001, Lng: -2}}
		importPair(t, sampleRecording(10), next, false)
	})
}

func TestImportTimeOverlap(t *testing.T) {
	for _, tc := range []struct {
		name       string
		start, end int
		want       bool
	}{
		{"short", 0, 97, false}, {"limit", 0, 98, true}, {"longer", 0, 99, true}, {"shifted", 3, 103, false},
		{"both_edges", 1, 99, true}, {"earlier", -10, 97, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := withHeartRate(3)
			d.StartedAt = ivStart.Add(time.Duration(tc.start) * time.Second)
			d.ElapsedTimeS = tc.end - tc.start
			d.EndedAt = d.StartedAt.Add(time.Duration(d.ElapsedTimeS) * time.Second)
			for i := range d.Streams {
				d.Streams[i].Time = d.StartedAt.Add(time.Duration(i) * time.Duration(d.ElapsedTimeS) * time.Second / 2)
			}
			importPair(t, sampleRecording(100), d, tc.want)
		})
	}
}

func TestImportTrackTimeOverlap(t *testing.T) {
	for _, end := range []int{9, 97, 98, 99} {
		t.Run(fmt.Sprintf("%d_seconds", end), func(t *testing.T) {
			old := sampleRecording(0)
			old.HasGPS = true
			old.TrackPoints = []model.TrackPoint{{Lat: 5, Lng: -2}, {Lat: 5.001, Lng: -2}}
			next := withHeartRate(10)
			next.HasGPS = true
			for i := range next.Streams {
				point := &next.Streams[i]
				point.Time = ivStart.Add(time.Duration(i*end) * time.Second / 9)
				point.Lat, point.Lng = new(5.0+float64(i)/9000), new(-2.0)
				next.TrackPoints = append(next.TrackPoints, model.TrackPoint{Lat: *point.Lat, Lng: *point.Lng})
			}
			// Only the very short sample series claims a full session.
			if end != 9 {
				next.ElapsedTimeS = end
				next.EndedAt = rideAt(end)
			}
			importPair(t, old, next, end >= 98)
		})
	}
}

func sampleLaps(ends ...int) []model.LapRecord {
	var laps []model.LapRecord
	start := ivStart
	for i, s := range ends {
		end := ivStart.Add(time.Duration(s) * time.Second)
		laps = append(laps, model.LapRecord{ID: uuid.NewString(), MessageIndex: i, StartTime: start, EndTime: end, TotalElapsedTimeS: end.Sub(start).Seconds()})
		start = end
	}
	return laps
}

func TestImportLapBoundaries(t *testing.T) {
	t.Run("storage_precision", func(t *testing.T) {
		old, next := sampleRecording(10), withHeartRate(10)
		old.Laps, next.Laps = sampleLaps(50, 100), sampleLaps(55, 100)
		next.Laps[0].EndTime = next.Laps[0].EndTime.Add(time.Nanosecond)
		next.Laps[1].StartTime = next.Laps[0].EndTime
		importPair(t, old, next, true)
	})
	for _, tc := range []struct {
		name      string
		old, next []int
		want      bool
	}{
		{"one", []int{100}, nil, true}, {"none", []int{50, 100}, nil, false},
		{"early_limit", []int{50, 100}, []int{45, 100}, true},
		{"early", []int{50, 100}, []int{44, 100}, false}, {"late", []int{50, 100}, []int{56, 100}, false},
		{"inside", []int{50, 100}, []int{54, 100}, true}, {"extra", []int{50, 100}, []int{25, 50, 100}, true},
		{"intervals_against_distance", []int{2, 4, 6, 8, 52, 54, 56, 100}, []int{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}, false},
		{"no_reuse", []int{30, 32, 100}, []int{31, 60, 100}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := sampleRecording(10), withHeartRate(10)
			old.Laps, next.Laps = sampleLaps(tc.old...), sampleLaps(tc.next...)
			importPair(t, old, next, tc.want)
		})
	}
}

func TestImportRecordedRows(t *testing.T) {
	groups := []struct {
		name string
		add  func(*model.ActivityData)
	}{
		{"lengths", func(d *model.ActivityData) { d.Lengths = append(d.Lengths, model.LengthRecord{StartTime: ivStart}) }},
		{"sets", func(d *model.ActivityData) { d.Sets = append(d.Sets, model.SetRecord{StartTime: &ivStart}) }},
		{"jumps", func(d *model.ActivityData) { d.Jumps = append(d.Jumps, model.JumpRecord{Timestamp: ivStart}) }},
		{"segments", func(d *model.ActivityData) {
			d.SegmentLaps = append(d.SegmentLaps, model.SegmentLapRecord{ID: uuid.NewString(), StartTime: &ivStart})
		}},
		{"dive_gases", func(d *model.ActivityData) { d.DiveGases = append(d.DiveGases, model.DiveGas{OxygenPct: 21}) }},
		{"rr", func(d *model.ActivityData) { d.RRIntervals = append(d.RRIntervals, 750) }},
		{"hr_data", func(d *model.ActivityData) {
			d.HrData = append(d.HrData, model.HrDataRecord{Timestamp: ivStart, FilteredBpm: []int16{120}})
		}},
		{"zones", func(d *model.ActivityData) {
			d.TimeInZoneData = append(d.TimeInZoneData, model.TimeInZoneData{ZoneType: "hr", ZoneIndex: len(d.TimeInZoneData), Seconds: 30})
		}},
	}
	// Keep the other groups intact so each omission is the only obstacle.
	fill := func(d *model.ActivityData, omit string, remaining int) {
		for _, group := range groups {
			n := 2
			if group.name == omit {
				n = remaining
			}
			for range n {
				group.add(d)
			}
		}
	}
	e := finishEnv(t, "local", 0)
	meta := ImportMetadata{StravaActivityID: 45678, ConflictStrategy: StrategyEnrichMissing}
	old := sampleRecording(10)
	fill(old, "", 0)
	id := e.finishRecording(old, "first", meta).ActivityID
	for _, group := range groups {
		for n := range 2 {
			next := withHeartRate(10)
			fill(next, group.name, n)
			e.checkReplacement(id, next, "first", fmt.Sprintf("%s-%d", group.name, n), meta, false)
		}
	}
	next := withHeartRate(10)
	fill(next, "", 0)
	e.checkReplacement(id, next, "first", "complete", meta, true)
	t.Run("dive_settings", func(t *testing.T) {
		old := sampleRecording(10)
		old.DiveSettings = &model.DiveSettings{GfHigh: 85}
		importPair(t, old, withHeartRate(10), false)
	})
	t.Run("zone_parents_and_duplicates", func(t *testing.T) {
		old, next := recordingWithZones(1), recordingWithZones(1)
		old.Streams, next.Streams = sampleRecording(10).Streams, withHeartRate(10).Streams
		next.SegmentLapTimeInZones = nil
		next.LapTimeInZones[uuid.NewString()] = next.TimeInZoneData
		next.TimeInZoneData = append(next.TimeInZoneData, next.TimeInZoneData[0])
		importPair(t, old, next, false)
	})
	t.Run("optional_groups", func(t *testing.T) {
		old := sampleRecording(10)
		old.Sensors = []model.SensorRecord{{DeviceIndex: 1}}
		old.DeveloperApps = []model.DeveloperAppRecord{{ApplicationID: make([]byte, 16)}}
		old.Events = []model.EventRecord{{Timestamp: ivStart, Event: 3}}
		old.ClimbProEvents = []model.ClimbProEventRecord{{Timestamp: ivStart}}
		old.Splits = []model.SplitRecord{{}}
		old.SplitSummaries = []model.SplitSummaryRecord{{}}
		importPair(t, old, withHeartRate(10), true)
	})
}
