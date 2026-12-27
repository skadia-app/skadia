package handler

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRecomputeRecordingRows(t *testing.T) {
	e := newRVTEnv(t)
	id := uuid.NewString()
	e.exec(`INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'cycling',$3)`, id, e.userID, rvtStart)
	run := activityRecompute{h: e.h, activityID: id, userID: e.userID}
	write := func(scope map[string]bool, d *model.ActivityData) error {
		t.Helper()
		info, err := e.h.DB.GetActivityReprocessInfo(e.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		run.skipped = nil
		run.scope = buildRecomputeScopeFlags(scope)
		return run.updateMetrics(e.ctx, &recomputeOriginal{info: info, data: d}, false)
	}
	data := func(index int) *model.ActivityData {
		lap := uuid.NewString()
		end := rvtStart.Add(time.Minute)
		return &model.ActivityData{
			SportType: "cycling", StartedAt: rvtStart, EndedAt: end, ElapsedTimeS: 60,
			Laps:           []model.LapRecord{{ID: lap, StartTime: rvtStart, EndTime: end, TotalElapsedTimeS: 60}},
			LapTimeInZones: map[string][]model.TimeInZoneData{lap: {{ZoneType: "hr", ZoneIndex: 1, Seconds: index}}},
			Events:         []model.EventRecord{{Timestamp: rvtStart, Event: int16(index)}},
			Sensors:        []model.SensorRecord{{DeviceIndex: int16(index), SourceType: "antplus"}},
			RRIntervals:    []uint16{uint16(800 + index)},
			DiveSettings:   &model.DiveSettings{GfLow: index},
		}
	}
	check := func(zone, event, sensor, interval int) {
		t.Helper()
		var got [5]int
		err := e.pool.QueryRow(e.ctx, `SELECT
   (SELECT z.seconds FROM activity_time_in_zone z JOIN activity_laps l ON l.id=z.lap_id WHERE z.activity_id=$1),
   (SELECT event FROM activity_events WHERE activity_id=$1 AND event<>0),
   (SELECT device_index FROM activity_sensors WHERE activity_id=$1),
   (SELECT rr_ms FROM activity_rr_intervals WHERE activity_id=$1),
   (SELECT gf_low FROM activity_dive_settings WHERE activity_id=$1)`, id).Scan(&got[0], &got[1], &got[2], &got[3], &got[4])
		if want := [5]int{zone, event, sensor, 800 + interval, 10}; err != nil || got != want {
			t.Fatalf("zone, event, sensor, interval, dive = %v, want %v: %v", got, want, err)
		}
	}
	e.exec(`INSERT INTO activity_dive_settings(activity_id,gf_low) VALUES ($1,10)`, id)
	for _, tc := range []struct {
		scope                           map[string]bool
		index, detail, sensor, interval int
	}{
		{nil, 1, 1, 1, 1},
		{map[string]bool{"metrics": true}, 2, 1, 1, 1},
		{map[string]bool{"details": true}, 3, 3, 1, 1},
		{map[string]bool{"sensors": true}, 4, 3, 4, 1},
		{map[string]bool{"streams": true}, 5, 3, 4, 5},
		{map[string]bool{"metrics": true, "details": true}, 6, 6, 4, 5},
	} {
		if err := write(tc.scope, data(tc.index)); err != nil {
			t.Fatalf("scope %v: %v", tc.scope, err)
		}
		check(tc.detail, tc.detail, tc.sensor, tc.interval)
	}
	empty := data(7)
	empty.RRIntervals = nil
	if err := write(map[string]bool{"streams": true}, empty); err != nil {
		t.Fatal(err)
	}
	check(6, 6, 4, 5)
	// Only the invalid group keeps its previous values. The other
	// details and the requested metrics still come from the file.
	for i, metrics := range []bool{false, true} {
		scope := map[string]bool{"details": true, "sensors": true, "streams": true, "metrics": metrics}
		for j := range 3 {
			n := 10 + i*3 + j
			d := data(n)
			d.AvgHeartRate = float64(100 + n)
			switch j {
			case 0:
				d.LapTimeInZones[d.Laps[0].ID][0].ZoneType = "invalid\x00zone"
			case 1:
				d.Laps = append(d.Laps, d.Laps[0])
			case 2:
				d.LapTimeInZones[d.Laps[0].ID][0].Seconds = 1 << 31
			}
			if err := write(scope, d); err != nil || !slices.Equal(run.skipped, []string{"details"}) {
				t.Fatalf("metrics=%t case=%d skipped=%v err=%v", metrics, j, run.skipped, err)
			}
			check(6, n, n, n)
			if metrics {
				var hr float64
				if err := e.pool.QueryRow(e.ctx, `SELECT avg_heart_rate FROM activities WHERE id=$1`, id).Scan(&hr); err != nil || hr != d.AvgHeartRate {
					t.Fatalf("metrics alongside invalid lap: %v %v", hr, err)
				}
			}
		}
		d := data(20 + i)
		d.Sensors[0].SourceType = "invalid\x00sensor"
		if err := write(scope, d); err != nil || !run.recordingWrite.SkippedSensors || !slices.Equal(run.skipped, []string{"sensors"}) {
			t.Fatalf("sensors: %v %v", run.skipped, err)
		}
		check(20+i, 20+i, 12+3*i, 20+i)
		if !metrics {
			if err := write(scope, data(6)); err != nil {
				t.Fatal(err)
			}
		}
	}

	fn := "reject_zone_" + id[:8]
	e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
	 IF NEW.activity_id = '` + id + `'::uuid THEN
	  RAISE EXCEPTION 'injected temporary failure' USING ERRCODE='55P03';
	 END IF;
	 RETURN NEW;
	END $$;
	CREATE TRIGGER ` + fn + ` BEFORE INSERT ON activity_time_in_zone FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	t.Cleanup(func() { e.exec(`DROP TRIGGER ` + fn + ` ON activity_time_in_zone; DROP FUNCTION ` + fn + `()`) })
	for _, metrics := range []bool{false, true} {
		err := write(map[string]bool{"details": true, "sensors": true, "metrics": metrics}, data(30))
		if pe, ok := errors.AsType[*pgconn.PgError](err); !ok || pe.Code != "55P03" {
			t.Fatalf("temporary failure: %v", err)
		}
		check(21, 21, 15, 21)
	}

	// Without timing replay, missing laps leave stored laps intact. Recorded
	// lap zones still belong to the details selection in either case.
	for _, metrics := range []bool{false, true} {
		d := data(9)
		d.Laps, d.LapTimeInZones = nil, nil
		if err := write(map[string]bool{"details": true, "metrics": metrics}, d); err != nil {
			t.Fatal(err)
		}
		var hasLaps, hasZones bool
		err := e.pool.QueryRow(e.ctx, `SELECT EXISTS(SELECT FROM activity_laps WHERE activity_id=$1),
   EXISTS(SELECT FROM activity_time_in_zone WHERE activity_id=$1)`, id).Scan(&hasLaps, &hasZones)
		if err != nil || hasLaps == metrics || hasZones {
			t.Fatalf("metrics=%t: laps=%t zones=%t err=%v", metrics, hasLaps, hasZones, err)
		}
	}
}
