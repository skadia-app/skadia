package handler

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// footPodPoints returns one point per second. A negative value stands for none.
func footPodPoints(start time.Time, n int, watch, pod func(i int) int) []model.StreamPoint {
	points := make([]model.StreamPoint, n)
	for i := range points {
		points[i].Time = start.Add(time.Duration(i) * time.Second)
		if w := watch(i); w >= 0 {
			points[i].PowerW = new(int16(w))
		}
		if w := pod(i); w >= 0 {
			points[i].DeveloperFields = map[string]any{model.DeveloperPowerField: float64(w)}
		}
	}
	return points
}

func constantWatts(w int) func(int) int { return func(int) int { return w } }

// The background job replaces the power totals of the watch by those of the
// channel that applies, for the activity within its window and for all laps.
func TestStreamRecompute_FootPodPower(t *testing.T) {
	f := newEditWindowFixture(t)
	const seconds = 240
	for name, c := range map[string]struct {
		sport    string
		pod      int
		podFrom  int
		windowS  int
		activity int
		laps     []int
	}{
		"foot pod wins on foot": {"running", 200, 0, seconds, 225, []int{200, 250}},
		"trimmed":               {"running", 200, 0, seconds / 2, 200, []int{200, 250}},
		// The part that is left has no foot pod, so the watch counts for all laps.
		"foot pod outside the trim":   {"running", 200, seconds / 2, seconds / 2, 300, []int{300, 300}},
		"device wins in other sports": {"cycling", 200, 0, seconds, 300, []int{300, 300}},
		"without a foot pod":          {"running", -1, 0, seconds, 111, []int{111, 111}},
	} {
		t.Run(name, func(t *testing.T) {
			id := uuid.NewString()
			end := editWindowBase.Add(time.Duration(c.windowS)*time.Second - time.Second)
			if _, err := f.pool.Exec(t.Context(), `
				INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elapsed_time_s, avg_heart_rate,
				                        avg_power_w, max_power_w, normalized_power_w)
				VALUES ($1, $2, $3, $4, $5, $6, 100, 111, 111, 111)`,
				id, f.userID, c.sport, editWindowBase, end, c.windowS); err != nil {
				t.Fatal(err)
			}
			pod := func(i int) int {
				if c.pod < 0 || i < c.podFrom {
					return -1
				}
				return c.pod + i/(seconds/2)*50
			}
			if err := f.h.DB.InsertStreams(t.Context(), id, footPodPoints(editWindowBase, seconds, constantWatts(300), pod)); err != nil {
				t.Fatal(err)
			}
			laps := make([]model.LapRecord, 2)
			for i := range laps {
				start := editWindowBase.Add(time.Duration(i*seconds/2) * time.Second)
				laps[i] = model.LapRecord{ID: uuid.NewString(), MessageIndex: i, StartTime: start, EndTime: start.Add(seconds / 2 * time.Second),
					AvgPowerW: 111, MaxPowerW: 111, NormalizedPowerW: 111}
			}
			if _, err := f.h.DB.ReplaceRecordingRows(t.Context(), f.userID, id, &model.ActivityData{Laps: laps}, &model.ActivityData{}, database.RecordingRows{Details: true}); err != nil {
				t.Fatal(err)
			}
			if c.windowS < seconds {
				if _, err := f.pool.Exec(t.Context(), `
					INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
					VALUES ($1, $2, 'trim', jsonb_build_object('trim_start', $3::text, 'trim_end', $4::text))`,
					id, f.userID, editWindowBase.Format(time.RFC3339), end.Format(time.RFC3339)); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := f.h.recomputeStreamDerived(t.Context(), database.DerivedRecomputeItem{ActivityID: id}, f.userID); err != nil {
				t.Fatal(err)
			}
			act, err := f.h.DB.GetActivity(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if got := *act.AvgPowerW; got != float64(c.activity) {
				t.Errorf("average power = %v, want %d", got, c.activity)
			}
			var efficiency *float64
			if err := f.pool.QueryRow(t.Context(), `SELECT efficiency_factor::float8 FROM activities WHERE id = $1`, id).Scan(&efficiency); err != nil {
				t.Fatal(err)
			}
			if c.pod >= 0 && (efficiency == nil || math.Abs(*efficiency-float64(c.activity)/100) > 1e-6) {
				t.Errorf("efficiency factor = %v, want %v", efficiency, float64(c.activity)/100)
			}
			stored, err := f.h.DB.GetLaps(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range c.laps {
				if l := stored[i]; *l.AvgPowerW != want || *l.MaxPowerW != want || *l.NormalizedPowerW != want {
					t.Errorf("lap %d = %d, %d, %d W, want %d", i, *l.AvgPowerW, *l.MaxPowerW, *l.NormalizedPowerW, want)
				}
			}
		})
	}
}

// Whoever picks a recording as the source of the power gets both of its
// channels.
func TestFusionMergeStreamPower(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	at := time.Now().UTC().Truncate(time.Second).Add(time.Minute) // within the source activities
	const none = -1
	for name, c := range map[string]struct {
		watch, pod int
		want       string
	}{
		"foot pod only": {none, 200, "<nil> 200"},
		"both channels": {310, 200, "310 200"},
		"watch only":    {310, none, "310 <nil>"},
		"no power":      {none, none, "<nil> <nil>"},
	} {
		t.Run(name, func(t *testing.T) {
			sourceID := insertMinimalActivity(t, db, insertTestUser(t, pool))
			insertStreams(t, db, sourceID, footPodPoints(at, 1, constantWatts(c.watch), constantWatts(c.pod)))
			var watch *int16
			var pod *float64
			if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
				temp, err := createTempMergedStreams(t.Context(), tx)
				if err != nil {
					return err
				}
				if err := insertUnifiedTimelineInto(t.Context(), tx, temp, uuid.NewString(), []string{sourceID}); err != nil {
					return err
				}
				if err := fusionMergeStreamColumn(t.Context(), tx, temp, sourceID, "power_w"); err != nil {
					return err
				}
				return tx.QueryRow(t.Context(), `SELECT power_w, `+database.DeveloperPowerSQL+` FROM `+temp).Scan(&watch, &pod)
			}); err != nil {
				t.Fatal(err)
			}
			got := "<nil>"
			if watch != nil {
				got = fmt.Sprint(*watch)
			}
			if pod == nil {
				got += " <nil>"
			} else {
				got += fmt.Sprintf(" %v", *pod)
			}
			if got != c.want {
				t.Errorf("power = %s, want %s", got, c.want)
			}
		})
	}
}

// Recordings whose only power comes from a foot pod are part of the power
// analysis.
func TestForEachPowerStream_FootPod(t *testing.T) {
	f := newEditWindowFixture(t)
	id := uuid.NewString()
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elapsed_time_s)
		VALUES ($1, $2, 'running', $3, $4, 2)`, id, f.userID, editWindowBase, editWindowBase.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := f.h.DB.InsertStreams(t.Context(), id, footPodPoints(editWindowBase, 3, constantWatts(-1), constantWatts(200))); err != nil {
		t.Fatal(err)
	}
	var got []int16
	if err := f.h.DB.ForEachPowerStream(t.Context(), f.userID, editWindowBase.Add(-time.Hour), editWindowBase.Add(time.Hour), "running",
		func(stream []model.StreamPointLight) {
			for _, p := range stream {
				got = append(got, *p.PowerW)
			}
		}); err != nil {
		t.Fatal(err)
	}
	if want := []int16{200, 200, 200}; !slices.Equal(got, want) {
		t.Errorf("power = %v, want %v", got, want)
	}
}

// footPodFIT encodes a run of n seconds with 300 W from the watch and 200 W from
// a foot pod that stops after podS seconds.
func footPodFIT(t *testing.T, n, podS int) []byte {
	t.Helper()
	app := mesgdef.NewDeveloperDataId(nil)
	app.DeveloperDataIndex, app.ApplicationId = 0, []byte("synthetic-sensor")
	field := mesgdef.NewFieldDescription(nil)
	field.DeveloperDataIndex, field.FieldDefinitionNumber = 0, 0
	field.FieldName, field.Units, field.FitBaseTypeId = []string{model.DeveloperPowerField}, []string{"Watts"}, basetype.Uint16
	file := mesgdef.NewFileId(nil)
	file.Type, file.Manufacturer, file.TimeCreated = typedef.FileActivity, typedef.ManufacturerDevelopment, editWindowBase
	messages := []proto.Message{file.ToMesg(nil), app.ToMesg(nil), field.ToMesg(nil)}
	for i := range n {
		r := mesgdef.NewRecord(nil)
		r.Timestamp, r.Power, r.HeartRate = editWindowBase.Add(time.Duration(i)*time.Second), 300, 100
		r.SetDistanceScaled(float64(i) * 3)
		if i < podS {
			r.SetDeveloperFields(proto.DeveloperField{Value: proto.Uint16(200)})
		}
		messages = append(messages, r.ToMesg(nil))
	}
	end := editWindowBase.Add(time.Duration(n-1) * time.Second)
	session := mesgdef.NewSession(nil)
	session.StartTime, session.Timestamp, session.Sport = editWindowBase, end, typedef.SportRunning
	session.TotalElapsedTime, session.TotalTimerTime = uint32(n-1)*1000, uint32(n-1)*1000
	session.AvgPower, session.MaxPower, session.NormalizedPower = 300, 300, 300
	activity := mesgdef.NewActivity(nil)
	activity.Timestamp, activity.NumSessions = end, 1
	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(
		&proto.FIT{Messages: append(messages, session.ToMesg(nil), activity.ToMesg(nil))}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The import, a trim, the reprocess of the file, the background job and the
// chart decide on the same points, so they agree on the power that applies.
func TestFootPodPower_AllPathsAgree(t *testing.T) {
	f := newEditWindowFixture(t)
	power := func(id string) (avg, highest, normalized float64) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), `SELECT avg_power_w, max_power_w, normalized_power_w FROM activities WHERE id = $1`, id).
			Scan(&avg, &highest, &normalized); err != nil {
			t.Fatal(err)
		}
		return avg, highest, normalized
	}
	for name, c := range map[string]struct {
		podS           int
		whole, trimmed float64
	}{
		"foot pod to the end":               {600, 200, 200},
		"foot pod fails before the end":     {350, 200, 300}, // covers 150 of the 400 s after the trim
		"foot pod fails right at the start": {60, 300, 300},
	} {
		t.Run(name, func(t *testing.T) {
			id := f.importedFile(t, "fit", footPodFIT(t, 600, c.podS))
			if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'running', parsed_sport_type = 'running' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			check := func(step string, want float64) {
				t.Helper()
				if avg, highest, normalized := power(id); avg != want || highest != want || math.Abs(normalized-want) > 0.01 {
					t.Errorf("%s: %v, %v, %v W, want %v", step, avg, highest, normalized, want)
				}
				points, _, err := f.h.DB.GetEffectiveStreamPoints(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if got := *points[0].PowerW; float64(got) != want {
					t.Errorf("%s: the chart shows %d W, want %v", step, got, want)
				}
			}
			steps := func(label string, want float64) {
				t.Helper()
				f.reprocess(t, id, "streams", "metrics")
				check(label+" reprocess", want)
				if _, err := f.h.recomputeStreamDerived(t.Context(), database.DerivedRecomputeItem{ActivityID: id}, f.userID); err != nil {
					t.Fatal(err)
				}
				check(label+" background job", want)
			}
			steps("whole recording:", c.whole)
			f.postEdit(t, "trim", id, map[string]string{
				"trim_start": editWindowBase.Add(200 * time.Second).Format(time.RFC3339),
				"trim_end":   editWindowBase.Add(599 * time.Second).Format(time.RFC3339),
			})
			if avg, highest, normalized := power(id); avg != c.trimmed || highest != c.trimmed || math.Abs(normalized-c.trimmed) > 0.01 {
				t.Errorf("trim: %v, %v, %v W, want %v", avg, highest, normalized, c.trimmed)
			}
			steps("trimmed:", c.trimmed)
		})
	}
}
