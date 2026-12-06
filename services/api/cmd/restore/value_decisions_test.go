package main

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// walkStream is a 1 Hz straight walk north from a synthetic origin.
func walkStream(start time.Time, seconds int) []model.StreamPoint {
	const speed = 1.3
	const mPerDeg = 111_195.0
	pts := make([]model.StreamPoint, 0, seconds+1)
	for s := 0; s <= seconds; s++ {
		d := speed * float64(s)
		lat, lng, alt, v := -51.7+d/mPerDeg, -141.3, 800.0, speed
		pts = append(pts, model.StreamPoint{
			Time: start.Add(time.Duration(s) * time.Second),
			Lat:  &lat, Lng: &lng, AltitudeM: &alt, SpeedMS: &v, DistanceM: &d,
		})
	}
	return pts
}

func restoreEnv(t *testing.T) (context.Context, *database.DB, string) {
	t.Helper()
	db := &database.DB{Pool: testdb.Open(t)}
	return context.Background(), db, newUser(t, context.Background(), db)
}

func newUser(t *testing.T, ctx context.Context, db *database.DB) string {
	t.Helper()
	pool := db.Pool
	var user string
	name := "restore-vd-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&user); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	// Automatic corrections off: only the restored user decision may change a value.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, false)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = false`, user); err != nil {
		t.Fatalf("set switch: %v", err)
	}
	return user
}

// newWalk creates an activity whose file claims half the recorded distance.
func newWalk(t *testing.T, ctx context.Context, db *database.DB, user string) (string, float64) {
	t.Helper()
	start := time.Date(2033, 3, 4, 8, 0, 0, 0, time.UTC)
	const secs = 3600
	pts := walkStream(start, secs)
	gps := *pts[len(pts)-1].DistanceM
	data := &model.ActivityData{
		FileHash: uuid.NewString(), FileFormat: "fit", SportType: "hiking",
		StartedAt: start, EndedAt: start.Add(secs * time.Second),
		ElapsedTimeS: secs, MovingTimeS: secs, DistanceM: gps / 2,
		AvgSpeedMS: gps / 2 / secs, HasGPS: true, Streams: pts,
		TotalsOrigins: model.TotalsOrigins{Distance: model.OriginDeviceSession, Elevation: model.OriginDeviceSession, MovingTime: model.OriginDeviceSession},
	}
	act, err := db.InsertActivity(ctx, user, data)
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}
	if err := db.InsertStreams(ctx, act.ID, pts); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}
	if _, err := db.ApplyActivityTotals(ctx, act.ID, database.TotalsOptions{File: importer.FileTotals(data)}); err != nil {
		t.Fatalf("ApplyActivityTotals: %v", err)
	}
	return act.ID, gps
}

func distanceOf(t *testing.T, ctx context.Context, db *database.DB, id string) (float64, string, string) {
	t.Helper()
	var d float64
	var src, origin string
	if err := db.Pool.QueryRow(ctx, `
		SELECT a.distance_m, COALESCE(v.source, ''), COALESCE(v.origin, '')
		FROM activities a LEFT JOIN activity_value_decisions v ON v.activity_id = a.id AND v.metric = 'distance'
		WHERE a.id = $1`, id).Scan(&d, &src, &origin); err != nil {
		t.Fatal(err)
	}
	return d, src, origin
}

func TestRestoreValueDecisions_UserGPS(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	id, gps := newWalk(t, ctx, db, user)

	if d, src, _ := distanceOf(t, ctx, db, id); src != "" || math.Abs(d-gps/2) > 1 {
		t.Fatalf("precondition: distance %.1f source %q, want file value %.1f without decision", d, src, gps/2)
	}

	restoreValueDecisions(ctx, db, id, []sidecar.MetaValueDecision{{Metric: "distance", Source: "gps"}}, nil)

	d, src, origin := distanceOf(t, ctx, db, id)
	if src != "gps" || origin != "user" {
		t.Fatalf("decision = %s/%s, want gps/user", src, origin)
	}
	if d < gps*0.98 || d > gps*1.02 {
		t.Fatalf("distance = %.1f, want about the recorded %.1f", d, gps)
	}

	rows, err := db.ListUserValueDecisions(ctx, id)
	if err != nil || len(rows) != 1 || rows[0].Metric != "distance" || rows[0].Source != "gps" {
		t.Fatalf("ListUserValueDecisions = %+v, %v", rows, err)
	}
}

func TestRestoreValueDecisions_UnavailableAndUnknownSkipped(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	id, gps := newWalk(t, ctx, db, user)

	restoreValueDecisions(ctx, db, id, []sidecar.MetaValueDecision{
		{Metric: "distance", Source: "group", SourceActivityID: uuid.NewString()},
		{Metric: "distance", Source: "group"},
		{Metric: "bogus", Source: "gps"},
	}, map[string]string{})

	d, src, _ := distanceOf(t, ctx, db, id)
	if src != "" || math.Abs(d-gps/2) > 1 {
		t.Fatalf("skipped decisions changed the activity: %.1f %q", d, src)
	}
}

func TestResolveGroupSource(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	a, _ := newWalk(t, ctx, db, user)
	b, _ := newWalk(t, ctx, db, user)

	// An activity of another user must not resolve.
	foreign, _ := newWalk(t, ctx, db, newUser(t, ctx, db))
	if _, ok := resolveGroupSource(ctx, db, a, foreign, nil); ok {
		t.Fatal("another user's activity must not resolve")
	}

	if id, ok := resolveGroupSource(ctx, db, a, "old-id", map[string]string{"old-id": b}); !ok || id != b {
		t.Fatalf("mapped id = %q %v, want %s", id, ok, b)
	}
	if id, ok := resolveGroupSource(ctx, db, a, b, nil); !ok || id != b {
		t.Fatalf("existing own activity = %q %v, want %s", id, ok, b)
	}
	if _, ok := resolveGroupSource(ctx, db, a, uuid.NewString(), nil); ok {
		t.Fatal("unknown id must not resolve")
	}
	if _, ok := resolveGroupSource(ctx, db, a, "", nil); ok {
		t.Fatal("empty id must not resolve")
	}
	if _, ok := resolveGroupSource(ctx, db, a, "not-a-uuid", nil); ok {
		t.Fatal("malformed id must not resolve")
	}
}
