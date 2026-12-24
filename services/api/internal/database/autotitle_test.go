package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestGetAutoTitleActivityInputScopesByUser(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	var ownerID, otherID, activityID string
	ownerName := "autotitle-owner-" + uuid.NewString()
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (username, email, registration_source)
		 VALUES ($1, $2, 'test') RETURNING id`,
		ownerName, ownerName+"@example.test",
	).Scan(&ownerID); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	otherName := "autotitle-other-" + uuid.NewString()
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (username, email, registration_source)
		 VALUES ($1, $2, 'test') RETURNING id`,
		otherName, otherName+"@example.test",
	).Scan(&otherID); err != nil {
		t.Fatalf("insert other: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1)`, []string{ownerID, otherID})
	})

	err := pool.QueryRow(ctx, `
		INSERT INTO activities (
			user_id, sport_type, sub_type, title, title_auto, title_is_manual,
			started_at, start_location, end_location, start_city, end_city,
			min_elevation_m, max_elevation_m
		) VALUES (
			$1, 'hiking', NULL, NULL, NULL, false,
			now(),
			ST_SetSRID(ST_MakePoint(12.4620, 47.7580), 4326),
			ST_SetSRID(ST_MakePoint(12.3981, 47.7431), 4326),
			'Marquartstein', 'Hochplatte',
			600, 1586
		) RETURNING id`, ownerID).Scan(&activityID)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_streams (activity_id, time, lat, lng, altitude_m)
		VALUES
			($1, now(), 47.7580, 12.4620, 600),
			($1, now() + interval '1 hour', 47.7431, 12.3981, 1570)`, activityID); err != nil {
		t.Fatalf("insert streams: %v", err)
	}

	got, err := db.GetAutoTitleActivityInput(ctx, ownerID, activityID)
	if err != nil {
		t.Fatalf("GetAutoTitleActivityInput owner: %v", err)
	}
	if got.SportType != "hiking" || got.StartCity != "Marquartstein" || got.EndCity != "Hochplatte" {
		t.Fatalf("unexpected input: %+v", got)
	}
	if got.StartElevationM == nil || *got.StartElevationM != 600 || got.EndElevationM == nil || *got.EndElevationM != 1570 {
		t.Fatalf("endpoint elevations = %v/%v, want 600/1570", got.StartElevationM, got.EndElevationM)
	}

	// A trimmed activity starts and ends with the part it shows.
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_streams (activity_id, time, lat, lng, altitude_m)
		SELECT id, started_at + make_interval(mins => m), 47.75, 12.42, 1000 + m FROM activities, unnest(ARRAY[20, 40]) m WHERE id = $1`, activityID); err != nil {
		t.Fatalf("insert streams: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE activities SET started_at = started_at + interval '20 minutes', ended_at = started_at + interval '40 minutes' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("trim: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		SELECT id, user_id, 'trim', jsonb_build_object('trim_start', started_at, 'trim_end', ended_at) FROM activities WHERE id = $1`, activityID); err != nil {
		t.Fatalf("trim: %v", err)
	}
	got, err = db.GetAutoTitleActivityInput(ctx, ownerID, activityID)
	if err != nil || got.StartElevationM == nil || *got.StartElevationM != 1020 || got.EndElevationM == nil || *got.EndElevationM != 1040 {
		t.Fatalf("endpoint elevations of the trimmed activity: %+v, %v; want 1020/1040", got, err)
	}

	if _, err := db.GetAutoTitleActivityInput(ctx, otherID, activityID); err == nil {
		t.Fatal("GetAutoTitleActivityInput with other user succeeded, want ownership error")
	}
}

func TestUpdateActivityAutoTitleScopesByUser(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	var ownerID, otherID, activityID string
	ownerName := "autotitle-write-owner-" + uuid.NewString()
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (username, email, registration_source)
		 VALUES ($1, $2, 'test') RETURNING id`,
		ownerName, ownerName+"@example.test",
	).Scan(&ownerID); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	otherName := "autotitle-write-other-" + uuid.NewString()
	if err := pool.QueryRow(ctx,
		`INSERT INTO users (username, email, registration_source)
		 VALUES ($1, $2, 'test') RETURNING id`,
		otherName, otherName+"@example.test",
	).Scan(&otherID); err != nil {
		t.Fatalf("insert other: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1)`, []string{ownerID, otherID})
	})

	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'hiking', now())
		RETURNING id`, ownerID).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	if err := db.UpdateActivityAutoTitle(ctx, otherID, activityID, "Wrong"); err == nil {
		t.Fatal("UpdateActivityAutoTitle with other user succeeded, want ownership error")
	}
	if err := db.UpdateActivityAutoTitle(ctx, ownerID, activityID, "Hochplatte ab Marquartstein"); err != nil {
		t.Fatalf("UpdateActivityAutoTitle owner: %v", err)
	}

	var titleAuto string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(title_auto, '') FROM activities WHERE id = $1`, activityID).Scan(&titleAuto); err != nil {
		t.Fatalf("read title_auto: %v", err)
	}
	if titleAuto != "Hochplatte ab Marquartstein" {
		t.Fatalf("title_auto = %q, want generated title", titleAuto)
	}
}

// Values read at a time or averaged over an activity come from the part of the
// recording it shows.
func TestReadersUseShownPart(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	start := time.Date(2041, 3, 1, 10, 0, 0, 0, time.UTC)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE activities SET started_at = $2, ended_at = $2::timestamptz + interval '30 minutes' WHERE id = $1`, id, start)
	exec(`INSERT INTO activity_streams (activity_id, time, lat, lng, glucose_mg_dl)
		SELECT $1, $2::timestamptz + make_interval(mins => m), 1, 1, 100 + m FROM unnest(ARRAY[0, 10, 20, 30]) m`, id, start)
	check := func(wantNear time.Time, wantGlucose float64) {
		t.Helper()
		p, err := e.db.GetStreamPointNearTime(e.ctx, id, start)
		if err != nil || p == nil || !p.Time.Equal(wantNear) {
			t.Errorf("nearest point %+v, %v; want %s", p, err, wantNear)
		}
		points, err := e.db.GetActivityGlucose(e.ctx, e.user, start, start)
		if err != nil || len(points) != 1 || points[0].AvgGlucose != wantGlucose {
			t.Errorf("glucose %+v, %v; want %v", points, err, wantGlucose)
		}
	}
	check(start, 115)
	exec(`UPDATE activities SET started_at = started_at + interval '10 minutes', ended_at = started_at + interval '20 minutes' WHERE id = $1`, id)
	exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		SELECT id, user_id, 'trim', jsonb_build_object('trim_start', started_at, 'trim_end', ended_at) FROM activities WHERE id = $1`, id)
	check(start.Add(10*time.Minute), 115)
	exec(`UPDATE activity_streams SET glucose_mg_dl = 300 WHERE activity_id = $1 AND time = $2`, id, start)
	check(start.Add(10*time.Minute), 115)
}
