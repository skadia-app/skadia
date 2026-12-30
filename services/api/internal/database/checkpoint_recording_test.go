package database

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func checkpointSecond(s int) time.Time {
	return time.Date(2025, 1, 1, 12, 0, s, 0, time.UTC)
}

func TestCheckpointRecordingRows(t *testing.T) {
	var r checkpointReader
	add := func(s int, lng, h float64) { r.add(checkpointSecond(s), new(1.0), &lng, &h) }
	add(0, 5, 10)
	add(0, 5, 10)
	add(1, 5, 11)
	add(1, 5, 12)
	add(2, 5, 13)
	add(2, 6, 13)
	add(2, 5, 13)
	add(3, 5, 10)
	r.add(checkpointSecond(4), nil, new(5.0), nil)
	add(5, 5, math.Inf(1))
	add(6, math.NaN(), 0)
	add(7, 5, 20)
	add(307, 5, 20)
	add(608, 5, 20)
	add(609, 6, 20)
	p := r.finish().points
	if len(p) != 8 || p[0].Index != 0 || *p[0].altitude != 10 || p[1].Index != 2 || p[1].altitude != nil ||
		p[2].Index != 7 || p[3].altitude != nil {
		t.Fatalf("fixes: %+v", p)
	}
	for i, gap := range []bool{true, false, true, true, true, false, true, true} {
		if p[i].gap != gap {
			t.Errorf("fix %d gap = %v", i, p[i].gap)
		}
	}
	var dateline checkpointReader
	for i, lng := range []float64{179.999, -179.999} {
		dateline.add(checkpointSecond(i), new(1.0), &lng, nil)
	}
	if !dateline.finish().points[1].gap {
		t.Fatal("connected across longitude discontinuity")
	}
}

func TestCheckpointRecordingTimer(t *testing.T) {
	event := func(s int, kind int16) model.EventRecord {
		return model.EventRecord{Timestamp: checkpointSecond(s), EventType: kind}
	}
	r := checkpointReader{timer: activitytime.Transitions([]model.EventRecord{
		event(-5, 1), event(1, 0), event(2, 4), event(3, 9), event(4, 0),
		event(5, 0), event(5, 8), event(7, 0), event(7, 1), event(10, 9),
	})}
	for _, s := range []int{0, 1, 2, 3, 4, 5, 6, 8, 9, 10, 11, 12} {
		r.add(checkpointSecond(s), new(1.0), new(5.0), nil)
	}
	for i, p := range r.finish().points {
		if p.gap != []bool{true, true, false, true, true, false, false, true, false, false, true, true}[i] || p.restart != (i == 5) {
			t.Errorf("unexpected timer boundary: %+v", p)
		}
	}
}

func loadCheckpointTestRecording(t *testing.T, db *DB, account, owner, id string) (CheckpointRecording, error) {
	ctx := dbaccount.As(t.Context(), account)
	var rec CheckpointRecording
	err := pgx.BeginTxFunc(ctx, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
		var err error
		rec, err = LoadCheckpointRecordingTx(ctx, tx, owner, id)
		return err
	})
	return rec, err
}

func TestLoadCheckpointRecordingTx(t *testing.T) {
	fixture, owner := activitiesParentTestDB(t)
	_, other := activitiesParentTestDB(t)
	db := strictDB(t)
	id := insertVersioningTestActivity(t, fixture, owner, checkpointSecond(0))
	var rows []model.StreamPoint
	for _, s := range []int{30, 20, 10, 0, -10} {
		rows = append(rows, model.StreamPoint{Time: checkpointSecond(s), Lat: new(1.0), Lng: new(5.0), AltitudeM: new(10.0)})
	}
	rows = append(rows, model.StreamPoint{Time: checkpointSecond(25)})
	if err := fixture.InsertStreams(t.Context(), id, rows); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.Pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}

	check := func(seconds ...int) []checkpointFix {
		t.Helper()
		rec, err := loadCheckpointTestRecording(t, db, owner, owner, id)
		if err != nil || len(rec.points) != len(seconds) {
			t.Fatalf("want %v, got %+v: %v", seconds, rec.points, err)
		}
		for i, s := range seconds {
			if !rec.points[i].Time.Equal(checkpointSecond(s)) {
				t.Fatalf("point %d: %+v", i, rec.points[i])
			}
		}
		return rec.points
	}
	if _, err := loadCheckpointTestRecording(t, db, other, owner, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("foreign activity: %v", err)
	}
	exec(`UPDATE activities SET ended_at=NULL, elapsed_time_s=0 WHERE id=$1`, id)
	check()
	exec(`UPDATE activities SET elapsed_time_s=10 WHERE id=$1`, id)
	check(0, 10)
	exec(`UPDATE activities SET ended_at=started_at WHERE id=$1`, id)
	check(0, 10)
	exec(`UPDATE activities SET elapsed_time_s=NULL WHERE id=$1`, id)
	check()
	exec(`UPDATE activities SET ended_at=NULL WHERE id=$1`, id)
	p := check(0, 10, 20, 30)
	if !p[3].gap || p[3].Index != 4 || p[2].gap {
		t.Fatalf("null row lost: %+v", p)
	}
	exec(`UPDATE activities SET elapsed_time_s=120, timer_time_s=80 WHERE id=$1`, id)
	exec(`INSERT INTO activity_events (activity_id,timestamp,event,event_type)
        VALUES ($1,$2,0,0),($1,$3,0,4)`, id, checkpointSecond(20), checkpointSecond(100))
	if !check(0, 10, 20, 30)[1].gap {
		t.Fatal("movement before timer start")
	}
	exec(`UPDATE activities SET timer_time_s=100 WHERE id=$1`, id)
	if check(0, 10, 20, 30)[1].gap {
		t.Fatal("repeated start broke running timer")
	}
	exec(`DELETE FROM activity_events WHERE activity_id=$1`, id)
	exec(`INSERT INTO activity_events (activity_id,timestamp,event,event_type)
		VALUES ($1,$2,0,1),($1,$3,0,0)`, id, checkpointSecond(5), checkpointSecond(20))
	exec(`UPDATE activities SET ended_at=$2 WHERE id=$1`, id, checkpointSecond(20))
	edit := func(data string) {
		exec(`DELETE FROM activity_edits WHERE activity_id=$1`, id)
		exec(`INSERT INTO activity_edits(activity_id,user_id,edit_type,edit_data) VALUES ($1,$2,'trim',$3)`, id, owner, data)
	}
	edit(`{"trim_start":"2025-01-01T12:00:10Z","trim_end":"2025-01-01T12:00:30Z"}`)
	if !check(10, 20)[1].gap {
		t.Fatal("ignored stop before trim")
	}
	edit(`{"trim_start":"2025-01-01T12:00:10.0000001Z","trim_end":"2025-01-01T12:00:20Z"}`)
	check(20)
	edit(`{"trim_start":"2025-01-01T12:00:11Z","trim_end":"2025-01-01T12:00:19Z"}`)
	check()
	edit(`{"trim_start":"2025-01-01T12:00:20Z","trim_end":"2025-01-01T12:00:30Z"}`)
	check()
	edit(`{}`)
	if _, err := loadCheckpointTestRecording(t, db, owner, owner, id); !errors.Is(err, editor.ErrInvalidEditWindow) {
		t.Fatalf("malformed trim: %v", err)
	}
}
