package database

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivityDateFiltersUseISOOffsets(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := insertGearVisibilityUser(t, db)
	for _, tt := range []struct {
		name      string
		startedAt time.Time
		timezone  any
		day       string
	}{
		{"negative fractional offset", time.Date(2026, 1, 2, 0, 15, 0, 0, time.UTC), "-00:30", "2026-01-01"},
		{"positive fractional offset", time.Date(2026, 1, 1, 18, 30, 0, 0, time.UTC), "+05:45", "2026-01-02"},
		{"legacy prefixed offset", time.Date(2026, 1, 2, 0, 15, 0, 0, time.UTC), "UTC-00:30", "2026-01-01"},
		{"negative offset boundary", time.Date(2026, 1, 2, 13, 45, 0, 0, time.UTC), "-14:00", "2026-01-01"},
		{"positive offset boundary", time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC), "+14:00", "2026-01-02"},
		{"IANA daylight time", time.Date(2026, 7, 1, 22, 30, 0, 0, time.UTC), "Europe/Berlin", "2026-07-02"},
		{"IANA standard time", time.Date(2026, 1, 1, 22, 30, 0, 0, time.UTC), "Europe/Berlin", "2026-01-01"},
		{"missing zone defaults to UTC", time.Date(2026, 1, 2, 0, 15, 0, 0, time.UTC), nil, "2026-01-02"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var id string
			if err := db.Pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, timezone)
				VALUES ($1, 'cycling', $2, $3) RETURNING id::text`, userID, tt.startedAt, tt.timezone).Scan(&id); err != nil {
				t.Fatal(err)
			}
			list, err := db.ListActivities(t.Context(), userID, "", 100, "started_at", "desc", model.ActivityFilters{DateFrom: tt.day, DateTo: tt.day})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(list.Activities, func(a model.Activity) bool { return a.ID == id }) {
				t.Errorf("activity starting %s in %v was not included on %s", tt.startedAt, tt.timezone, tt.day)
			}
		})
	}
}

func TestActivityAnalyticsUseISOOffsets(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	riderID := insertGearVisibilityUser(t, db)
	otherID := insertGearVisibilityUser(t, db)
	for _, activity := range []struct {
		userID    string
		startedAt time.Time
		timezone  any
		distanceM float64
	}{
		{riderID, time.Date(2026, 1, 1, 18, 30, 0, 0, time.UTC), "+05:45", 3000},
		{riderID, time.Date(2026, 1, 3, 0, 15, 0, 0, time.UTC), "-00:30", 4000},
		{riderID, time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC), nil, 1000},
		{otherID, time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC), nil, 9000},
	} {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, timezone, distance_m, file_hash)
			VALUES ($1, 'cycling', $2, $3, $4, $5, $6)`,
			activity.userID, activity.startedAt, activity.startedAt.Add(time.Hour),
			activity.timezone, activity.distanceM, uuid.NewString(),
		); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("lifetime active days", func(t *testing.T) {
		got, err := db.GetLifetimeStats(ctx, riderID, OutingFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if got.ActiveDays != 1 || got.TotalActivities != 3 {
			t.Errorf("active days = %d, activities = %d; want 1 day, 3 activities", got.ActiveDays, got.TotalActivities)
		}
	})
	t.Run("Eddington distance grouped by local day", func(t *testing.T) {
		got, err := db.GetEddingtonData(ctx, riderID, "km", OutingFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []float64{8}) {
			t.Errorf("Eddington daily distances = %v, want [8]", got)
		}
	})
	t.Run("streak days", func(t *testing.T) {
		got, err := db.GetActiveDays(ctx, riderID)
		if err != nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		if len(got) != 1 || !got[0].Equal(want) {
			t.Errorf("active dates = %v, want [%s]", got, want)
		}
	})
}
