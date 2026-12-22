package handler

import (
	"bytes"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

func assertExportTiming(t *testing.T, data []byte, format string, elapsed int, timer *int) {
	t.Helper()
	var got *model.ActivityData
	var err error
	if format == "fit" {
		got, err = fitimport.ParseFIT(bytes.NewReader(data), "synthetic.fit")
	} else {
		got, err = tcximport.ParseTCX(bytes.NewReader(data), "synthetic.tcx")
	}
	if err != nil {
		t.Fatal(err)
	}
	if got.ElapsedTimeS != elapsed || (got.TimerTimeS == nil) != (timer == nil) || timer != nil && *got.TimerTimeS != *timer {
		t.Fatalf("%s read back elapsed %d timer %v, want %d timer %v", format, got.ElapsedTimeS, got.TimerTimeS, elapsed, timer)
	}
	for _, p := range got.Streams {
		if p.Time.Before(got.StartedAt) || p.Time.After(got.EndedAt) {
			t.Fatal("point outside exported window")
		}
	}
}

func TestActivityExportTimingRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		timer *int
	}{{"unavailable", nil}, {"stopped", new(0)}, {"paused", new(900)}} {
		for _, format := range []string{"fit", "tcx"} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				a := &model.Activity{SportType: "cycling", StartedAt: editWindowBase, ElapsedTimeS: new(1200), MovingTimeS: new(800), TimerTimeS: tc.timer}
				streams := []model.StreamPoint{{Time: a.StartedAt}, {Time: a.StartedAt.Add(10 * time.Minute)}, {Time: a.StartedAt.Add(21 * time.Minute)}}
				rec := httptest.NewRecorder()
				if format == "fit" {
					exportFIT(rec, a, streams)
				} else {
					exportTCX(rec, a, streams)
				}
				assertExportTiming(t, rec.Body.Bytes(), format, 1200, tc.timer)
			})
		}
	}
}

// File times count whole seconds. An activity that starts between two of them
// keeps its timer.
func TestActivityExportTimingSubsecondStart(t *testing.T) {
	for _, format := range []string{"fit", "tcx"} {
		for _, offset := range []time.Duration{400 * time.Millisecond, 600 * time.Millisecond} {
			t.Run(format+"/"+offset.String(), func(t *testing.T) {
				start := editWindowBase.Add(offset)
				a := &model.Activity{SportType: "cycling", StartedAt: start, EndedAt: new(start.Add(20 * time.Minute)), ElapsedTimeS: new(1200), MovingTimeS: new(800), TimerTimeS: new(900)}
				streams := make([]model.StreamPoint, 1201)
				for i := range streams {
					streams[i] = model.StreamPoint{Time: start.Add(time.Duration(i) * time.Second)}
				}
				rec := httptest.NewRecorder()
				var got *model.ActivityData
				var err error
				if format == "fit" {
					exportFIT(rec, a, streams)
					got, err = fitimport.ParseFIT(rec.Body, "synthetic.fit")
				} else {
					exportTCX(rec, a, streams)
					got, err = tcximport.ParseTCX(rec.Body, "synthetic.tcx")
				}
				if err != nil {
					t.Fatal(err)
				}
				if got.ElapsedTimeS < 1199 || got.ElapsedTimeS > 1201 || got.TimerTimeS == nil || *got.TimerTimeS != 900 {
					t.Fatalf("read back elapsed %d timer %v, want about 1200 and 900", got.ElapsedTimeS, got.TimerTimeS)
				}
			})
		}
	}
}

func TestActivityExportTimingAfterReplay(t *testing.T) {
	f := newEditWindowFixture(t)
	raw := bytes.Replace(buildEditWindowTCX(), []byte("</Activity>"), []byte(`<Lap StartTime="2021-06-13T09:30:00Z"><TotalTimeSeconds>600</TotalTimeSeconds></Lap></Activity>`), 1)
	id := f.importedFile(t, "tcx", raw)
	end := editWindowBase.Add(30 * time.Minute)
	f.postEdit(t, "trim", id, map[string]string{"trim_end": end.Format(time.RFC3339)})
	f.reprocess(t, id, "metrics")
	a, err := f.h.DB.GetActivity(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"fit", "tcx"} {
		t.Run(format, func(t *testing.T) {
			data, _, err := f.h.exportActivityBytes(t.Context(), a, format)
			if err != nil {
				t.Fatal(err)
			}
			assertExportTiming(t, data, format, 1800, new(1500))
			again := f.importedFile(t, format, data)
			f.checkTimer(t, again, 1500)
			assertWindow(t, "reimport", f.windowState(t, again), editWindowBase, end)
		})
	}
}

// An edited activity can have measured movement but no exact device timer.
// Its generated file may later become the source of a metrics replay.
func TestActivityExportTimingMovementWithoutTimer(t *testing.T) {
	checkExportedMovement(t, 800, nil)
}
func TestActivityExportTimingMovementWithTimer(t *testing.T) {
	checkExportedMovement(t, 800, new(900))
	checkExportedMovement(t, 0, new(900))
}
func checkExportedMovement(t *testing.T, moving int, timer *int) {
	t.Helper()
	a := &model.Activity{SportType: "cycling", StartedAt: editWindowBase, ElapsedTimeS: new(1200), MovingTimeS: &moving, TimerTimeS: timer}
	for _, format := range []string{"fit", "tcx"} {
		rec := httptest.NewRecorder()
		var got *model.ActivityData
		var err error
		if format == "fit" {
			exportFIT(rec, a, nil)
			got, err = fitimport.ParseFIT(rec.Body, "synthetic.fit")
		} else {
			exportTCX(rec, a, nil)
			got, err = tcximport.ParseTCX(rec.Body, "synthetic.tcx")
		}
		if err != nil {
			t.Fatal(err)
		}
		sameTimer := (timer == nil && got.TimerTimeS == nil) || (timer != nil && got.TimerTimeS != nil && *timer == *got.TimerTimeS)
		if got.MovingTimeS != moving || got.ElapsedTimeS != 1200 || !sameTimer {
			t.Errorf("%s replay: elapsed=%d moving=%d timer=%v", format, got.ElapsedTimeS, got.MovingTimeS, got.TimerTimeS)
		}
	}
}
