package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEstimatePhotoPlace(t *testing.T) {
	setup := &DB{Pool: testdb.Open(t)}
	db := strictDB(t)
	start := time.Date(2026, 5, 10, 8, 0, 0, 0, time.UTC)
	at := func(minute float64) time.Time { return start.Add(time.Duration(minute * float64(time.Minute))) }
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := setup.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	account := func() string {
		id := uuid.NewString()
		exec(`INSERT INTO users (id, username, email, registration_source) VALUES ($1, $2, $2 || '@test.localhost', 'test')`, id, "place-"+id[:8])
		t.Cleanup(func() {
			if _, err := setup.Pool.Exec(context.WithoutCancel(t.Context()), `DELETE FROM users WHERE id = $1`, id); err != nil {
				t.Error(err)
			}
		})
		return id
	}
	// Each point is {minute, latitude}. A thousandth of a degree is 111 metres.
	activity := func(user, sport string, parent *string, from, to float64, points ...[2]float64) string {
		t.Helper()
		id := uuid.NewString()
		exec(`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, parent_id, timezone) VALUES ($1, $2, $3, $4, $5, $6, 'Asia/Tokyo')`,
			id, user, sport, at(from), at(to), parent)
		stream := make([]model.StreamPoint, len(points))
		for i, p := range points {
			stream[i] = model.StreamPoint{Time: at(p[0]), Lat: &p[1], Lng: new(20.0)}
		}
		if err := setup.ReplaceStreams(t.Context(), id, stream); err != nil {
			t.Fatal(err)
		}
		return id
	}
	user, other := account(), account()

	ride := activity(user, "cycling", nil, 0, 60,
		[2]float64{0, 10}, [2]float64{1, 10.1}, [2]float64{30, 10.1005}, [2]float64{31, 10.2}, [2]float64{60, 10.3})
	// Without a position, a point says nothing.
	exec(`INSERT INTO activity_streams (activity_id, time) VALUES ($1, $2)`, ride, at(45))

	// The ride from minute 20 to 40 is shown. The second device recorded all of it.
	line := [][2]float64{{0, 30}, {10, 30.1}, {20, 30.2}, {30, 30.3}, {40, 30.4}, {50, 30.5}}
	trimmed, device := activity(user, "cycling", nil, 20, 40, line...), activity(user, "cycling", nil, 0, 50, line...)
	exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, 'trim', '{}')`, trimmed, user)
	group := uuid.NewString()
	exec(`INSERT INTO recording_groups (id, user_id) VALUES ($1, $2)`, group, user)
	exec(`INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2), ($1, $3)`, group, trimmed, device)

	whole := activity(user, "multisport", nil, 0, 60, [2]float64{5, 50}, [2]float64{15, 50})
	swim := activity(user, "swimming", &whole, 0, 20, [2]float64{0, 40}, [2]float64{5, 40.1}, [2]float64{20, 40.2})
	activity(user, "running", &whole, 25, 60, [2]float64{25, 40.2005}, [2]float64{60, 40.5})
	exec(`UPDATE activities SET ended_at = $2 WHERE id = $1`, swim, at(21))

	for _, tc := range []struct {
		name, user, activity string
		minute               float64
		want                 float64 // 0 for no place
	}{
		{"on a point", user, ride, 31, 10.2},
		{"a minute after a point", user, ride, 32, 10.2},
		{"more than a minute after a point", user, ride, 32.1, 0},
		{"a minute before the start", user, ride, -1, 10},
		{"long before the start", user, ride, -5, 0},
		{"long after the end", user, ride, 70, 0},
		{"first half of a pause", user, ride, 12, 10.1},
		{"second half of a pause", user, ride, 20, 10.1005},
		{"gap in which the ride went on", user, ride, 45, 0},
		{"shown part", user, trimmed, 30.5, 30.3},
		{"part that was cut off", user, trimmed, 10, 0},
		{"close to the shown part", user, trimmed, 19.5, 30.2},
		{"multisport activity", user, whole, 5.5, 40.1},
		{"between its legs", user, whole, 22, 40.2},
		{"shortly before its second leg", user, whole, 24, 40.2005},
		{"where only its own points are", user, whole, 15, 0},
		{"one leg", user, swim, 24.5, 0},
		{"activity of another account", other, ride, 31, 0},
		{"multisport activity of another account", other, whole, 5, 0},
	} {
		got, err := db.EstimatePhotoPlace(dbaccount.As(t.Context(), tc.user), tc.user, tc.activity, at(tc.minute))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got == nil && tc.want != 0 || got != nil && (got.Lat != tc.want || got.Lng != 20) {
			t.Errorf("%s: %+v, want latitude %v", tc.name, got, tc.want)
		}
	}

	tours, err := db.PhotoToursOf(dbaccount.As(t.Context(), user), user, []string{ride})
	if found := tours[ride]; err != nil || found.ZoneName != "Asia/Tokyo" || !found.Main.Window.Start.Equal(at(0)) || !found.Main.Window.End.Equal(at(60)) {
		t.Errorf("tour of an activity = %+v, %v", found, err)
	}
	if tours, err := db.PhotoToursOf(dbaccount.As(t.Context(), other), other, []string{ride}); err != nil || len(tours) != 0 {
		t.Errorf("activity of another account: %+v, %v, want no tour", tours, err)
	}
}
