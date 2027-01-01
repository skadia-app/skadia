package database

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

type passageSourceFixture struct {
	t          *testing.T
	db, reader *DB
	user       string
}

func newPassageSourceFixture(t *testing.T) passageSourceFixture {
	db, user := activitiesParentTestDB(t)
	return passageSourceFixture{t, db, strictDB(t), user}
}

func (f passageSourceFixture) exec(sql string, args ...any) {
	f.t.Helper()
	measurementExec(f.t, f.db.Pool, sql, args...)
}

func (f passageSourceFixture) track(sport, line string, parent any, start time.Time) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`WITH a AS (
 INSERT INTO activities(id,user_id,started_at,sport_type,parent_id,has_gps,exclude_from_totals)
 VALUES ($1,$2,$3,$4,$5,true,true) RETURNING *
), t AS (
 INSERT INTO activity_tracks(activity_id,track_full) SELECT id,ST_GeomFromText($6,4326) FROM a RETURNING *
), h AS (
 INSERT INTO heatmap_lines(user_id,activity_id,sport_type,activity_date,geom,geom_3857)
 SELECT a.user_id,a.id,a.sport_type,a.started_at::date,t.track_full,ST_Transform(t.track_full,3857) FROM a,t
)
INSERT INTO activity_streams(activity_id,time,lng,lat,altitude_m)
SELECT a.id,a.started_at+(p.path[1]-1)*interval '10 seconds',ST_X(p.geom),ST_Y(p.geom),p.path[1]*10
FROM a,t CROSS JOIN LATERAL ST_DumpPoints(t.track_full) p`, id, f.user, start, sport, parent, line)
	return id
}

func (f passageSourceFixture) visit(ctx context.Context, filters map[string]string, visit func(mapPassageSource) error) error {
	return f.visitCourse(ctx, filters, mapPassageCourse{}, visit)
}

func (f passageSourceFixture) visitCourse(ctx context.Context, filters map[string]string, course mapPassageCourse, visit func(mapPassageSource) error) error {
	ctx = dbaccount.As(ctx, f.user)
	return withUserTx(ctx, f.reader.Pool, f.user, requestReadSnapshot, func(tx pgx.Tx) error {
		return visitMapPassageSources(ctx, tx, f.user, filters, "", course, visit)
	})
}

func (f passageSourceFixture) sources(filters map[string]string, n int) map[string]mapPassageSource {
	f.t.Helper()
	got := map[string]mapPassageSource{}
	err := f.visit(f.t.Context(), filters, func(s mapPassageSource) error {
		if _, ok := got[s.ActivityID]; ok {
			f.t.Fatal("visited a source twice")
		}
		got[s.ActivityID] = s
		return nil
	})
	if err != nil || len(got) != n {
		f.t.Fatalf("got %d sources, want %d: %v", len(got), n, err)
	}
	return got
}

const passageSourceLine = "LINESTRING(12 42,12.001 42,12.002 42,12.003 42)"

func TestMapPassageSourcesWindow(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	f.exec(`INSERT INTO activity_events(activity_id,timestamp,event,event_type)
 VALUES ($1,$2,0,1),($1,$3,0,0)`, id, checkpointSecond(5), checkpointSecond(20))
	f.exec(`INSERT INTO activity_edits(activity_id,user_id,edit_type,edit_data)
 VALUES ($1,$2,'trim','{"trim_start":"2025-01-01T12:00:00.0000001Z","trim_end":"2025-01-01T12:00:30Z"}')`, id, f.user)
	rec, err := loadCheckpointTestRecording(t, f.reader, f.user, f.user, id)
	if err != nil {
		t.Fatal(err)
	}
	s := f.sources(nil, 1)[id]
	if !reflect.DeepEqual(s.Recording, rec) || len(rec.points) != 3 || !rec.points[1].gap || rec.points[2].gap || !s.AllowEdge(rec.points[1].CheckpointPosition, rec.points[2].CheckpointPosition) {
		t.Fatalf("window mismatch: %+v / %+v", s.Recording, rec)
	}
	f.exec(`UPDATE activity_edits SET edit_data='{}' WHERE activity_id=$1`, id)
	if err := f.visit(t.Context(), nil, func(mapPassageSource) error { return errors.New("unexpected visit") }); !errors.Is(err, editor.ErrInvalidEditWindow) {
		t.Fatalf("bad trim: %v", err)
	}
}

// The owner's passages keep all their values in a privacy zone, whether its
// mask is stored already or not, and on a map that is hidden from others.
func TestMapPassageSourcesOwnZones(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("cycling", passageSourceLine, nil, checkpointSecond(0))
	course := testMapPassageCourse(t, []mapPassageControl{{[2]float64{12, 42}, 20}, {[2]float64{12.003, 42}, 20}})
	measure := func(step string) {
		t.Helper()
		s := f.sources(nil, 1)[id]
		fwd, _, err := course.measure(t.Context(), s.Recording, s.AllowEdge)
		if err != nil || len(fwd) != 1 || fwd[0].DistanceM == nil || fwd[0].ElevationGainM == nil {
			t.Fatalf("%s: passage %+v %v", step, fwd, err)
		}
		lines, err := mapPassageLines(t.Context(), s.Recording, fwd[0], s.AllowEdge)
		if err != nil || len(lines) != 1 {
			t.Fatalf("%s: lines %v %v", step, lines, err)
		}
	}
	measure("no zone")
	const mask = `UPDATE activity_tracks SET track_public=skadia_privacy_mask_track(track_full,skadia_privacy_zones_geom($1)) WHERE activity_id=$2`
	f.exec(`INSERT INTO user_privacy_zones(user_id,name,zone_type,center,radius_m,is_active)
 VALUES ($1,'Zone','circle',ST_SetSRID(ST_Point(12.0015,42),4326),20,true)`, f.user)
	measure("zone on the way")
	f.exec(mask, f.user, id)
	measure("stored mask")
	f.exec(`UPDATE user_privacy_zones SET radius_m=5000 WHERE user_id=$1`, f.user)
	f.exec(mask, f.user, id)
	measure("zone around start and finish")
	f.exec(`UPDATE activities SET hide_map=true WHERE id=$1`, id)
	measure("hidden map")
}

func TestMapPassageSourcesDenseMap(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("cycling", "LINESTRING(12 42,12.001 42.0005,12.002 42)", nil, checkpointSecond(0))
	f.exec("UPDATE activity_tracks SET is_high_rate=true WHERE activity_id=$1", id)
	f.exec("DELETE FROM activity_streams WHERE activity_id=$1 AND time=$2", id, checkpointSecond(10))
	// Identical rows at the end must not replace the first row's visibility
	// with that of a stationary edge, even if distance is also tied.
	f.exec(`INSERT INTO activity_streams(activity_id,time,lng,lat,altitude_m)
 SELECT activity_id,time,lng,lat,altitude_m FROM activity_streams WHERE activity_id=$1 AND time=$2`, id, checkpointSecond(20))
	c := testMapPassageCourse(t, []mapPassageControl{{[2]float64{12.0005, 42}, 5}, {[2]float64{12.0015, 42}, 5}})
	check := func(filters map[string]string, want int) {
		t.Helper()
		s := f.sources(filters, 1)[id]
		fwd, _, err := c.measure(t.Context(), s.Recording, s.AllowEdge)
		if err != nil || len(fwd) != want {
			t.Fatalf("dense map: %v %v", fwd, err)
		}
	}
	check(nil, 1)
	check(map[string]string{"teleport_threshold_m": "110"}, 0)
	f.exec(`INSERT INTO user_privacy_zones(user_id,name,zone_type,center,radius_m,is_active)
 VALUES ($1,'Zone','circle',ST_SetSRID(ST_Point(12.001,42),4326),15,true)`, f.user)
	check(nil, 1)
}

func TestMapPassageSourcesRepeatedEdges(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("cycling", "LINESTRING(12 42,12.001 42,12 42,12.001 42,12.002 42)", nil, checkpointSecond(0))
	// The saved line contains only one of the two identical forward
	// traversals. It cannot witness both, or tell which copy survived.
	f.exec(`UPDATE heatmap_lines SET geom=ST_GeomFromText(
 'LINESTRING(12.001 42,12 42,12.001 42,12.002 42)',4326) WHERE activity_id=$1`, id)
	s := f.sources(nil, 1)[id]
	for i, want := range []bool{false, true, false, true} {
		a, b := s.Recording.points[i], s.Recording.points[i+1]
		if s.AllowEdge(a.CheckpointPosition, b.CheckpointPosition) != want {
			t.Fatalf("edge %d: want %v", i, want)
		}
	}
}

func TestMapPassageSourcesGroups(t *testing.T) {
	f := newPassageSourceFixture(t)
	newPassageSourceFixture(t).track("running", passageSourceLine, nil, checkpointSecond(0))
	main := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	second := f.track("cycling", passageSourceLine, nil, checkpointSecond(10))
	f.exec(`UPDATE activities SET title='Outing',title_is_manual=true WHERE id=$1`, main)
	f.exec(`UPDATE activities SET timezone='Etc/UTC',sub_type='road',is_electric=true WHERE id=$1`, second)
	if _, err := f.db.CreateRecordingGroup(t.Context(), f.user, []string{main, second}, main, ""); err != nil {
		t.Fatal(err)
	}
	f.sources(nil, 2)
	f.sources(map[string]string{"sport_type": ""}, 0)
	// The other device alone cannot admit the outing.
	f.sources(map[string]string{"sport_type": "cycling:"}, 0)
	f.sources(map[string]string{"sport_type": "cycling"}, 0)
	s := f.sources(map[string]string{"sport_type": "running,cycling"}, 2)[second]
	if s.OutingID != main || s.DeviceID != second || !s.DeviceStart.Equal(checkpointSecond(10)) || derefOr(s.Title, "") != "Outing" || derefOr(s.DisplayTitle, "") != "Outing" || s.SportType != "cycling" || derefOr(s.Timezone, "") != "Etc/UTC" || derefOr(s.SubType, "") != "road" || !s.IsElectric {
		t.Fatalf("wrong source: %+v", s)
	}
	f.sources(map[string]string{"sub_type": "road"}, 0)
	f.exec("UPDATE activities SET sport_type='cycling',sub_type='road' WHERE id=$1", main)
	f.sources(map[string]string{"sub_type": "road"}, 2)
	f.exec("UPDATE activities SET sub_type=NULL WHERE id=$1", second)
	f.sources(map[string]string{"sub_type": "road"}, 1)
	f.exec("UPDATE activities SET hide_map=true WHERE id=$1", main)
	f.sources(nil, 2)
}

func TestMapPassageSourcesLegs(t *testing.T) {
	f := newPassageSourceFixture(t)
	whole := f.track("multisport", passageSourceLine, nil, checkpointSecond(0))
	first := f.track("running", "LINESTRING(12 42,12.001 42)", whole, checkpointSecond(0))
	second := f.track("cycling", "LINESTRING(12.001 42,12.002 42,12.003 42)", whole, checkpointSecond(10))
	all := f.sources(nil, 3)
	for _, id := range []string{first, second, whole} {
		s := all[id]
		if s.DeviceID != whole || s.OutingID != whole || !s.DeviceStart.Equal(checkpointSecond(0)) || len(s.Recording.points) < 2 {
			t.Fatalf("wrong device: %+v", s)
		}
	}
	if f.sources(map[string]string{"sport_type": "running,multisport"}, 1)[first].ActivityID != first {
		t.Fatal("expected only the selected sport")
	}
}

func TestMapPassageSourcesBatches(t *testing.T) {
	const n = 33
	c := testdb.NewCompressedFixture(t, t.Context(), testdb.CompressedWindowDatabase, testdb.CompressedFixtureOptions{OwnerActivities: n, ForeignActivities: 1})
	f := passageSourceFixture{t, &DB{Pool: c.Pool}, strictDB(t), c.OwnerID}
	f.exec(`WITH a AS (
 UPDATE activities SET has_gps=true,elapsed_time_s=$2 WHERE user_id=$1 RETURNING id,started_at
), t AS (
 INSERT INTO activity_tracks(activity_id,track_full)
 SELECT a.id,ST_MakeLine(ST_SetSRID(ST_Point(s.lng,s.lat),4326) ORDER BY s.time)
 FROM a JOIN activity_streams s ON s.activity_id=a.id GROUP BY a.id RETURNING *
)
INSERT INTO heatmap_lines(user_id,activity_id,sport_type,activity_date,geom,geom_3857)
 SELECT $1,a.id,'running',a.started_at::date,t.track_full,ST_Transform(t.track_full,3857) FROM a JOIN t ON t.activity_id=a.id`, f.user, testdb.CompressedRowsPerActivity)
	for _, want := range []int{1, n} {
		filters := map[string]string{}
		if want == 1 {
			filters["date_to"] = testdb.CompressedWindowDatabase.Start.AddDate(0, 0, 15).Format(time.DateOnly)
		}
		var last string
		var count, points int
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		base, peak := stats.HeapAlloc, stats.HeapAlloc
		start := time.Now()
		err := f.visit(t.Context(), filters, func(s mapPassageSource) error {
			if s.OutingID <= last {
				return errors.New("out of order or repeated outing")
			}
			last = s.OutingID
			count++
			points += len(s.Recording.points)
			runtime.ReadMemStats(&stats)
			peak = max(peak, stats.HeapAlloc)
			return nil
		})
		t.Logf("%d sources, %d fixes, %v, sampled Go heap increase %d KiB", count, points, time.Since(start), (peak-base)/1024)
		if err != nil || count != want || points != want*testdb.CompressedRowsPerActivity {
			t.Fatalf("want %d: %v", want, err)
		}
	}
	stop := errors.New("stop reading")
	if err := f.visit(t.Context(), nil, func(mapPassageSource) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("visitor error: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := f.visit(ctx, nil, func(mapPassageSource) error { calls++; cancel(); return nil })
	if calls != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %d %v", calls, err)
	}
}
