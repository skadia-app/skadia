package importer

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The part the edited activities of these tests show.
var editedFrom, editedTo = ivStart.Add(10 * time.Minute), ivStart.Add(40 * time.Minute)

func (e *ivEnv) trim(id string) {
	e.t.Helper()
	var change database.TotalsChange
	err := e.db.WithActivityStreamsLock(e.ctx, id, func(tx pgx.Tx) (err error) {
		_, change, err = activityedit.RecordTrimTx(e.ctx, e.db, tx, activityedit.Trim{
			ActivityID: id, UserID: e.user, Start: &editedFrom, End: &editedTo,
		})
		return err
	})
	if err != nil {
		e.t.Fatalf("trim: %v", err)
	}
	if err := e.db.AfterTotalsChange(e.ctx, change); err != nil {
		e.t.Fatalf("after trim: %v", err)
	}
}

// editedState is what a repeated import must not change on an edited activity.
type editedState struct {
	Start, End                              time.Time
	Elapsed, Moving, Timer, MaxHR, Calories *int
	Distance, Gain, Loss, AvgSpeed, AvgHR   *float64
	TSS, MaxElevation                       *float64
	Points, TrackPoints                     int
	Zones                                   string
	FileHash                                *string
}

func (e *ivEnv) editedState(id string) string {
	e.t.Helper()
	var s editedState
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT a.started_at, a.ended_at, a.elapsed_time_s, a.moving_time_s, a.timer_time_s, a.max_heart_rate, a.total_calories,
			round(a.distance_m::numeric, 1)::float8, round(a.elevation_gain_m::numeric, 1)::float8, round(a.elevation_loss_m::numeric, 1)::float8,
			round(a.avg_speed_ms::numeric, 3)::float8, a.avg_heart_rate, a.tss, a.max_elevation_m,
			(SELECT count(*) FROM activity_streams s WHERE s.activity_id = a.id),
			COALESCE((SELECT point_count FROM activity_tracks t WHERE t.activity_id = a.id), 0),
			COALESCE((SELECT string_agg(zone_type || zone_index || ':' || seconds, ',' ORDER BY zone_type, zone_index)
				FROM activity_time_in_zone z WHERE z.activity_id = a.id), ''),
			a.file_hash
		FROM activities a WHERE a.id = $1`, id).Scan(
		&s.Start, &s.End, &s.Elapsed, &s.Moving, &s.Timer, &s.MaxHR, &s.Calories, &s.Distance, &s.Gain, &s.Loss, &s.AvgSpeed,
		&s.AvgHR, &s.TSS, &s.MaxElevation, &s.Points, &s.TrackPoints, &s.Zones, &s.FileHash); err != nil {
		e.t.Fatalf("read activity: %v", err)
	}
	show := func(v any) string {
		switch p := v.(type) {
		case *int:
			if p != nil {
				return fmt.Sprint(*p)
			}
		case *float64:
			if p != nil {
				return fmt.Sprint(*p)
			}
		case *string:
			if p != nil {
				return *p
			}
		}
		return "-"
	}
	return fmt.Sprintf("%s to %s, elapsed %s, moving %s, timer %s\ndistance %s, speed %s, gain %s, loss %s\nHR %s/%s, calories %s, load %s, highest %s\npoints %d, track %d, zones %q, file %s",
		s.Start.UTC().Format(time.TimeOnly), s.End.UTC().Format(time.TimeOnly), show(s.Elapsed), show(s.Moving), show(s.Timer),
		show(s.Distance), show(s.AvgSpeed), show(s.Gain), show(s.Loss),
		show(s.AvgHR), show(s.MaxHR), show(s.Calories), show(s.TSS), show(s.MaxElevation),
		s.Points, s.TrackPoints, s.Zones, show(s.FileHash))
}

// wholeRecording is the synthetic hike with values only the whole of it has.
func (e *ivEnv) wholeRecording(hash string) *model.ActivityData {
	data := e.hikeData(ivStart, ivReference(e.t, ivStart), 9000, hash)
	data.AvgHeartRate, data.MaxHeartRate, data.TotalCalories, data.TSS = 140, 190, 900, 120
	data.MaxElevationM, data.AvgCadence, data.AvgTemperatureC = 2500, 60, 12
	// One point every 5 seconds is enough here.
	data.Streams = slices.DeleteFunc(data.Streams, func(p model.StreamPoint) bool { return p.Time.Unix()%5 != 0 })
	data.TimeInZoneData = []model.TimeInZoneData{{ZoneType: "hr", ZoneIndex: 1, ZoneHigh: 150, Seconds: 3600}}
	for _, p := range data.Streams {
		data.TrackPoints = append(data.TrackPoints, model.TrackPoint{Lat: *p.Lat, Lng: *p.Lng})
	}
	return data
}

// otherRecording is the same hike recorded by another device: a richer file
// that begins and ends a little later.
func (e *ivEnv) otherRecording() *model.ActivityData {
	data := e.wholeRecording("other-recording")
	data.DistanceM = 9900
	for i := range data.Streams {
		data.Streams[i].HeartRate = new(int16(150))
		data.Streams[i].Cadence = new(int16(55))
	}
	return data
}

// editedActivity imports the hike and trims it. The values a user removed or a
// device never had are empty, as nothing else tells the values of the part.
func (e *ivEnv) editedActivity() string {
	e.t.Helper()
	e.setSwitch(false)
	id, _ := e.importNew(e.wholeRecording("recording"), "")
	e.trim(id)
	e.exec(`UPDATE activities SET avg_heart_rate = NULL, max_heart_rate = NULL, total_calories = NULL, tss = NULL,
		max_elevation_m = NULL WHERE id = $1`, id)
	e.exec(`DELETE FROM activity_time_in_zone WHERE activity_id = $1`, id)
	return id
}

var allStrategies = []ConflictStrategy{StrategySkip, StrategyEnrichMissing, StrategyReplaceAll}

func TestRepeatedImportKeepsTheEditedPart(t *testing.T) {
	for _, strategy := range allStrategies {
		for _, richer := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/richer=%v", strategy, richer), func(t *testing.T) {
				e := newIVEnv(t)
				id := e.editedActivity()
				if richer {
					// The parser reads more from the same file than before.
					e.exec(`UPDATE activity_streams SET altitude_m = NULL, speed_ms = NULL WHERE activity_id = $1`, id)
				}
				// The track of an earlier import holds the part already.
				before := e.editedState(id)
				again, status := e.importNew(e.wholeRecording("recording"), strategy)
				if again != id {
					t.Fatalf("a second activity was created")
				}
				if want := map[ConflictStrategy]string{StrategyReplaceAll: "replaced"}[strategy]; want != "" && status != want {
					t.Errorf("status %s, want %s", status, want)
				}
				// The cut track is written again by the import.
				if after := e.editedState(id); after != before {
					t.Errorf("the import changed the part:\n%s\n\nwant\n%s", after, before)
				}
			})
		}
	}
}

func TestOtherRecordingDoesNotReplaceTheEditedOne(t *testing.T) {
	for _, strategy := range allStrategies {
		t.Run(string(strategy), func(t *testing.T) {
			e := newIVEnv(t)
			id := e.editedActivity()
			e.exec(`UPDATE activities SET garmin_activity_id = 4711 WHERE id = $1`, id)
			before := e.editedState(id)
			data := e.otherRecording()
			data.Description = "Along the ridge"
			res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{
				SourcePlatform: "strava", ConflictStrategy: strategy, GarminActivityID: 4711, StravaActivityID: 815,
			})
			if err != nil {
				t.Fatal(err)
			}
			skips := strategy == StrategySkip
			if res.ActivityID != id || res.PostProcessRequired || res.EditsKept == skips || res.Status != "enriched" {
				t.Errorf("import = %+v", res)
			}
			if after := e.editedState(id); after != before {
				t.Errorf("the import changed the part:\n%s\n\nwant\n%s", after, before)
			}
			a, err := e.db.GetActivity(e.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if a.StravaActivityID == nil || *a.StravaActivityID != 815 || skips != (a.Description == nil) || a.ImportPendingHash != nil {
				t.Errorf("details after the import: strava %v, description %v, pending %v", a.StravaActivityID, a.Description, a.ImportPendingHash)
			}
			// The callers do not call it, but it must not write the other points either.
			if err := e.svc.PostProcess(e.ctx, e.user, id, data, "", "fit", "other.fit"); err == nil {
				t.Error("another recording was processed for the edited activity")
			}
			if after := e.editedState(id); after != before {
				t.Errorf("post-processing changed the part:\n%s", after)
			}
		})
	}
}

// A service lists values of the activity itself. They count for the part only if
// they cover the same time.
func TestListedValuesFillOnlyTheMatchingPart(t *testing.T) {
	for name, tc := range map[string]struct {
		start   time.Time
		elapsed int
		fills   bool
	}{
		"part":            {editedFrom.Add(20 * time.Second), 30 * 60, true},
		"whole recording": {ivStart, ivDurationS, false},
	} {
		for _, sameFile := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/same file=%v", name, sameFile), func(t *testing.T) {
				e := newIVEnv(t)
				id := e.editedActivity()
				e.exec(`UPDATE activities SET garmin_activity_id = 4711 WHERE id = $1`, id)
				data := e.wholeRecording("recording")
				if !sameFile {
					data = e.otherRecording()
				}
				data.Reported = &model.ReportedValues{
					StartedAt: tc.start, ElapsedTimeS: tc.elapsed, AvgHeartRate: 123, MaxHeartRate: 155, MaxElevationM: 1010, TSS: 33,
				}
				if _, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "strava", GarminActivityID: 4711}); err != nil {
					t.Fatal(err)
				}
				a, err := e.db.GetActivity(e.ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if filled := a.AvgHeartRate != nil && *a.AvgHeartRate == 123 && a.MaxHeartRate != nil && *a.MaxHeartRate == 155 &&
					a.MaxElevationM != nil && *a.MaxElevationM == 1010 && a.TSS != nil && *a.TSS == 33; filled != tc.fills {
					t.Errorf("heart rate %v/%v, highest %v, load %v, want the listed values = %v",
						a.AvgHeartRate, a.MaxHeartRate, a.MaxElevationM, a.TSS, tc.fills)
				}
				if !tc.fills && (a.AvgHeartRate != nil || a.TSS != nil || a.MaxElevationM != nil) {
					t.Errorf("values of the whole recording were added")
				}
			})
		}
	}
}

// The legs of a recording share one file, so one edited leg keeps it for all.
func TestOtherRecordingKeepsEditedMultisportLeg(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	run := func(hash string, strategy ConflictStrategy) *MultisportResult {
		t.Helper()
		legs := []*model.ActivityData{e.wholeRecording(""), e.wholeRecording("")}
		second := ivStart.Add(2 * time.Hour)
		for i := range legs[1].Streams {
			legs[1].Streams[i].Time = legs[1].Streams[i].Time.Add(2 * time.Hour)
		}
		legs[1].StartedAt, legs[1].EndedAt = second, second.Add(ivDurationS*time.Second)
		if hash != "recording" {
			legs[0], legs[0].FileHash = e.otherRecording(), ""
		}
		legs[1].SportType = "running"
		res, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, hash, "", "fit", "legs.fit", ImportMetadata{ConflictStrategy: strategy, GarminActivityID: 4711})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	parent := run("recording", "").ParentID
	legs, err := e.db.GetChildActivities(e.ctx, parent)
	if err != nil || len(legs) != 2 {
		t.Fatalf("legs = %d, %v", len(legs), err)
	}
	slices.SortFunc(legs, func(a, b model.Activity) int { return a.StartedAt.Compare(b.StartedAt) })
	e.trim(legs[0].ID)
	e.exec(`UPDATE activities SET avg_heart_rate = NULL, max_heart_rate = NULL, tss = NULL, max_elevation_m = NULL WHERE id = $1`, legs[0].ID)
	before := []string{e.editedState(legs[0].ID), e.editedState(legs[1].ID)}

	res := run("other", StrategyReplaceAll)
	if res.ParentID != parent || !res.EditsKept || res.Status == "replaced" {
		t.Errorf("import = %+v, want the recording kept", res)
	}
	for i, leg := range legs {
		if after := e.editedState(leg.ID); after != before[i] {
			t.Errorf("leg %d changed:\n%s\n\nwant\n%s", i+1, after, before[i])
		}
	}
	a, err := e.db.GetActivity(e.ctx, parent)
	if err != nil || a.ImportPendingHash != nil || a.FileHash == nil || *a.FileHash != "recording" {
		t.Errorf("recording after the import: %+v, %v", a, err)
	}

	// The same file can still be imported again.
	if again := run("recording", StrategyReplaceAll); again.EditsKept || again.Status != "replaced" {
		t.Errorf("same recording = %+v, want it replaced", again)
	}
	if after := e.editedState(legs[0].ID); after != before[0] {
		t.Errorf("the same recording changed the leg:\n%s\n\nwant\n%s", after, before[0])
	}
}

// A process can end between the replacement and its evaluation. The next import
// finishes it, whatever is chosen for existing activities.
func TestInterruptedImportOfAnEditedActivityIsFinished(t *testing.T) {
	e := newIVEnv(t)
	id := e.editedActivity()
	before := e.editedState(id)
	res, err := e.svc.ProcessActivity(e.ctx, e.user, e.wholeRecording("recording"), nil, ImportMetadata{SourcePlatform: "webui", ConflictStrategy: StrategyReplaceAll})
	if err != nil || !res.ShouldPostProcess() {
		t.Fatalf("import = %+v, %v", res, err)
	}
	if a, err := e.db.GetActivity(e.ctx, id); err != nil || a.ImportPendingHash == nil {
		t.Fatalf("the import is not marked as unfinished: %v", err)
	}
	if again, _ := e.importNew(e.wholeRecording("recording"), StrategySkip); again != id {
		t.Fatalf("import of %s, want %s", again, id)
	}
	if after := e.editedState(id); after != before {
		t.Errorf("the finished import changed the part:\n%s\n\nwant\n%s", after, before)
	}
	if a, err := e.db.GetActivity(e.ctx, id); err != nil || a.ImportPendingHash != nil {
		t.Errorf("the import is still unfinished: %v", err)
	}
}

// Stored edits that cannot be applied to the file: one that cannot be read, and
// one without points in it.
var unusableEdits = map[string]string{
	"unreadable": `{}`,
	"no points":  `{"trim_start": "2033-01-01T10:00:00Z", "trim_end": "2033-01-01T11:00:00Z"}`,
}

func TestImportWithUnusableEdit(t *testing.T) {
	for name, edit := range unusableEdits {
		t.Run(name, func(t *testing.T) {
			e := newIVEnv(t)
			id := e.editedActivity()
			e.exec(`UPDATE activity_edits SET edit_data = $2 WHERE activity_id = $1`, id, edit)
			before := e.editedState(id)
			data := e.wholeRecording("recording")
			data.Description = "Along the ridge"
			if again, _ := e.importNew(data, StrategyEnrichMissing); again != id {
				t.Fatalf("import of %s, want %s", again, id)
			}
			if a, err := e.db.GetActivity(e.ctx, id); err != nil || a.Description == nil {
				t.Errorf("the description was not added: %v", err)
			}
			if _, err := e.db.SettleReportedSport(e.ctx, e.user, id, map[string]any{"activity_id": id}, &database.SportCorrection{SportType: "walking"}); err != nil {
				t.Errorf("correct the sport: %v", err)
			}
			if _, err := e.svc.ProcessActivity(e.ctx, e.user, e.wholeRecording("recording"), nil, ImportMetadata{SourcePlatform: "webui", ConflictStrategy: StrategyReplaceAll}); err == nil {
				t.Error("the recording was replaced although its part is unknown")
			}
			if after := e.editedState(id); after != before {
				t.Errorf("the import changed the part:\n%s\n\nwant\n%s", after, before)
			}
		})
	}
}

// A leg that cannot be cut must not stop the import after others were written.
func TestMultisportImportWithUnusableEdit(t *testing.T) {
	for name, edit := range unusableEdits {
		t.Run(name, func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			run := func(strategy ConflictStrategy) (*MultisportResult, error) {
				first, second := e.wholeRecording(""), e.wholeRecording("")
				later := ivStart.Add(2 * time.Hour)
				for i := range second.Streams {
					second.Streams[i].Time = second.Streams[i].Time.Add(2 * time.Hour)
				}
				second.StartedAt, second.EndedAt, second.SportType = later, later.Add(ivDurationS*time.Second), "running"
				return e.svc.ProcessMultisport(e.ctx, e.user, []*model.ActivityData{first, second}, nil, "recording", "", "fit", "legs.fit", ImportMetadata{ConflictStrategy: strategy})
			}
			res, err := run("")
			if err != nil || len(res.Children) != 2 {
				t.Fatalf("import = %+v, %v", res, err)
			}
			first, second := res.Children[0].ActivityID, res.Children[1].ActivityID
			e.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, 'trim', $3)`, second, e.user, edit)
			before := e.editedState(first) + e.editedState(second)
			if _, err := run(StrategyEnrichMissing); err != nil {
				t.Errorf("import that adds missing details: %v", err)
			}
			revision := func() (rev int64) {
				t.Helper()
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT streams_rev FROM activities WHERE id = $1`, first).Scan(&rev); err != nil {
					t.Fatal(err)
				}
				return rev
			}
			written := revision()
			if _, err := run(StrategyReplaceAll); err == nil {
				t.Error("the leg was replaced although its part is unknown")
			}
			if now := revision(); now != written {
				t.Error("the first leg was written before the import failed")
			}
			var unavailable []string
			if err := e.db.Pool.QueryRow(e.ctx, `SELECT rule_unavailable_sources FROM activities WHERE id = $1`, res.ParentID).Scan(&unavailable); err != nil || slices.Contains(unavailable, "totals") {
				t.Errorf("the totals of the recording stay unavailable: %v, %v", unavailable, err)
			}
			if after := e.editedState(first) + e.editedState(second); after != before {
				t.Errorf("the import changed the legs:\n%s\n\nwant\n%s", after, before)
			}
			if a, err := e.db.GetActivity(e.ctx, first); err != nil || a.ImportPendingHash != nil {
				t.Errorf("the first leg is unfinished: %v", err)
			}
		})
	}
}

// A corrected sport also decides what counts as moving in a part.
func TestCorrectedSportSetsMovingTimeOfThePart(t *testing.T) {
	for _, withFile := range []bool{true, false} {
		t.Run(fmt.Sprintf("file=%v", withFile), func(t *testing.T) {
			e := newIVEnv(t)
			id := e.editedActivity()
			before := e.cols(id).MovingS
			if before == nil || *before > 1600 {
				t.Fatalf("moving time counts the stop of 5 minutes:\n%s", e.editedState(id))
			}
			correction := &database.SportCorrection{SportType: "strength_training"}
			if withFile {
				correction.Recording = e.wholeRecording("recording")
			}
			if changed, err := e.db.SettleReportedSport(e.ctx, e.user, id, map[string]any{"activity_id": id}, correction); err != nil || !changed {
				t.Fatalf("correction = %v, %v", changed, err)
			}
			if got := e.cols(id).MovingS; got == nil || *got != 1800 {
				t.Errorf("moving time of the part is not 1800 s:\n%s", e.editedState(id))
			}
		})
	}
}

func TestRestoreFunctionsKeepTheEditedPart(t *testing.T) {
	for _, other := range []bool{false, true} {
		t.Run(fmt.Sprintf("other=%v", other), func(t *testing.T) {
			e := newIVEnv(t)
			id := e.editedActivity()
			data := func() *model.ActivityData {
				if other {
					return e.otherRecording()
				}
				return e.wholeRecording("recording")
			}
			before := e.editedState(id)
			if _, err := EnrichActivity(e.ctx, e.db, id, data()); err != nil {
				t.Fatal(err)
			}
			if after := e.editedState(id); after != before {
				t.Errorf("enriching changed the part:\n%s\n\nwant\n%s", after, before)
			}
			if err := RestoreActivity(e.ctx, e.db, e.user, id, data()); err != nil {
				t.Fatal(err)
			}
			if after := e.editedState(id); after != before {
				t.Errorf("replacing changed the part:\n%s\n\nwant\n%s", after, before)
			}
			if info, err := e.db.GetActivityReprocessInfo(e.ctx, id); err != nil || info == nil || info.ImportPending || info.TotalsUnavailable {
				t.Fatalf("restore left edited activity unavailable: %+v, %v", info, err)
			}
		})
	}
}

// The zones of the whole recording cannot be cut. Those the activity has stay.
func TestReplacementKeepsZonesOfTheEditedActivity(t *testing.T) {
	e := newIVEnv(t)
	id := e.editedActivity()
	zones := []model.TimeInZoneData{{ZoneType: "hr", ZoneIndex: 2, ZoneHigh: 160, Seconds: 700}}
	d := &model.ActivityData{TimeInZoneData: zones}
	if _, err := e.db.ReplaceRecordingRows(e.ctx, e.user, id, d, d, database.RecordingRows{Details: true}); err != nil {
		t.Fatal(err)
	}
	before := e.editedState(id)
	e.importNew(e.wholeRecording("recording"), StrategyReplaceAll)
	if after := e.editedState(id); after != before {
		t.Errorf("activity after the replacement:\n%s\n\nwant\n%s", after, before)
	}
}
